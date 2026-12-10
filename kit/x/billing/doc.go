// Package billing sells subscriptions through Stripe and gates features by plan (ADR 0032).
//
// The tenant is the customer (ADR 0043 section 12). A webhook records each
// Stripe event and queues a sync job. The sync fetches the state of the
// customer from Stripe, so the event payload is never the source of truth. The
// sync sets the effective plan of the tenant and the apikeys plan of the
// tenant. A plan grants no role. [Service.Require] and [Service.Has] gate
// features by the effective plan of the active tenant, for a session and for
// an API key. [Service.ReportUsage] sends the API key calls of each metered
// tenant to Stripe Billing Meters.
package billing
