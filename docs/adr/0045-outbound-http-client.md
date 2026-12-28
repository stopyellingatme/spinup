# ADR 0045: The outbound HTTP client

Status: accepted (owner, 2026-12-12).
It was proposed and revised on 2026-12-10 after the review of the main loop, which accepted all ten findings.
Date: 2026-12-10
Related: ADR 0032 section 4 (the thin Stripe client, which does not change), ADR 0044 (signed webhooks), ADR 0046 (the voice provider, the first user)

## Context

The kit calls two outside services today, and each caller builds its own HTTP client.
The Stripe client (`kit/x/billing/stripe/client.go`) has a retry loop that reads Stripe headers and Stripe error codes. The OIDC code (`kit/auth/oidc.go`) builds a second client.
The next steps add more vendor adapters. Each one needs the same mechanics: a time limit, a trace span, a limit on the size of an answer, and a way to wait before a new try.
The rules of a new try are not the same for each vendor. One vendor accepts an idempotency value, a second has none, and a third one names the calls that are safe to repeat.

The owner fixed this decision before this ADR: the shared client holds mechanics only, and it never repeats a write by itself.

`go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp` is already a dependency of the kit module. The package of this ADR needs no new dependency.

## Decisions

### 1. Promise and limits

1.1 The package is new: `kit/httpc/`. One call of `Do` calls `RoundTrip` of the transport of the client one time. No function of the package calls the transport a second time unless the caller wrote the loop. This is the promise of the package. What the transport does below that call is the rule of 2.7.

1.2 The package knows no vendor. It has no retry policy, no idempotency header, no pagination, and no error format of a vendor. Each adapter decides which call can run again and what it sends so that a second try is safe.

1.3 The Stripe client and the OIDC client do not move onto the package. Reason: both work, both have tests, and a move gives no new function.

### 2. The client

```go
package httpc

// Options configure one client.
type Options struct {
	// Name is the short name of the service, for example "retell". Required. It is a span attribute.
	Name string
	// BaseURL is the scheme, the host, and an optional path prefix. Required. See section 4.
	BaseURL string
	// Timeout is the limit of one call, from the send to the last byte of the answer. Zero means 30 seconds.
	Timeout time.Duration
	// MaxResponseBytes is the limit of one answer body. Zero means 4 MiB.
	MaxResponseBytes int64
	// Header is sent with each request, for example Authorization.
	Header http.Header
	// Transport replaces the network. Zero means a clone of http.DefaultTransport. A test passes its fake here.
	Transport http.RoundTripper
}

// New checks the options and returns a client. A client is safe for use by many goroutines.
func New(o Options) (*Client, error)

// Request is one call.
type Request struct {
	// Method is the HTTP method. Required.
	Method string
	// Path starts with "/" and is joined to the base URL.
	Path string
	Query url.Values
	// Header is added to the header of the client. A name in both takes the value of the request.
	Header http.Header
	// Body is sent as it is. With a body and no Content-Type header, the type is application/json.
	Body []byte
}

// Response is one complete answer.
type Response struct {
	Status int
	Header http.Header
	// Body is the whole body.
	Body []byte
}

// Do gives req to the transport one time (1.1, 2.7). It returns a Response for each HTTP status.
// It returns an error only when no complete answer arrived.
func (c *Client) Do(ctx context.Context, req Request) (*Response, error)

// JSON sends in as a JSON body (no body when in is nil) and decodes a 2xx answer into out (no decode when out is nil).
// The decode accepts unknown fields. Each other status returns *StatusError.
func (c *Client) JSON(ctx context.Context, method, path string, in, out any) error
```

2.1 A status outside 2xx is not an error of `Do`. Reason: the adapter reads the status and the body to decide what the answer means.

2.2 The errors.

```go
// StatusError is an answer of JSON with a status outside 2xx.
type StatusError struct {
	Status int
	Header http.Header
	// Body holds at most the first 4096 bytes of the answer.
	Body []byte
}

// ErrResponseTooLarge marks an answer body over MaxResponseBytes.
var ErrResponseTooLarge = errors.New("httpc: the response body is over the limit")
```

`StatusError.Error` holds the name of the client, the method, the path, and the status. It holds no body and no header value. An error of the network wraps the error of `net/http`, so `errors.Is(err, context.DeadlineExceeded)` works.

2.3 The client follows no redirect. An answer with a 3xx status is a `Response`. Reason: the header of the client holds a credential, and a redirect could carry it to another host.

2.4 The client reads the whole body, up to the limit, and closes it. Reason: a caller cannot forget to close a body, and a vendor cannot fill the memory of the process.

2.5 The time limit covers the whole call. The context of the caller can end the call sooner. A job passes the context of the job, so the time limit of the job also holds.

2.6 The package writes no log line. Reason: a log line near a request tends to hold a header or a body. The trace span holds the facts of the call.

2.7 The standard transport. With no `Options.Transport` the client uses a clone of `http.DefaultTransport`. That transport of Go can send one request a second time by itself, after a failure on a connection that it used before. The package does not hide this, and it does not change it.

| Request | What the standard transport can do after such a failure |
|---|---|
| No byte of the request left the process | It sends the request on a new connection. |
| `GET`, `HEAD`, `OPTIONS`, or `TRACE` | It sends the request again. |
| A header `Idempotency-Key` or `X-Idempotency-Key` | It sends the request again, with the same body and the same header. |
| Each other request, for example a `POST` or a `PATCH` with no such header | It does not send the request again after a byte of it left the process. `Do` returns the error. |

With HTTP/2 the transport also sends a request again when the server refused the stream before it worked the request.

Reason: the first row is safe, because the server saw nothing. The second row is a read. The third row is the purpose of an idempotency value: the adapter told the vendor that a second copy is the same call. So a write goes out a second time only when the adapter marked it. The source of the rule is `net/http` (`shouldRetryRequest` in `transport.go`, `isReplayable` in `request.go`), read in Go 1.27.2.

An adapter that sets an idempotency header accepts that the transport can send the call two times. An adapter with a write that must go out at most one time sets no such header. A transport of the caller in `Options.Transport` has its own rule, and the caller owns it.

### 3. Tracing

3.1 `New` wraps the transport with `otelhttp.NewTransport`. Each call is a client span with the standard HTTP attributes. The span name is `<METHOD> <name>`, for example `POST retell`. Reason: a path can hold an ID, and a span name must have few values.

3.2 The span holds no header value and no body. It holds the URL of the call as `otelhttp` records it, and that can include the query. So an adapter sends each credential in a header, and never in a path or in a query. The docs of the package state this rule.

3.3 The wrapped transport also sends the trace context header. An adapter that must not send it to a vendor sets `Options.Transport` to a transport that removes it. No adapter needs this today.

### 4. The base URL and the `_API_BASE` rule

4.1 Each vendor adapter reads one variable `<VENDOR>_API_BASE`. Empty means the real address of the vendor. A value points the adapter at a fake. One function holds the rule.

```go
// APIBase returns the base URL of a vendor client.
// env is config.Base.Env. variable is the name of the variable, for the error text.
// value is the value of the variable. real is the address of the vendor.
func APIBase(env, variable, value, real string) (string, error)
```

| Case | Result |
|---|---|
| `value` is empty | `real` |
| `value` is set, and `env` is `production` | An error: the variable is set in production. `Try:` remove the variable. |
| `value` is set, in each other environment | `value`, when it passes the check of 4.2 |

4.2 The check of a base URL, in `APIBase` and in `New`. The value parses as a URL with a host. The scheme is `https`, or `http` for a loopback host (`localhost`, `127.0.0.0/8`, `::1`). It has no query and no user part. Reason: a credential never goes over plain HTTP to another machine.

4.3 A value in production fails the start. Reason: a fake must never serve a real tenant. The generated deploy sets `SPINUP_ENV=production` for staging also, so staging talks to the real vendor or to nothing. A staging host therefore needs real vendor credentials, or it runs with no vendor. The owner can change this rule later. An ADR of a vendor with its own test address states its own rule.

4.4 A test with a fake uses a config with `Env: "dev"`, or it passes the transport of the fake in `Options.Transport` and keeps the real base URL.

### 5. Waiting

```go
// Backoff computes the wait before a new try. The zero value means a base of 500 ms, a limit of 30 s, and full jitter.
type Backoff struct {
	Base time.Duration
	Max  time.Duration
	// Rand returns a value in [0, 1). Zero means math/rand/v2. Tests set it.
	Rand func() float64
}

// Wait returns the wait before try number attempt. The first new try is 1.
// The value is Rand() * min(Max, Base * 2^(attempt-1)).
func (b Backoff) Wait(attempt int) time.Duration

// RetryAfter reads the Retry-After header as seconds or as an HTTP date. It reports false with no usable value.
func RetryAfter(h http.Header, now time.Time) (time.Duration, bool)

// Sleep waits for d, or until ctx ends. It returns the error of ctx when ctx ends first.
func Sleep(ctx context.Context, d time.Duration) error

// Retry calls fn up to attempts times. fn reports whether a new try is correct.
// Between two tries Retry sleeps for b.Wait. It returns the last error of fn.
func Retry(ctx context.Context, attempts int, b Backoff, fn func(ctx context.Context, attempt int) (again bool, err error)) error
```

5.1 `Retry` is a loop that the adapter calls on purpose. `fn` decides each time. Reason: the decision needs the method, the status, and the rules of the vendor, and only the adapter knows them.

5.2 The docs of the package state the rule for an adapter. A read (`GET`) can run again after a network error, a 429, or a 5xx. A write runs again only when the vendor documents that the repeat is safe, for example with an idempotency value that the adapter sends. A header with that value also lets the standard transport send the call again (2.7). With no such rule the adapter returns the error, and the caller decides. In a job the caller is the retry of the job, and the handler of the job must first read what exists at the vendor.

5.3 An operation ID that an adapter sends as an idempotency value stays the same across the tries of one job. The adapter derives it from the job arguments, not from the clock and not from a random value.

### 6. Stability, tests, and docs

6.1 The package `httpc` is a stable package of the kit. Each name of sections 2, 4, and 5 goes into `kit/api/current.txt`. The main loop adds the lines.

6.2 The tests of the package use a fake `http.RoundTripper`, apart from the tests of 2.7. Those use the real `http.Transport` with a dial function that returns one end of `net.Pipe`. The other end is a small server of the test that reads each request and counts it. It answers the first request, and it closes the connection after it read the second one. The tests prove the four rows of 2.7 for `Do`: a `POST` with a body and no idempotency header arrives one time and `Do` returns an error. The same `POST` with the header `Idempotency-Key` arrives two times. A `GET` arrives two times. No test binds a socket.

6.3 The page new: `docs/build/http-clients.md` shows a small adapter: the options, one read with `Retry`, one write with no repeat, and a test with a fake transport.

### 7. The environment variables

The package reads no variable. Each adapter reads its own `<VENDOR>_API_BASE` and passes the value to `APIBase`.

## Not done, with the reason

- No circuit breaker and no rate limiter for outbound calls. Reason: no adapter needs one yet.
- No shared connection pool settings. Reason: the defaults of `net/http` fit a few calls for each second.
- No move of the Stripe client (1.3).
- No client metric of its own. Reason: `otelhttp` records the client duration when a meter provider is set.

## Consequences

- A vendor adapter is a thin file: paths, bodies, and the retry decision. The mechanics are in one place.
- A write that fails is visible to the caller at once. The package repeats nothing, and the standard transport repeats a write only when the adapter marked it with an idempotency header (2.7).
- A fake cannot be the target in production, by one rule in one function.

## Appendix A: Verification of the claims

| Claim | Evidence (base `c1632d14` plus ADR 0043) |
|---|---|
| The Stripe retry loop reads Stripe headers and codes | `kit/x/billing/stripe/client.go` |
| A second client in the OIDC code | `kit/auth/oidc.go` |
| `otelhttp` is a dependency of the kit | `kit/go.mod` |
| The standard transport sends some requests again by itself | Go 1.27.2, `net/http/transport.go` (`shouldRetryRequest`), `net/http/request.go` (`isReplayable`) |
| A generated client already uses `otelhttp` | `internal/gen/serviceclient/serviceclient.go` |
| The environment default is `production`, and Compose sets it for each deploy | `kit/config/config.go`, `internal/templates/packs/deploy/files/deploy/compose.yml.tmpl` |

## Appendix B: Units

- M2c-2: the package new: `kit/httpc/` and its docs page. It depends on no other unit of this step.

## Amendment 2026-12-13

The default transport checks each resolved address at dial time.
A loopback base permits only loopback addresses. Other bases require public unicast addresses.
The guard refuses private, reserved, link-local, multicast, and documentation addresses.
The guard checks each new connection, including each address in a DNS answer.
The default transport does not use a proxy. A caller can supply a transport to use a proxy.
The guard does not apply to a supplied transport.
A refused address is not retried by `Retry`.
