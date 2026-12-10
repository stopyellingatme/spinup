package billing

import (
	kitbilling "github.com/stopyellingatme/spinup/kit/x/billing"
)

// Hooks registers the handlers of the app for billing events of the vendor
// (ADR 0052 part 4). The API and the worker both call it, after
// kitbilling.New and before Register and Routes. A new app has no handler.
//
// The kit stores each event of a registered type with its tenant, and a job
// calls the handler. These rules apply to each handler:
//
//   - The handler can run more than one time for one event. Use e.ID to do
//     the work one time, for example with a unique column.
//   - The kit promises no order between two events. Call s.Entitlement when
//     the handler needs the plan of the tenant.
//   - An error text must hold no text of the event object. The job table
//     stores the error text.
//   - Enable each type at the webhook endpoint in the Stripe Dashboard.
//
// This example tells the admins of the tenant at the first failed payment,
// and it sets a flag of the app after the last try:
//
//	s.OnPaymentFailed(func(ctx context.Context, e kitbilling.InvoiceEvent) error {
//		if e.Invoice.AttemptCount == 1 {
//			// Tell the admins of e.TenantID one time for e.ID.
//		}
//		if e.Invoice.NextPaymentAttempt.IsZero() {
//			// The vendor plans no more tries. Set the flag of the app for e.TenantID.
//		}
//		return nil
//	})
//
// Read docs/build/billing.md, section "Run code when a payment fails".
func Hooks(s *kitbilling.Service) {
	_ = s
}
