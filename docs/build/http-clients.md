---
title: Outbound HTTP clients
parent: Build your app
nav_order: 23
---

# Outbound HTTP clients

Use `kit/httpc` to call an outside service with a deadline, tracing, and a limit on the response body.
The client follows no redirect and writes no logs.
`Do` returns each HTTP status, including errors, with the complete response body.
`JSON` returns `*httpc.StatusError` for each status outside 2xx.
Its error text excludes the response body and header values.

The default transport checks each destination address at dial time.
A loopback base permits only loopback addresses. Other bases require public unicast addresses.
The default transport does not use a proxy. Supply a transport to use a proxy.
A supplied transport has no destination guard.

Create an API app for this example:

```console
$ spinup new sample --module example.com/sample --api-only --no-git --non-interactive
...
$ cd sample/api
$ mkdir -p internal/example
```

## Create the adapter

Save this file as `api/internal/example/client.go` from the app root.
The default deadline is 30 seconds, and the default body limit is 4 MiB.
The example uses smaller limits.

```go
package example

import (
    "context"
    "errors"
    "net/http"
    "net/url"
    "os"
    "time"

    "github.com/stopyellingatme/spinup/kit/config"
    "github.com/stopyellingatme/spinup/kit/httpc"
)

type Client struct {
    http *httpc.Client
}

type Item struct {
    ID string `json:"id"`
}

func New(cfg config.Base, credential string, transport http.RoundTripper) (*Client, error) {
    base, err := httpc.APIBase(cfg.Env, "EXAMPLE_API_BASE",
        os.Getenv("EXAMPLE_API_BASE"), "https://api.example.com/v1")
    if err != nil {
        return nil, err
    }
    client, err := httpc.New(httpc.Options{
        Name: "example",
        BaseURL: base,
        Timeout: 10 * time.Second,
        MaxResponseBytes: 1 << 20,
        Header: http.Header{"Authorization": {"Bearer " + credential}},
        Transport: transport,
    })
    if err != nil {
        return nil, err
    }
    return &Client{http: client}, nil
}

// Read repeats a read after a network error, a 429, or a 5xx.
func (c *Client) Read(ctx context.Context) (Item, error) {
    var item Item
    err := httpc.Retry(ctx, 3, httpc.Backoff{},
        func(ctx context.Context, attempt int) (bool, error) {
            err := c.http.JSON(ctx, http.MethodGet, "/items/current", nil, &item)
            var status *httpc.StatusError
            var network *url.Error
            again := errors.As(err, &network)
            if errors.As(err, &status) {
                again = status.Status == http.StatusTooManyRequests ||
                    (status.Status >= 500 && status.Status < 600)
            }
            return again, err
        })
    return item, err
}

// Create sends one write without an idempotency header or an explicit retry.
func (c *Client) Create(ctx context.Context, item Item) error {
    return c.http.JSON(ctx, http.MethodPost, "/items", item, nil)
}
```

Pass the context of the request or job to each call.
The context can end a call before the deadline of the client.
`Retry` counts the first call in its limit of three calls.
`Backoff` uses full jitter, a base of 500 ms, and a maximum of 30 seconds.
Use `RetryAfter` to read a service hint as seconds or an HTTP date.
Use `Sleep` to wait with the context of the caller.

## Select a fake address

The adapter reads `EXAMPLE_API_BASE` and passes its value to `APIBase`.
The package reads no environment variable.
An empty value selects the real address in every environment.
A value in `production` fails, even when the value equals the real address.
Remove the variable before a production deploy.

In `dev`, an override must use HTTPS or HTTP on a loopback host.
The loopback hosts are `localhost`, `127.0.0.0/8`, and `::1`.
The URL needs a host and must contain no credentials, query, or fragment.
A base path such as `/v1` stays before each request path.

Send credentials in headers.
Never put credentials in a path or query because tracing records the URL.
The span name is the method and service name, such as `GET example`.

## Understand transport repeats

One `Do` call calls `RoundTrip` once.
The standard transport can repeat a request after a failure on a reused connection:

| Request | Transport action |
| --- | --- |
| No request byte was sent | Send it on a new connection |
| `GET`, `HEAD`, `OPTIONS`, or `TRACE` | Send it again |
| `Idempotency-Key` or `X-Idempotency-Key` is present | Send it again with the same body and header |
| Each other request after any byte was sent | Return the error |

With HTTP/2, the transport can repeat a request when the server refused its stream before processing it.
The client creates requests with the usual `net/http` body replay support.
It adds no idempotency header.

An idempotency header permits the transport to repeat a write.
Set it only when the service documents that the repeat is safe.
Keep its value the same across all tries of one job.
Derive that value from the job arguments.
When no safe repeat exists, return the error.
Before a job repeats a write, read what exists at the service.
A custom transport has its own rules, which the caller owns.

## Test without a server

Save this file as `api/internal/example/client_test.go` from the app root.
The fake replaces the transport and needs no socket.

```go
package example

import (
    "context"
    "io"
    "net/http"
    "strings"
    "testing"

    "github.com/stopyellingatme/spinup/kit/config"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
    return f(r)
}

func TestAdapter(t *testing.T) {
    t.Setenv("EXAMPLE_API_BASE", "")
    calls := 0
    fake := roundTripFunc(func(r *http.Request) (*http.Response, error) {
        calls++
        if r.URL.Path != "/v1/items/current" {
            t.Errorf("path = %q", r.URL.Path)
        }
        if r.Header.Get("Authorization") != "Bearer example-value" {
            t.Error("credential header is missing")
        }
        return &http.Response{
            StatusCode: http.StatusOK,
            Header: make(http.Header),
            Body: io.NopCloser(strings.NewReader(`{"id":"item-1","extra":true}`)),
        }, nil
    })
    client, err := New(config.Base{Env: "dev"}, "example-value", fake)
    if err != nil {
        t.Fatal(err)
    }
    item, err := client.Read(context.Background())
    if err != nil || item.ID != "item-1" || calls != 1 {
        t.Fatalf("item = %v, calls = %d, error = %v", item, calls, err)
    }
}
```

Run the test from `api/` after you save both files:

```sh
go test -race ./internal/example
```
