// Package billing sells subscriptions through Stripe and gates features by plan (ADR 0032).
//
// The tenant is the customer (ADR 0043 section 12). A webhook records each
// Stripe event and queues a sync job. The sync fetches the state of the
// customer from Stripe, so the event payload is never the source of truth. The
// sync sets the effective plan of the tenant and the apikeys plan of the
// tenant. A plan grants no role. [Service.Require] and [Service.Has] gate
// features by the effective plan of the active tenant, for a session and for
// an API key. [Service.RecordUsage] records one use of a tenant on a meter of
// the app, in the transaction of the work. [Service.ReportUsage] sends the API
// key calls and the billable use of the app of each tenant to Stripe Billing
// Meters (ADR 0052 part 3). [Service.OnEvent], [Service.OnInvoicePaid],
// [Service.OnPaymentFailed], and [Service.OnSetupPaidTwice] give events of the
// vendor to the app. A job calls the handler at least one time (ADR 0052 part 4).
package billing
