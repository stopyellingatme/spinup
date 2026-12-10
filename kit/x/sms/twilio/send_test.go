package twilio_test

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio/twiliofake"
)

func outbound() sms.Outbound { return sms.Outbound{To: person, From: numA, Body: testBody} }

// TestSend checks the request of ADR 0050 section 9.3.
func TestSend(t *testing.T) {
	t.Parallel()
	f, p := newPair(t)
	id, err := p.Send(t.Context(), outbound())
	if err != nil {
		t.Fatal(err)
	}
	reqs := f.Requests()
	if len(reqs) != 1 {
		t.Fatalf("the fake got %d requests, want 1", len(reqs))
	}
	r := reqs[0]
	if r.Method != http.MethodPost || r.Path != sendPath {
		t.Fatalf("request = %s %s, want POST %s", r.Method, r.Path, sendPath)
	}
	form, err := url.ParseQuery(string(r.Body))
	if err != nil {
		t.Fatal(err)
	}
	want := url.Values{"To": {person}, "From": {numA}, "Body": {testBody}}
	if form.Encode() != want.Encode() {
		t.Fatalf("form = %v, want only To, From, and Body: %v", form, want)
	}
	if got := r.Header.Get("Content-Type"); got != "application/x-www-form-urlencoded" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got, wantAuth := r.Header.Get("Authorization"), "Basic "+base64.StdEncoding.EncodeToString([]byte(testSID+":"+testToken)); got != wantAuth {
		t.Fatalf("Authorization = %q, want HTTP Basic of the account SID and the token", got)
	}
	for name := range r.Header {
		if strings.Contains(strings.ToLower(name), "idempotency") {
			t.Fatalf("the send has the header %s, and the transport could send the write again", name)
		}
	}
	msgs := f.Messages()
	if len(msgs) != 1 || msgs[0].SID != id || msgs[0].To != person || msgs[0].From != numA || msgs[0].Body != testBody || msgs[0].Status != "queued" {
		t.Fatalf("id = %s, messages = %+v", id, msgs)
	}
}

// wantSendError checks the outcome and the code of a send, and the code pattern of sms.SendError.
func wantSendError(t *testing.T, err error, outcome sms.Outcome, code string) {
	t.Helper()
	var se *sms.SendError
	if !errors.As(err, &se) {
		t.Fatalf("error %v (%T), want *sms.SendError", err, err)
	}
	if se.Adapter != "twilio" || se.Outcome != outcome || se.Code != code {
		t.Fatalf("SendError = %+v, want the adapter twilio, the outcome %s, and the code %s", se, outcome, code)
	}
	if !codePattern.MatchString(se.Code) {
		t.Fatalf("the code %q does not match %s", se.Code, codePattern)
	}
}

// TestSendResultsFake covers the rows of ADR 0050 section 9.4 with the fake, and the single request of 5.5.
func TestSendResultsFake(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name         string
		status, code int
		outcome      sms.Outcome
		wantCode     string
	}{
		{"opted out", 400, 21610, sms.OptedOut, "21610"},
		{"another vendor code", 400, 21211, sms.Rejected, "21211"},
		{"400 with no code", 400, 0, sms.Rejected, "http_400"},
		{"401", 401, 20003, sms.NotSent, "http_401"},
		{"403", 403, 0, sms.NotSent, "http_403"},
		{"404", 404, 20404, sms.NotSent, "http_404"},
		{"429", 429, 20429, sms.NotSent, "http_429"},
		{"another 4xx", 409, 0, sms.Rejected, "http_409"},
		{"413", 413, 0, sms.Rejected, "http_413"},
		{"500", 500, 0, sms.Unknown, "http_500"},
		{"503", 503, 0, sms.Unknown, "http_503"},
		{"a 3xx", 302, 0, sms.Unknown, "http_302"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, p := newPair(t)
			f.FailNext(sendPath, c.status, c.code)
			id, err := p.Send(t.Context(), outbound())
			if id != "" {
				t.Fatalf("id = %q, want empty", id)
			}
			wantSendError(t, err, c.outcome, c.wantCode)
			if n := len(f.Requests()); n != 1 {
				t.Fatalf("the fake got %d requests, want exactly 1", n)
			}
			if len(f.Messages()) != 0 {
				t.Fatal("the fake stored a text")
			}
		})
	}
}

// TestSendRefusalsOfTheFake checks the answers of the fake itself (T7, T8, T9) through the adapter.
func TestSendRefusalsOfTheFake(t *testing.T) {
	t.Parallel()
	f, p := newPair(t)
	long := outbound()
	long.Body = strings.Repeat("a", 1601)
	_, err := p.Send(t.Context(), long)
	wantSendError(t, err, sms.Rejected, "21617")
	other := outbound()
	other.From = numFree
	_, err = p.Send(t.Context(), other)
	wantSendError(t, err, sms.Rejected, "21606")
	if _, err := f.Inbound(t.Context(), twiliofake.InboundInput{From: person, To: numA, Body: "stop"}); err != nil {
		t.Fatal(err)
	}
	_, err = p.Send(t.Context(), outbound())
	wantSendError(t, err, sms.OptedOut, "21610")
	if n := len(f.Requests()); n != 3 {
		t.Fatalf("the fake got %d requests, want 3", n)
	}
}

// answer is a transport that answers each request with status and body, and counts the requests.
func answer(n *atomic.Int32, status int, body string) http.RoundTripper {
	return roundTrip(func(r *http.Request) (*http.Response, error) {
		n.Add(1)
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
}

// TestSendResultsTransport covers the rows of ADR 0050 section 9.4 that the fake cannot give, and the single request of 5.5.
func TestSendResultsTransport(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		rt       func(n *atomic.Int32) http.RoundTripper
		timeout  bool
		outcome  sms.Outcome
		wantCode string
	}{
		{"201 with no sid", func(n *atomic.Int32) http.RoundTripper { return answer(n, 201, `{"status":"queued"}`) }, false, sms.Unknown, "http_201"},
		{"200 that is not JSON", func(n *atomic.Int32) http.RoundTripper { return answer(n, 200, `<html></html>`) }, false, sms.Unknown, "http_200"},
		{"400 with a code that is not a number", func(n *atomic.Int32) http.RoundTripper { return answer(n, 400, `{"code":"x"}`) }, false, sms.Rejected, "http_400"},
		{"a dial error", func(n *atomic.Int32) http.RoundTripper {
			return roundTrip(func(*http.Request) (*http.Response, error) {
				n.Add(1)
				return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
			})
		}, false, sms.NotSent, "dial"},
		{"a failure after the request left", func(n *atomic.Int32) http.RoundTripper {
			return roundTrip(func(r *http.Request) (*http.Response, error) {
				n.Add(1)
				_, _ = io.ReadAll(r.Body)
				return nil, &net.OpError{Op: "read", Net: "tcp", Err: io.ErrUnexpectedEOF}
			})
		}, false, sms.Unknown, "network"},
		{"the time limit", func(n *atomic.Int32) http.RoundTripper {
			return roundTrip(func(r *http.Request) (*http.Response, error) {
				n.Add(1)
				_, _ = io.ReadAll(r.Body)
				<-r.Context().Done()
				return nil, r.Context().Err()
			})
		}, true, sms.Unknown, "network"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var n atomic.Int32
			p := newProvider(t, c.rt(&n))
			ctx := t.Context()
			if c.timeout {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
				defer cancel()
			}
			_, err := p.Send(ctx, outbound())
			wantSendError(t, err, c.outcome, c.wantCode)
			if got := n.Load(); got != 1 {
				t.Fatalf("the transport saw %d requests, want exactly 1", got)
			}
		})
	}
}

// TestRedact checks ADR 0050 section 9.5.
func TestRedact(t *testing.T) {
	t.Parallel()
	f, p := newPair(t)
	ctx := t.Context()
	id, err := p.Send(ctx, outbound())
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Redact(ctx, id); err != nil {
		t.Fatal(err)
	}
	reqs := f.Requests()
	r := reqs[len(reqs)-1]
	path := "/2010-04-01/Accounts/" + testSID + "/Messages/" + id + ".json"
	if r.Method != http.MethodPost || r.Path != path || string(r.Body) != "Body=" {
		t.Fatalf("redact request = %s %s %q, want POST %s with Body=", r.Method, r.Path, r.Body, path)
	}
	if msgs := f.Messages(); len(msgs) != 1 || msgs[0].Body != "" {
		t.Fatalf("messages after the redact = %+v, want an empty body", msgs)
	}
	// A second call and a message that is gone are a success.
	if err := p.Redact(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := p.Redact(ctx, "SM00000000000000000000000000009999"); err != nil {
		t.Fatalf("a 404 is a success: %v", err)
	}
	// A 500 is an error.
	f.FailNext(path, 500, 0)
	before := len(f.Requests())
	err = p.Redact(ctx, id)
	wantTry(t, err)
	if n := len(f.Requests()) - before; n != 1 {
		t.Fatalf("the redact sent %d requests, want 1", n)
	}
	// An ID that is not a message SID makes no request.
	before = len(f.Requests())
	wantTry(t, p.Redact(ctx, "../Messages"))
	wantTry(t, p.Redact(ctx, ""))
	if len(f.Requests()) != before {
		t.Fatal("a redact with a bad ID made a request")
	}
	// A network error is an error with a Try: line.
	var n atomic.Int32
	broken := newProvider(t, roundTrip(func(*http.Request) (*http.Response, error) {
		n.Add(1)
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	}))
	wantTry(t, broken.Redact(ctx, id))
	if n.Load() != 1 {
		t.Fatalf("the redact sent %d requests, want 1", n.Load())
	}
}
