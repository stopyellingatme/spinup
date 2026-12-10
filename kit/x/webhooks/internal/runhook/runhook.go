// Package runhook joins the package webhooks and its test package
// webhookstest. webhookstest.Run works the pending events with no worker
// process, and it needs a method that the package webhooks does not export.
package runhook

import "context"

// Pending works each pending event of the module m one time and returns the
// number of events. The package webhooks sets it in init.
var Pending func(ctx context.Context, m any) (int, error)

// One works the pending event id of the module m one time. It reports false
// when the event is not pending. The package webhooks sets it in init.
var One func(ctx context.Context, m any, id int64) (bool, error)
