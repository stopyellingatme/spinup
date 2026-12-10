// Package sms holds the code of the app for the texts of a person (ADR 0050).
//
// The kit service kitsms sends each text and keeps the consent ledger. The
// API process and the worker pass HandleInbound to the binding of the
// service, and the webhooks module calls it for each reply of a person.
//
// Read docs/build/texts.md for the rules: the send from a job with a key, the
// consent calls with a source and a reference, the keywords, the numbers of a
// tenant, the storage policy, and the tests with smstest.
package sms

import (
	"context"

	"github.com/jackc/pgx/v5"

	kitsms "github.com/stopyellingatme/spinup/kit/x/sms"
)

// HandleInbound works one text that a person sent to a number of a tenant.
// A new app stores no reply, so the function returns nil.
//
// The service writes the ledger row of a keyword (STOP, START, HELP) in a
// transaction of its own and commits it before this call. That row stays
// for each result of this function. Do not write consent here for a keyword.
//
// tx is the transaction of the event. Write each row of the app with tx, and
// key it by tenantID. A returned error rolls tx back, and the event runs
// again later. After the last try the event is failed, and an operator can
// replay it with the app command webhooks. So return an error only for a
// fault that a new try can fix.
//
// To store each reply in a table of the app:
//
//	_, err := tx.Exec(ctx,
//		`INSERT INTO replies (tenant_id, message_id, body)
//		 VALUES ($1, $2, $3)
//		 ON CONFLICT (tenant_id, message_id) DO NOTHING`,
//		tenantID, in.ID, in.Body)
//	return err
//
// The table needs the tenant ID and a unique key on the message ID, so a
// second run of the event writes no second row. A body and a number of a
// person are personal data. Keep them for no longer than the app needs them,
// and never write them to a log line.
func HandleInbound(ctx context.Context, tx pgx.Tx, tenantID int64, in kitsms.Inbound) error {
	return nil
}
