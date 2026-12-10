package sms

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// CallRouter is an optional part of a NumberProvider. It sends the calls of a number to the voice trunk of the account.
type CallRouter interface {
	// RouteCalls sends each inbound call of the number with providerID to the trunk. A repeat is safe.
	RouteCalls(ctx context.Context, providerID string) error
}

// ErrCallsNotConfigured marks a provider that is no CallRouter, or that has no trunk.
var ErrCallsNotConfigured = errors.New("sms: no voice trunk is configured")

// releaseHook is the function of BeforeRelease.
type releaseHook func(ctx context.Context, tenantID int64, number string) error

// The Try: lines of the hand-over of a number (ADR 0054 section 11).
const (
	tryNoRouter = "pass sms.WithNumbers with an adapter that routes calls, and set the trunk variable of the adapter " +
		"(the ID of the phone trunk of the account at the vendor). The docs page of the voice module names the variable"
	tryNoHook = "call BeforeRelease at the start of the program with a function that removes the number at the voice vendor, " +
		"then release the number again"
	tryRouteAgain = "call RouteCalls again later: a repeat is safe. Check the trunk ID and the credentials of the adapter"
)

var (
	errRoute         = errors.New("sms: the vendor did not route the calls of the number to the trunk")
	errBeforeRelease = errors.New("sms: the function of BeforeRelease failed, so the number stays at the vendor")
	errNoHook        = errors.New("sms: the calls of the number go to the voice trunk, and the service has no function of BeforeRelease")
)

// BeforeRelease sets a function that runs before the release of a number whose calls are routed.
// A program calls it one time at its start. fn must be safe to run again.
//
// ReleaseNumber, ReleaseTenantNumbers, and the worker job sms.settle_orders run
// fn after the first commit of the release and before the release at the
// vendor, for each order with a value in calls_routed_at. An error of fn stops
// the release: the order stays releasing, and the worker tries again. With no
// function, the service refuses the release of such an order (ADR 0054 section 11.6).
func (s *Service) BeforeRelease(fn func(ctx context.Context, tenantID int64, number string) error) {
	if fn == nil {
		s.beforeRelease.Store(nil)
		return
	}
	h := releaseHook(fn)
	s.beforeRelease.Store(&h)
}

// hook returns the function of BeforeRelease, or nil.
func (s *Service) hook() releaseHook {
	if h := s.beforeRelease.Load(); h != nil {
		return *h
	}
	return nil
}

// RouteCalls sends the calls of a number that the tenant bought to the voice trunk of the account.
//
// It works only for a number with a bought order of the tenant. Each other case
// is an error with a Try: line, with no write and no request. A provider that is
// no CallRouter gives ErrCallsNotConfigured before a write. The service first
// sets calls_routed_at of the order when the column is empty, and then it calls
// CallRouter.RouteCalls with the provider ID of the order. So a failed call
// keeps the value: a route request can be at the vendor, and the release reads
// the column (ADR 0054 sections 11.4 and 11.6). A repeat is safe.
func (s *Service) RouteCalls(ctx context.Context, tenantID int64, number string) error {
	if err := checkTenant(tenantID); err != nil {
		return err
	}
	if err := checkNumber("number", number); err != nil {
		return err
	}
	router, ok := s.numbers.(CallRouter)
	if !ok {
		return &tryError{err: ErrCallsNotConfigured, detail: "the number provider does not route calls", try: tryNoRouter}
	}
	o, err := s.boughtOrder(ctx, tenantID, number)
	if err != nil {
		return err
	}
	// The write names the start state bought (ADR 0054 section 3.3).
	set := s.now()
	tag, err := s.pool.Exec(ctx, `UPDATE sms_number_orders SET calls_routed_at = $2, updated_at = $2
WHERE id = $1 AND status = 'bought' AND calls_routed_at IS NULL`, o.ID, set)
	if err != nil {
		return dbError(fmt.Sprintf("store the route of the calls of the number order %d", o.ID), err)
	}
	mine := tag.RowsAffected() == 1
	if !mine {
		cur, err := s.readOrder(ctx, o.ID)
		if err != nil {
			return dbError(fmt.Sprintf("read the number order %d", o.ID), err)
		}
		if cur.Status != OrderBought {
			return notBought(cur)
		}
	}
	if err := router.RouteCalls(ctx, o.ProviderID); err != nil {
		if errors.Is(err, ErrCallsNotConfigured) {
			// The adapter sent no request, so this call takes back its own value.
			if mine {
				if _, err := s.pool.Exec(context.WithoutCancel(ctx), `UPDATE sms_number_orders SET calls_routed_at = NULL
WHERE id = $1 AND status = 'bought' AND calls_routed_at = $2`, o.ID, set); err != nil {
					return dbError(fmt.Sprintf("remove the route mark of the number order %d", o.ID), err)
				}
			}
			return &tryError{err: ErrCallsNotConfigured, detail: fmt.Sprintf("order %d, tenant %d: the adapter has no trunk", o.ID, o.TenantID),
				cause: err, try: tryNoRouter}
		}
		s.logger.WarnContext(ctx, "sms: the route of the calls of a number order failed", "order_id", o.ID, "tenant_id", o.TenantID, "code", "route_calls")
		return &tryError{err: errRoute, detail: fmt.Sprintf("order %d, tenant %d", o.ID, o.TenantID), cause: err, try: tryRouteAgain}
	}
	s.logger.InfoContext(ctx, "sms: routed the calls of a number order to the voice trunk", "order_id", o.ID, "tenant_id", o.TenantID, "provider_id", o.ProviderID)
	return nil
}

// boughtOrder returns the bought order of the tenant for the number, or an error with a Try: line.
func (s *Service) boughtOrder(ctx context.Context, tenantID int64, number string) (orderRow, error) {
	// A live order comes first. Released and failed orders of the number can be older.
	o, err := scanOrder(s.pool.QueryRow(ctx, `SELECT `+orderColumns+` FROM sms_number_orders
WHERE tenant_id = $1 AND number = $2 ORDER BY (`+liveStatuses+`) DESC, id DESC LIMIT 1`, tenantID, number))
	if errors.Is(err, pgx.ErrNoRows) {
		var held bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sms_numbers WHERE tenant_id = $1 AND number = $2)`, tenantID, number).Scan(&held); err != nil {
			return orderRow{}, dbError("read the numbers of the tenant", err)
		}
		if held {
			return orderRow{}, invalid("sms: the tenant %d holds the number through SetNumber with no bought order, so the kit did not buy it and does not route its calls.\nTry: route the calls of the number in the console of the vendor, or buy a number with BuyNumber", tenantID)
		}
		return orderRow{}, invalid("sms: the tenant %d has no bought order for the number, so no calls of it can go to the voice trunk.\nTry: buy the number with BuyNumber first, and list the orders of the tenant with \"sms numbers --tenant %d\"", tenantID, tenantID)
	}
	if err != nil {
		return orderRow{}, dbError("read the number order of the tenant", err)
	}
	if o.Status != OrderBought {
		return orderRow{}, notBought(o)
	}
	return o, nil
}

// notBought is the refusal of RouteCalls for an order that is not bought.
func notBought(o orderRow) error {
	return invalid("sms: the number order %d of the tenant %d is %s, and only a bought order can route its calls.\nTry: list the orders of the tenant with \"sms numbers --tenant %d\". A started or unknown order settles by itself", o.ID, o.TenantID, o.Status, o.TenantID)
}

// routedWithNoHook is the refusal of a release of an order with routed calls in a process with no function (11.6).
func (s *Service) routedWithNoHook(o orderRow) error {
	if o.CallsRoutedAt.IsZero() || s.hook() != nil {
		return nil
	}
	return &tryError{err: errNoHook, detail: fmt.Sprintf("order %d, tenant %d", o.ID, o.TenantID), try: tryNoHook}
}

// runBeforeRelease runs the function of BeforeRelease for an order with routed calls (11.6).
func (s *Service) runBeforeRelease(ctx context.Context, o orderRow) error {
	if o.CallsRoutedAt.IsZero() {
		return nil
	}
	fn := s.hook()
	if fn == nil {
		return s.routedWithNoHook(o)
	}
	if err := fn(ctx, o.TenantID, o.Number); err != nil {
		s.logger.WarnContext(ctx, "sms: the function of BeforeRelease failed, and the order stays releasing", "order_id", o.ID, "tenant_id", o.TenantID, "code", "before_release")
		return &tryError{err: errBeforeRelease, detail: fmt.Sprintf("order %d, tenant %d", o.ID, o.TenantID), cause: err,
			try: "check the error of the function, then call ReleaseNumber again. The worker job sms.settle_orders also tries again"}
	}
	return nil
}
