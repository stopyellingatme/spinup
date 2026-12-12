// Package connectwired registers the doctor check connect-wired (ADR 0049 section 14).
//
// The check runs only when spinup.lock holds the pack connect. It reads each Go file under
// api/cmd/api/ and api/internal/, so wiring in a helper package counts. It fails when no file passes
// the method Routes of the connect service to app.WithRoutes, when a file mounts a path under
// /api/connect/ with app.WithPublicRoute, when no file calls crypt.Load, when the app has the
// apikeys module and no file passes kitconnect.SessionPrefix to apikeys.WithSessionOnly, and when
// the providers file or the kit migration is missing. It warns when Providers returns an empty list,
// and when no file mounts the app command crypt. It reads no variable and no secret.
package connectwired
