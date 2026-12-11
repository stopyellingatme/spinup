// Package queue delivers tenant mail through durable submissions and tenant jobs.
//
// Apply the auth, mail, and River migrations before use. Register the queue before
// the worker starts, and configure the worker to consume the mail queue.
// Each submission uses ten attempts and the stable kind mail.send_tenant.
//
// A submission key identifies one message for one tenant. Keys remain until tenant
// deletion, even after River removes a finished job. Keep recipients, tokens, and
// personal data out of keys. The ledger stores a message hash, never message content.
// River arguments contain the message. The tenant lifecycle removes these jobs in
// every state and deletes the ledger through the tenant cascade.
//
// Delivery locks the tenant before the submission and holds both locks during the
// transport call. A committed receipt prevents another send on a later River retry.
// A discarded job requires an operator retry of that job.
//
// SMTP acceptance and receipt commit are separate operations. If an SMTP answer is
// lost, a retry can send another message. If receipt commit fails, a retry can also
// send another message. This queue does not guarantee exactly-once SMTP delivery.
package queue
