// Package webhookswired registers the doctor check webhooks-wired (ADR 0044 section 13).
//
// The check runs only when spinup.lock holds the pack webhooks. It reads each Go file under
// api/cmd/ and api/internal/, so wiring in a helper package counts. It fails when no file mounts
// the public route with app.WithPublicRoute and the Pattern of kit/x/webhooks, when a file mounts
// the path /api/webhooks/ inside the middleware, when no file of the worker calls the method Work
// of the module, and when the bindings file or the kit migration is missing. It warns when Bindings
// returns an empty list.
package webhookswired
