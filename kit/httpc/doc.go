// Package httpc supplies HTTP calls and explicit wait helpers for service adapters.
// It writes no logs and has no retry policy.
//
// An adapter can repeat a GET after a network error, a 429, or a 5xx.
// Repeat a write only when the service documents that the repeat is safe.
// Send the documented idempotency value when the service requires one.
// Otherwise, return the error and let the caller decide.
// In a job, first read what exists at the service before the job repeats a write.
// Derive the operation ID from the job arguments and keep it across tries.
//
// Send credentials in headers, never in a path or a query.
// A span holds no header value or body, but its URL can include the query.
//
// The default transport checks each destination address at dial time.
// A loopback base permits only loopback addresses. Other bases require public unicast addresses.
// The default transport does not use a proxy. A caller transport has no destination guard.
// The default transport is a clone of http.DefaultTransport.
// After a failure on a reused connection, its rules are:
//
//   - No request byte sent: send the request on a new connection.
//   - GET, HEAD, OPTIONS, or TRACE: send the request again.
//   - Idempotency-Key or X-Idempotency-Key present: send the request again with the same body and header.
//   - Each other request: return the error after any request byte was sent.
//
// With HTTP/2, the transport can repeat a request when the server refused its stream before processing it.
// An adapter that sets an idempotency header accepts that the transport can repeat the write.
// A caller that supplies a transport owns its rules for repeated requests.
package httpc
