package httpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Options configure one client.
type Options struct {
	// Name is the short name of the service. Required. It is a span attribute.
	Name string
	// BaseURL is the scheme, the host, and an optional path prefix. Required.
	BaseURL string
	// Timeout is the limit from the send to the last response byte. Zero means 30 seconds.
	Timeout time.Duration
	// MaxResponseBytes is the limit of one answer body. Zero means 4 MiB.
	MaxResponseBytes int64
	// Header is sent with each request, for example Authorization.
	Header http.Header
	// Transport replaces the network. Zero means a guarded clone of http.DefaultTransport.
	// To use a proxy, supply a transport. The destination guard does not apply to it.
	Transport http.RoundTripper
}

// Client calls one service. It is safe for use by many goroutines.
type Client struct {
	name    string
	base    *url.URL
	timeout time.Duration
	limit   int64
	header  http.Header
	http    *http.Client
}

// New checks the options and returns a client. A client is safe for use by many goroutines.
func New(o Options) (*Client, error) {
	if strings.TrimSpace(o.Name) == "" {
		return nil, fmt.Errorf("create HTTP client: the service name is empty\nTry: supply a service name")
	}
	base, err := parseBase(o.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("create HTTP client: %w\nTry: supply an HTTPS base URL or an HTTP loopback URL without credentials, a query, or a fragment", err)
	}
	if o.Timeout < 0 || o.MaxResponseBytes < 0 {
		return nil, fmt.Errorf("create HTTP client: the timeout or body limit is negative\nTry: supply positive limits or use zero for the defaults")
	}
	if o.Timeout == 0 {
		o.Timeout = 30 * time.Second
	}
	if o.MaxResponseBytes == 0 {
		o.MaxResponseBytes = 4 << 20
	}
	transport := o.Transport
	if transport == nil {
		defaultTransport := http.DefaultTransport.(*http.Transport).Clone()
		defaultTransport.Proxy = nil
		dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: dialControl(base)}
		defaultTransport.DialContext = dialer.DialContext
		transport = defaultTransport
	}
	transport = otelhttp.NewTransport(transport,
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string { return r.Method + " " + o.Name }),
		otelhttp.WithSpanOptions(trace.WithAttributes(attribute.String("httpc.service.name", o.Name))),
	)
	header := make(http.Header)
	copyHeader(header, o.Header)
	return &Client{name: o.Name, base: base, timeout: o.Timeout, limit: o.MaxResponseBytes, header: header, http: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// Request is one call.
type Request struct {
	// Method is the HTTP method. Required.
	Method string
	// Path starts with "/" and is joined to the base URL.
	Path  string
	Query url.Values
	// Header is added to the client header. A name in both takes the request value.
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

// ErrResponseTooLarge marks an answer body over MaxResponseBytes.
var ErrResponseTooLarge = errors.New("httpc: the response body is over the limit")

// Do gives req to the transport one time. The standard transport can repeat a request as documented by this package.
// It returns a Response for each HTTP status. It returns an error only when no complete answer arrived.
func (c *Client) Do(ctx context.Context, req Request) (*Response, error) {
	if req.Method == "" || !strings.HasPrefix(req.Path, "/") {
		return nil, c.failure(req, errors.New("the method is empty or the path does not start with /"), "supply a method and a path that starts with /")
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	endpoint := c.base.JoinPath(req.Path)
	endpoint.RawQuery = req.Query.Encode()
	var body io.Reader
	if req.Body != nil {
		body = bytes.NewReader(req.Body)
	}
	r, err := http.NewRequestWithContext(ctx, req.Method, endpoint.String(), body)
	if err != nil {
		return nil, c.failure(req, err, "check the request method and path")
	}
	r.Header = c.header.Clone()
	copyHeader(r.Header, req.Header)
	if req.Body != nil && r.Header.Get("Content-Type") == "" {
		r.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(r)
	if err != nil {
		var refused *destinationError
		if errors.As(err, &refused) {
			return nil, c.failure(req, refused, "check the service address")
		}
		return nil, c.failure(req, err, "check the connection and the request deadline")
	}
	defer func() { _ = res.Body.Close() }()
	// Read one extra byte without overflowing when the limit is the largest int64.
	data, err := io.ReadAll(io.LimitReader(res.Body, c.limit))
	if err != nil {
		return nil, c.failure(req, err, "check the connection and the response body")
	}
	var extra [1]byte
	n, err := io.ReadFull(res.Body, extra[:])
	if n > 0 {
		return nil, c.failure(req, ErrResponseTooLarge, "reduce the response size or increase MaxResponseBytes")
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, c.failure(req, err, "check the connection and the response body")
	}
	return &Response{Status: res.StatusCode, Header: res.Header.Clone(), Body: data}, nil
}

func copyHeader(dst, src http.Header) {
	for name, values := range src {
		dst[http.CanonicalHeaderKey(name)] = append([]string(nil), values...)
	}
}
func (c *Client) failure(req Request, err error, try string) error {
	return fmt.Errorf("%s %s %s failed: %w\nTry: %s", c.name, req.Method, req.Path, err, try)
}

// JSON sends in as a JSON body. It sends no body when in is nil.
// It decodes a 2xx answer into out and accepts unknown fields. It does not decode when out is nil.
// Each other status returns *StatusError.
func (c *Client) JSON(ctx context.Context, method, path string, in, out any) error {
	req := Request{Method: method, Path: path}
	if in != nil {
		body, err := json.Marshal(in)
		if err != nil {
			return c.failure(req, err, "supply input that can be encoded as JSON")
		}
		req.Body = body
	}
	res, err := c.Do(ctx, req)
	if err != nil {
		return err
	}
	if res.Status < 200 || res.Status >= 300 {
		body := res.Body
		if len(body) > 4096 {
			body = body[:4096]
		}
		return &StatusError{Status: res.Status, Header: res.Header, Body: body, name: c.name, method: method, path: path}
	}
	if out != nil {
		if err := json.Unmarshal(res.Body, out); err != nil {
			return c.failure(req, errors.New("the response is not valid JSON for the destination"), "check the response format and the destination type")
		}
	}
	return nil
}

// StatusError is an answer of JSON with a status outside 2xx.
type StatusError struct {
	Status int
	Header http.Header
	// Body holds at most the first 4096 bytes of the answer.
	Body               []byte
	name, method, path string
}

// Error names the failed call and status. It holds no body or header value.
func (e *StatusError) Error() string {
	return fmt.Sprintf("%s %s %s failed: HTTP status %d\nTry: check the service status and the request", e.name, e.method, e.path, e.Status)
}

// APIBase returns the base URL of a vendor client.
// env is config.Base.Env. variable is the name of the variable, for the error text.
// value is the value of the variable. real is the address of the vendor.
func APIBase(env, variable, value, real string) (string, error) {
	if value == "" {
		return real, nil
	}
	if env == "production" {
		return "", fmt.Errorf("select HTTP base URL: %s is set in production\nTry: remove %s", variable, variable)
	}
	if _, err := parseBase(value); err != nil {
		return "", fmt.Errorf("select HTTP base URL: %s is invalid: %w\nTry: set %s to an HTTPS URL or an HTTP loopback URL without credentials, a query, or a fragment", variable, err, variable)
	}
	return value, nil
}

func parseBase(value string) (*url.URL, error) {
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return nil, errors.New("the base URL needs a host and must have no credentials, query, or fragment")
	}
	loopback := loopbackHost(u.Hostname())
	if u.Scheme != "https" && (u.Scheme != "http" || !loopback) {
		return nil, errors.New("the base URL requires HTTPS except for a loopback host")
	}
	return u, nil
}

func loopbackHost(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

type destinationError struct{ address string }

func (e *destinationError) Error() string { return fmt.Sprintf("address %s is not public", e.address) }

func dialControl(base *url.URL) func(string, string, syscall.RawConn) error {
	loopback := loopbackHost(base.Hostname())
	return func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return &destinationError{address: address}
		}
		ip, err := netip.ParseAddr(host)
		if err != nil {
			return &destinationError{address: host}
		}
		ip = ip.Unmap()
		if (loopback && ip.IsLoopback()) || (!loopback && publicAddress(ip)) {
			return nil
		}
		return &destinationError{address: host}
	}
}

func publicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, prefix := range reservedPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

// reservedPrefixes are ranges that are not public, beyond the netip checks.
// The IPv6 translation ranges (NAT64, 6to4, Teredo) can carry a private IPv4 address.
var reservedPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/32", "2001:db8::/32", "2002::/16", "fec0::/10",
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()
