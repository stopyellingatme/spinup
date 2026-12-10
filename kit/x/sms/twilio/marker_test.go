package twilio_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio/twiliofake"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// The markers of TestMarkers. The number is from the range that is reserved for fiction.
const (
	markerNumber = "+15555550199"
	markerDigits = "5555550199"
	markerBody   = "BODY-MARKER-QX7 synthetic"
	markerToken  = "TOKEN-MARKER-QX7"
)

// errorTexts returns the text of err and of each error in its chain. Each error
// of the adapter wraps at most one cause.
func errorTexts(err error) []string {
	var out []string
	for e := err; e != nil; e = errors.Unwrap(e) {
		out = append(out, e.Error())
	}
	return out
}

// TestMarkers checks that a number, a body, and the auth token are in no error
// text and no log line of the adapter (ADR 0050 sections 3.2 and 4.3). It changes
// the default logger, so it does not run in parallel.
func TestMarkers(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	ctx := t.Context()
	f := twiliofake.New(twiliofake.Options{AccountSID: testSID, AuthToken: markerToken})
	f.AddNumber(markerNumber, "")
	p, err := twilio.New(configDev(), twilio.Env{AccountSID: testSID, AuthToken: markerToken}, twilio.WithTransport(f.Transport()))
	if err != nil {
		t.Fatal(err)
	}
	m := sms.Outbound{To: markerNumber, From: markerNumber, Body: markerBody}
	var errs []error
	keep := func(err error) {
		if err == nil {
			t.Fatalf("got no error, want an error for the marker test (error %d)", len(errs)+1)
		}
		errs = append(errs, err)
	}
	for _, c := range []struct{ status, code int }{{400, 21610}, {400, 21211}, {401, 20003}, {429, 0}, {409, 0}, {500, 0}, {302, 0}} {
		f.FailNext("/2010-04-01/Accounts/"+testSID+"/Messages.json", c.status, c.code)
		_, err := p.Send(ctx, m)
		keep(err)
	}
	// The fake refuses a body that is too long, and a sender that it does not have.
	long := m
	long.Body = strings.Repeat(markerBody, 100)
	_, err = p.Send(ctx, long)
	keep(err)
	other := m
	other.From = "+15555550198"
	_, err = p.Send(ctx, other)
	keep(err)
	// Transports that fail, with the markers in the text of the cause.
	cause := "refused " + markerNumber + " " + markerBody + " " + markerToken
	for _, rt := range []http.RoundTripper{
		roundTrip(func(*http.Request) (*http.Response, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New(cause)}
		}),
		roundTrip(func(r *http.Request) (*http.Response, error) {
			_, _ = io.ReadAll(r.Body)
			return nil, &net.OpError{Op: "read", Net: "tcp", Err: fmt.Errorf("%s: %w", cause, io.ErrUnexpectedEOF)}
		}),
		roundTrip(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"to":"` + markerNumber + `","body":"` + markerBody + `"}`)), Request: r}, nil
		}),
		roundTrip(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"code":21211,"message":"The number ` + markerNumber + ` is not valid"}`)), Request: r}, nil
		}),
	} {
		q, err := twilio.New(configDev(), twilio.Env{AccountSID: testSID, AuthToken: markerToken}, twilio.WithTransport(rt))
		if err != nil {
			t.Fatal(err)
		}
		_, err = q.Send(ctx, m)
		keep(err)
		// A redact over the answer of 201 is a success, so only an error counts.
		if err := q.Redact(ctx, "SM00000000000000000000000000000001"); err != nil {
			errs = append(errs, err)
		}
	}
	// A redact that the vendor refuses.
	f.FailNext("/2010-04-01/Accounts/"+testSID+"/Messages/SM1.json", 500, 0)
	keep(p.Redact(ctx, "SM1"))
	// The config errors.
	_, err = twilio.New(configDev(), twilio.Env{AuthToken: markerToken})
	keep(err)
	_, err = twilio.New(configDev(), twilio.Env{AuthToken: markerToken, APIBase: "http://127.0.0.1:1"})
	keep(err)
	// The signature check and the parse.
	form := twiliofake.Form(testSID, "SM1", twiliofake.InboundInput{From: markerNumber, To: markerNumber, Body: markerBody})
	keep(p.Source().Verify(webhooks.Request{Header: http.Header{}, Body: []byte(form.Encode()), URL: hookURL}))
	keep(p.Source().Verify(webhooks.Request{Header: http.Header{twilio.SignatureHeader: {"bad"}}, Body: []byte(form.Encode() + "%zz"), URL: hookURL}))
	form.Del("MessageSid")
	_, err = p.Source().Meta([]byte(form.Encode()))
	keep(err)
	_, err = p.ParseInbound([]byte(form.Encode()))
	keep(err)

	for _, err := range errs {
		for _, text := range errorTexts(err) {
			for _, marker := range []string{markerDigits, "BODY-MARKER", markerToken} {
				if strings.Contains(text, marker) {
					t.Errorf("the error text %q holds the marker %q", text, marker)
				}
			}
		}
	}
	for _, marker := range []string{markerDigits, "BODY-MARKER", markerToken} {
		if strings.Contains(logs.String(), marker) {
			t.Errorf("a log line holds the marker %q:\n%s", marker, logs.String())
		}
	}
}
