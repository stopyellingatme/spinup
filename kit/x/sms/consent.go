package sms

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The kinds of a ledger row (8.1).
const (
	kindOptIn = "opt_in"
	kindStop  = "stop"
	kindStart = "start"
	kindHelp  = "help"
)

// State is the consent state of one number in one tenant.
type State struct {
	// Allowed is true when the last row is an opt-in or a start.
	Allowed bool
	// Kind and At are the kind and the time of the last row that counts. Kind is empty for a number with no row.
	Kind string
	At   time.Time
}

// Entry is one row of the ledger.
type Entry struct {
	ID        int64
	Kind      string
	Source    string
	SourceRef string
	// At is the time of the act: the arrival of the text for a row of the source inbound, and the insert for each other row.
	At time.Time
}

// consentKey is the text of the lock of one number in one tenant. The trigger
// sms_consent_order builds the same text (6.8).
func consentKey(tenantID int64, number string) string {
	return "sms-consent:" + strconv.FormatInt(tenantID, 10) + ":" + number
}

// checkConsentArgs checks the arguments of OptIn and OptOut.
func checkConsentArgs(tenantID int64, number, source, ref string) error {
	if err := checkTenant(tenantID); err != nil {
		return err
	}
	if err := checkNumber("number", number); err != nil {
		return err
	}
	if err := checkSource(source); err != nil {
		return err
	}
	if !validRef(ref) {
		return invalid("sms: the reference has %d bytes or holds a byte that is not valid text, and a reference has at most %d bytes of valid UTF-8.\nTry: pass the ID of the proof, for example the ID of the call or of the form", len(ref), maxRefBytes)
	}
	return nil
}

// OptIn appends an opt-in row. source names where the consent came from, and ref names the proof (6.2).
// A call with a source and a reference that the ledger already holds for the number adds no row and returns nil.
// The insert holds the lock of the number until q commits (6.8), so keep that transaction short.
func (s *Service) OptIn(ctx context.Context, q Execer, tenantID int64, number, source, ref string) error {
	if err := checkConsentArgs(tenantID, number, source, ref); err != nil {
		return err
	}
	if ref == "" {
		return invalid("sms: the opt-in has no reference, and an opt-in with no reference is a claim with no proof.\nTry: pass the ID of the act of consent, for example the ID of the call or of the form. Never build it from the time or from a random value")
	}
	if _, err := q.Exec(ctx, `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref, event_at)
VALUES ($1, $2, 'opt_in', $3, $4, $5)
ON CONFLICT (tenant_id, number, kind, source, source_ref) WHERE kind = 'opt_in' OR source = 'inbound' DO NOTHING`,
		tenantID, number, source, ref, s.now()); err != nil {
		return dbError("append the opt-in", err)
	}
	return nil
}

// OptOut appends a stop row for a person who said stop in another place than a text. It always appends.
func (s *Service) OptOut(ctx context.Context, q Execer, tenantID int64, number, source, ref string) error {
	if err := checkConsentArgs(tenantID, number, source, ref); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref, event_at)
VALUES ($1, $2, 'stop', $3, $4, $5)`, tenantID, number, source, ref, s.now()); err != nil {
		return dbError("append the stop", err)
	}
	return nil
}

// Consent returns the consent state of a number in a tenant.
func (s *Service) Consent(ctx context.Context, q Querier, tenantID int64, number string) (State, error) {
	if err := checkTenant(tenantID); err != nil {
		return State{}, err
	}
	if err := checkNumber("number", number); err != nil {
		return State{}, err
	}
	return s.state(ctx, q, tenantID, number)
}

// state reads the last row that counts (6.1). A help row does not count.
func (s *Service) state(ctx context.Context, q Querier, tenantID int64, number string) (State, error) {
	rows, err := q.Query(ctx, `SELECT kind, event_at FROM sms_consent
WHERE tenant_id = $1 AND number = $2 AND kind IN ('opt_in', 'stop', 'start') ORDER BY id DESC LIMIT 1`, tenantID, number)
	if err != nil {
		return State{}, dbError("read the consent of the number", err)
	}
	var st State
	_, err = pgx.ForEachRow(rows, []any{&st.Kind, &st.At}, func() error { return nil })
	if err != nil {
		return State{}, dbError("read the consent of the number", err)
	}
	st.Allowed = st.Kind == kindOptIn || st.Kind == kindStart
	return st, nil
}

// Ledger returns each row of a number in a tenant, oldest first.
func (s *Service) Ledger(ctx context.Context, q Querier, tenantID int64, number string) ([]Entry, error) {
	if err := checkTenant(tenantID); err != nil {
		return nil, err
	}
	if err := checkNumber("number", number); err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `SELECT id, kind, source, source_ref, event_at FROM sms_consent
WHERE tenant_id = $1 AND number = $2 ORDER BY id`, tenantID, number)
	if err != nil {
		return nil, dbError("read the ledger of the number", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Entry, error) {
		var e Entry
		err := r.Scan(&e.ID, &e.Kind, &e.Source, &e.SourceRef, &e.At)
		return e, err
	})
	if err != nil {
		return nil, dbError("read the ledger of the number", err)
	}
	return list, nil
}

// The words of each keyword (6.3). They are the words of the vendor page, in upper case.
var keywordWords = map[string]Keyword{
	"STOP": KeywordStop, "STOPALL": KeywordStop, "UNSUBSCRIBE": KeywordStop, "CANCEL": KeywordStop,
	"END": KeywordStop, "QUIT": KeywordStop, "REVOKE": KeywordStop, "OPTOUT": KeywordStop,
	"START": KeywordStart, "UNSTOP": KeywordStart,
	"HELP": KeywordHelp, "INFO": KeywordHelp,
}

// keywordOf returns the keyword of a body: the whole text with no spaces at
// both ends, with no regard to letter case (6.3). A text with more words is no keyword.
func keywordOf(body string) Keyword {
	return keywordWords[strings.ToUpper(strings.TrimSpace(body))]
}

// keywordFor accepts a keyword only when the body has one word.
// A keyword that the adapter set wins over that word.
func keywordFor(in Inbound) Keyword {
	if len(strings.Fields(in.Body)) != 1 {
		return KeywordNone
	}
	switch in.Keyword {
	case KeywordStop, KeywordStart, KeywordHelp:
		return in.Keyword
	}
	return keywordOf(in.Body)
}
