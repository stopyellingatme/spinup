// Package webhooks receives signed vendor requests, stores each event one
// time, and works it in a job (ADR 0044).
//
// A [Source] is the vendor part of one endpoint: a name, a signature check, and
// an event key. A [Binding] joins a source with the code of the app: a
// [Resolver] that finds the tenant of an event from its payload, and a
// [Handler] for each event type. [New] checks the bindings and returns the
// [Module].
//
// The module serves the public route [Pattern]. Mount it with
// app.WithPublicRoute and the limit [Module.MaxBody], so that the request
// meets no session and no API key check. The handler checks the signature
// before any database call. In one transaction it stores the event with
// INSERT ... ON CONFLICT DO NOTHING and queues the job webhooks_process. A
// second copy of an event makes no row and no job.
//
// The job locks the event row, calls the resolver when the event has no
// tenant, calls the handler, and marks the event done, in one transaction. A
// failed try stores only a code and a fixed text (see [Fail]). The text of a Go
// error never reaches the row, the log, or the job row.
//
// The job webhooks_prune calls [Module.Reconcile] each hour, and
// [Module.Prune] when the retention is not zero. The prune removes payloads
// and keeps each row, because the insert needs the key of each event.
//
// The admin routes ([Module.Routes]) and the app command ([Module.Command])
// list the events and replay one. No HTTP route returns a payload.
package webhooks
