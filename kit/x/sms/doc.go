// Package sms sends texts of a tenant and keeps the consent ledger of each
// number (ADR 0050).
//
// The package holds the neutral part: the interfaces Sender and Receiver, the
// service with the send of one logical text at most one time, the append-only
// consent ledger, the sender numbers of a tenant, the webhook binding for the
// replies, the upkeep job with the retention, and the app command. An adapter
// for one vendor lives in a package of its own. A test uses the package smstest.
//
//	svc, err := sms.New(pool, sender, sms.WithVendorStorage(sms.RemoveAtVendor))
//	err = svc.OptIn(ctx, tx, tenantID, "+15555550100", "form", "form-42")
//	res, err := svc.Send(ctx, tenantID, sms.Message{To: "+15555550100", From: "+15555550111", Body: "Hello", Key: "visit-7"})
//	if sms.Final(err) {
//		return jobs.Cancel(err)
//	}
//
// No error and no log line of the package holds a number or a body.
package sms
