---
title: Public routes
parent: Build your app
nav_order: 33
---

# Public routes

Use `app.WithPublicRoute` for an endpoint that needs no session.
Each route keeps the request ID, recovery, access log, security headers, deadline, trace span, and body limit.
The route skips the middleware of `app.WithMiddleware`, including session, CSRF, and API key checks.
The pattern needs an HTTP method and a path under `/api/`.

The handler must check the signature or validate the input itself.
Do not use `RequireUser`, `RequireRole`, or `RequireOperator` in a public handler.
These guards need the session middleware.

## A public form

This example gives a form its own class and a body limit of 4096 bytes.
The code belongs in the API where you construct `app.New`.

```go
app.WithPublicLimit("form", app.PublicLimit{Burst: 10, Every: 6 * time.Second}),
app.WithPublicRoute("POST /api/form", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Message string `json:"message"`
	}
	if err := httpx.DecodeJSON(r, &input); err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return
	}
	if strings.TrimSpace(input.Message) == "" {
		httpx.WriteProblem(w, r, httpx.Problem{
			Status: http.StatusBadRequest,
			Detail: "The form has no message.\nTry: enter a message.",
		})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}), app.PublicRateLimit("form"), app.PublicMaxBody(4096)),
```

Import `net/http`, `strings`, `time`, `kit/app`, and `kit/httpx` with their full module paths as needed.
The example validates a message and answers 204.
Add your own storage after validation.

## Classes and checks

Each client has one bucket for each class.
Routes in the same class share that bucket.
An IPv6 client shares the bucket of its /64 and the wider bucket of its /48.

| Class | Burst | Every | What takes a token |
| --- | --- | --- | --- |
| `public` | 60 | 1 s | Each request that passes the check. This is the default class. |
| `webhook` | 20 | 3 s | Only a failure that the handler counts. |

`PublicRateLimit("name")` selects a class.
A class name must match `^[a-z][a-z0-9_]{0,31}$`.
A custom class inherits the settings of `public` until you configure it.
`WithPublicLimit` overrides the environment for that class.
Zero `Burst` and `Every` keep the inherited numbers.
Set `FailuresOnly: true` when you configure a class that must count only failed checks.

An ordinary check runs before the body limit and the handler.
A refusal reads no body and makes no database call.
The answer is 429 with problem type suffix `rate_limited`, `Cache-Control: no-store`, and `Retry-After` in whole seconds.
The detail gives the wait time without an address, a key, or a class name.

`NoPublicRateLimit()` removes the rate check from one route.
`WithPublicLimit("name", app.PublicLimit{Off: true})` disables one class.
An unlimited route allows repeated costly work from one client.
Keep a body limit and another protection when you disable the check.

## Vendor signatures

Select `app.PublicRateLimit("webhook")` when you mount a vendor handler.
The webhook handler and the voice tool handler use this class.
Its `FailuresOnly` setting permits every request to reach verification.
A valid signature never takes a token and never gets 429 from this limit.

A handler calls `app.CountPublicFailure(r)` only after a check fails.
If the call returns true, answer with `app.WritePublicRateLimited(w, r)`.
Otherwise, preserve the error status of the handler.
These helpers do not count an ordinary class or a request outside a public route.

The webhook handler counts an unknown source, an oversized body, a read error, or a failed signature.
A valid event with unreadable metadata still gets 204 and a stored row with `meta_error`.
A duplicate also gets 204 without a failure count.
The voice tool handler counts only a failed signature.
The billing webhook stays inside the app middleware and has no public limit.

## Requests in flight

Each process permits 64 public requests at the same time by default.
A request takes a slot before the rate check or the body read.
It releases the slot when the handler returns.
This semaphore also applies when you disable the rate check.
Other routes use no slot.

When all slots are occupied, the next public request gets 503 without a body read.
The answer has type suffix `public_busy`, `Retry-After: 1`, and `Cache-Control: no-store`.
A valid vendor event can get this answer and can be sent again.
The server has a read timeout of 30 seconds to bound slow bodies.

## Environment and proxies

Set these variables in the environment of the API process.
Invalid values stop `app.New` with the variable name and a `Try:` line.

| Variable | Default | Meaning |
| --- | --- | --- |
| `PUBLIC_RATE_LIMIT` | `on` | `off` disables each class unless a code option overrides it. |
| `PUBLIC_RATE_LIMIT_<CLASS>` | The class defaults | `off`, or `burst=<n>,every=<duration>`. Each key is optional. |
| `PUBLIC_RATE_LIMIT_CLIENTS` | `65536` | The bound of stored buckets for all public classes, from 1024 to 4194304. |
| `PUBLIC_MAX_IN_FLIGHT` | `64` | The bound of simultaneous public requests for each process, from 1 to 4096. |
| `SPINUP_API_REPLICAS` | `1` | The count of API processes, from 1 to 64. |

The burst range is 1 to 10000.
The interval range is 1 ms to 24 h.
An environment variable for a class that no route names causes one startup warning.
`WithPublicMaxInFlight(n)` overrides `PUBLIC_MAX_IN_FLIGHT`.

The default proxies come from `AUTH_TRUSTED_PROXIES`, then `private`.
`WithPublicTrustedProxies(items...)` overrides that setting for public routes.
Use CIDRs, addresses, `private`, `loopback`, or `none`.
Only trusted peers can supply `X-Forwarded-For`.
A trusted loopback peer without a client address is exempt from the rate check.
Other trusted peers without a client address share an infrastructure bucket.

See [Sign-in security](auth-security.md#which-address-is-the-client) for the client rules.
The public limiter and the auth limiter use the same implementation.
They keep separate buckets.

## Division by replicas

Set `SPINUP_API_REPLICAS` to the number of API processes.
For a burst B, interval E, and process count N, each process uses `ceil(B / N)` and `E * N`.
The infrastructure bucket and auth classes use the same division.
The semaphore size does not change with N.

With round robin routing, one client receives about the full limit across the processes.
If one process receives every request, the client receives 1/N of the rate.
A deploy creates empty buckets and permits a new burst at each color change.
Rounding can add a burst for each process above the full limit.
This is an approximate limit held in process memory, rather than an exact global count.

## Signals

The API writes one warning each minute when it refused public requests.
The warning gives the count for each class and has no client address.
The counter `app.public_rate_limited` has the attribute `class`.
Prometheus exposes it as `app_public_rate_limited_total`.

See [Signed webhooks](webhooks.md#public-limit) for the vendor status and storage rules.
