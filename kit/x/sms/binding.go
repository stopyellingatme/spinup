package sms

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// HandleInbound works one text of a person. The service commits the ledger row of a keyword before the call,
// and an error of the function does not remove that row (6.4).
type HandleInbound func(ctx context.Context, tx pgx.Tx, tenantID int64, in Inbound) error

// The codes of the binding.
const (
	codeLateStart   = "late_start"
	codeInboundCopy = "inbound_copy"
)

// Binding returns the webhook binding of the receiver (section 6). It fails with no receiver. handle can be nil.
func (s *Service) Binding(handle HandleInbound) (webhooks.Binding, error) {
	if s.receiver == nil {
		return webhooks.Binding{}, errors.New("sms: the service has no receiver, so no reply of a person can reach the ledger.\nTry: pass sms.WithReceiver with the adapter to sms.New")
	}
	src := s.receiver.Source()
	if src == nil {
		return webhooks.Binding{}, errors.New("sms: the receiver has no webhook source, so no reply can be verified.\nTry: check the adapter: Receiver.Source must return the source of the vendor")
	}
	return webhooks.Binding{
		Source:   src,
		Resolver: s.resolve,
		Handlers: map[string]webhooks.Handler{s.receiver.EventType(): s.handler(handle)},
	}, nil
}

// parse reads the payload of an event. The text of the error holds no part of the payload.
func (s *Service) parse(ctx context.Context, ev webhooks.Event) (Inbound, error) {
	in, err := s.receiver.ParseInbound(ev.Payload)
	if err != nil {
		return Inbound{}, webhooks.Fail("sms_parse", "the payload of the text does not parse", err)
	}
	if confirmer, ok := s.receiver.(InboundConfirmer); ok {
		if err := confirmer.ConfirmInbound(ctx, in); err != nil {
			if errors.Is(err, webhooks.ErrUnresolved) {
				s.logger.WarnContext(ctx, "sms: the vendor did not confirm the inbound text",
					"event_id", ev.ID, "code", "sms_inbound_refused")
				return Inbound{}, webhooks.Fail("sms_inbound_refused", "the vendor did not confirm the inbound text", webhooks.ErrUnresolved)
			}
			return Inbound{}, webhooks.Fail("sms_inbound_confirm", "cannot confirm the inbound text with the vendor", err)
		}
	}
	return in, nil
}

// resolve is the resolver of the binding (7.4).
func (s *Service) resolve(ctx context.Context, tx pgx.Tx, ev webhooks.Event) (int64, error) {
	in, err := s.parse(ctx, ev)
	if err != nil {
		return 0, err
	}
	// Step 2 (7.5). The table sms_inbound_keys has no tenant, so these two
	// statements have no tenant predicate. They run on the pool, so the row
	// commits before the event and stays after a failed try.
	if _, err := s.pool.Exec(ctx, `INSERT INTO sms_inbound_keys (source, event_key, event_id) VALUES ($1, $2, $3)
ON CONFLICT (source, event_key) DO NOTHING`, ev.Source, ev.Key, ev.ID); err != nil {
		return 0, webhooks.Fail("sms_inbound_key", "cannot record the key of the reply", err)
	}
	var owner int64
	if err := s.pool.QueryRow(ctx, `SELECT event_id FROM sms_inbound_keys WHERE source = $1 AND event_key = $2`, ev.Source, ev.Key).Scan(&owner); err != nil {
		return 0, webhooks.Fail("sms_inbound_key", "cannot read the key of the reply", err)
	}
	if owner != ev.ID {
		s.logger.WarnContext(ctx, "sms: the reply is a copy of a reply that an earlier event got, so it has no tenant",
			"event_id", ev.ID, "first_event_id", owner, "code", codeInboundCopy)
		return 0, webhooks.ErrUnresolved
	}
	if !numberPattern.MatchString(in.To) {
		return 0, webhooks.ErrUnresolved
	}
	// Step 3. The tenant of a reply comes from the number that got it, so the
	// query has no tenant predicate. It finds only the allocation that was
	// active when the reply arrived.
	var tenant int64
	err = tx.QueryRow(ctx, `-- spinup:tenant-scope resolver: the number that got the reply names the tenant (ADR 0050 section 7.4)
SELECT tenant_id FROM sms_numbers WHERE number = $1 AND created_at <= $2`, in.To, ev.ReceivedAt).Scan(&tenant)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, webhooks.ErrUnresolved
	}
	if err != nil {
		return 0, webhooks.Fail("sms_resolve", "cannot read the numbers of the tenants", err)
	}
	return tenant, nil
}

// handler is the handler of the binding (6.4).
func (s *Service) handler(handle HandleInbound) webhooks.Handler {
	return func(ctx context.Context, tx pgx.Tx, ev webhooks.Event) error {
		in, err := s.parse(ctx, ev)
		if err != nil {
			return err
		}
		if ev.TenantID <= 0 {
			return webhooks.Fail("sms_no_tenant", "the reply has no tenant", nil)
		}
		in.Keyword = keywordFor(in)
		if in.Keyword != KeywordNone {
			if err := s.recordKeyword(ctx, ev, in); err != nil {
				return err
			}
		}
		if handle == nil {
			return nil
		}
		return handle(ctx, tx, ev.TenantID, in)
	}
}

// recordKeyword writes the ledger row of a keyword by the rules of 6.7, in a
// transaction of its own on the pool, and commits it before handle runs.
func (s *Service) recordKeyword(ctx context.Context, ev webhooks.Event, in Inbound) error {
	if !numberPattern.MatchString(in.From) {
		return webhooks.Fail("sms_number", "the number of the person is not in E.164 form", nil)
	}
	ref := in.ID
	if ref == "" || !validRef(ref) {
		ref = ev.Key
	}
	late := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// The same lock as the trigger, before the read of the stop rows (6.8).
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, consentKey(ev.TenantID, in.From)); err != nil {
			return err
		}
		if in.Keyword == KeywordStart {
			var last *time.Time
			if err := tx.QueryRow(ctx, `SELECT max(event_at) FROM sms_consent WHERE tenant_id = $1 AND number = $2 AND kind = 'stop'`,
				ev.TenantID, in.From).Scan(&last); err != nil {
				return err
			}
			if last != nil && !ev.ReceivedAt.After(*last) {
				late = true
				return nil
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref, event_at)
VALUES ($1, $2, $3, 'inbound', $4, $5)
ON CONFLICT (tenant_id, number, kind, source, source_ref) WHERE kind = 'opt_in' OR source = 'inbound' DO NOTHING`,
			ev.TenantID, in.From, string(in.Keyword), ref, ev.ReceivedAt)
		return err
	})
	if err != nil {
		return webhooks.Fail("sms_ledger", "cannot write the consent row of the reply", err)
	}
	if late {
		s.logger.WarnContext(ctx, "sms: a start keyword arrived before a stop of the number, so the ledger gets no row",
			"event_id", ev.ID, "tenant_id", ev.TenantID, "code", codeLateStart)
	}
	return nil
}
