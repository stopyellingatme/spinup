// Package webhooks holds the webhook bindings of the app (ADR 0044).
//
// The API process and the worker build the module from Bindings, so the two
// lists cannot drift. The API verifies each request and stores the event. The
// worker runs the resolver and the handler of the event in a job.
//
// Read docs/build/webhooks.md for the rules: the order of events, the error
// codes of Fail, the retention of payloads, and the tests with webhookstest.
package webhooks

import (
	kitwebhooks "github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// Bindings returns the webhook sources of the app with their resolvers and
// handlers. A new app has no source, so spinup doctor warns until the list
// holds a binding.
//
// A binding joins the source of a vendor adapter with the code of the app.
// The resolver finds the tenant of an event from its payload. It returns 0 for
// an event of no tenant, and kitwebhooks.ErrUnresolved for an object that the
// app does not know. Its SQL query carries the annotation
//
//	-- spinup:tenant-scope resolver: the account ID of the vendor finds the tenant
//
// A handler writes with tx. The commit of tx also marks the event as done.
// Each handler query carries the tenant predicate with ev.TenantID. Events can
// arrive out of order, so a handler writes with an upsert and never replaces a
// later state with an earlier one.
//
//	{
//		Source: example.Source(exampleSecret),
//		Resolver: func(ctx context.Context, tx pgx.Tx, ev kitwebhooks.Event) (int64, error) {
//			var body struct {
//				Account string `json:"account"`
//			}
//			if err := kitwebhooks.DecodeJSON(ev.Payload, &body); err != nil {
//				return 0, kitwebhooks.Fail("bad_payload", "the payload is not valid JSON", err)
//			}
//			var tenantID int64
//			err := tx.QueryRow(ctx, "SELECT tenant_id FROM example_accounts WHERE vendor_account = $1", body.Account).Scan(&tenantID)
//			if errors.Is(err, pgx.ErrNoRows) {
//				return 0, kitwebhooks.ErrUnresolved
//			}
//			return tenantID, err
//		},
//		Handlers: map[string]kitwebhooks.Handler{
//			"item_updated": func(ctx context.Context, tx pgx.Tx, ev kitwebhooks.Event) error {
//				// Write with an upsert and the predicate tenant_id = ev.TenantID.
//				return nil
//			},
//		},
//	},
func Bindings() []kitwebhooks.Binding {
	return []kitwebhooks.Binding{}
}
