package twilio_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio/twiliofake"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

func TestConfirmInbound(t *testing.T) {
	f, p := newPair(t)
	input := twiliofake.InboundInput{From: person, To: numA, Body: "  Synthetic reply\n"}
	sid, err := f.Inbound(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	in := sms.Inbound{ID: sid, From: input.From, To: input.To, Body: input.Body}
	if err := p.ConfirmInbound(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	requests := f.Requests()
	r := requests[len(requests)-1]
	if r.Method != http.MethodGet || r.Path != strings.TrimSuffix(sendPath, ".json")+"/"+sid+".json" {
		t.Fatalf("confirmation request = %s %s", r.Method, r.Path)
	}
	for _, field := range []string{"From", "To", "Body", "ID", "path"} {
		t.Run(field, func(t *testing.T) {
			changed := in
			switch field {
			case "From":
				changed.From = strings.TrimPrefix(in.From, "+")
			case "To":
				changed.To = strings.TrimPrefix(in.To, "+")
			case "Body":
				changed.Body = strings.TrimSpace(in.Body)
			case "ID":
				changed.ID = "SMmissing"
			case "path":
				changed.ID = "../Messages"
			}
			if err := p.ConfirmInbound(t.Context(), changed); !errors.Is(err, webhooks.ErrUnresolved) {
				t.Fatalf("ConfirmInbound = %v, want a permanent refusal", err)
			}
		})
	}
	// A sent text has the same fields, but it is not an inbound text.
	sent, err := p.Send(t.Context(), sms.Outbound{From: numA, To: person, Body: "reply"})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.ConfirmInbound(t.Context(), sms.Inbound{ID: sent, From: numA, To: person, Body: "reply"}); !errors.Is(err, webhooks.ErrUnresolved) {
		t.Fatalf("an outbound record gave %v, want a permanent refusal", err)
	}
}

func TestConfirmInboundFailures(t *testing.T) {
	in := sms.Inbound{ID: "SMread", From: markerNumber, To: numA, Body: markerBody}
	for _, c := range []struct {
		name   string
		status int
		body   string
		cause  error
		refuse bool
	}{
		{name: "network", cause: errors.New(markerBody + markerNumber + markerToken)},
		{name: "rate limit", status: 429},
		{name: "vendor failure", status: 503},
		{name: "credentials", status: 401},
		{name: "missing", status: 404, refuse: true},
		{name: "invalid JSON", status: 200, body: "{" + markerBody},
		{name: "large response", status: 200, body: strings.Repeat("x", (4<<20)+1)},
		{name: "missing fields", status: 200, body: `{"direction":"inbound"}`, refuse: true},
		{name: "null body", status: 200, body: `{"direction":"inbound","body":null}`, refuse: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			calls := 0
			p := newProvider(t, roundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				if c.cause != nil {
					return nil, c.cause
				}
				return &http.Response{StatusCode: c.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(c.body)), Request: r}, nil
			}))
			err := p.ConfirmInbound(t.Context(), in)
			if err == nil || errors.Is(err, webhooks.ErrUnresolved) != c.refuse || calls != 1 {
				t.Fatalf("ConfirmInbound = %v, calls=%d, want refusal=%v", err, calls, c.refuse)
			}
			for _, text := range errorTexts(err) {
				for _, marker := range []string{markerNumber, markerDigits, markerBody, markerToken} {
					if strings.Contains(text, marker) {
						t.Fatalf("confirmation error contains a private marker: %q", text)
					}
				}
			}
		})
	}
}

func TestConfirmInboundEmptyBody(t *testing.T) {
	in := sms.Inbound{ID: "SMempty", From: person, To: numA}
	body, err := json.Marshal(map[string]string{"direction": "inbound", "from": person, "to": numA, "body": ""})
	if err != nil {
		t.Fatal(err)
	}
	p := newProvider(t, roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
	}))
	if err := p.ConfirmInbound(t.Context(), in); err != nil {
		t.Fatal(err)
	}
}

func TestConfirmationWarning(t *testing.T) {
	_, p := newPair(t)
	var logs bytes.Buffer
	svc, err := sms.New(lazyPool(t), p, sms.WithReceiver(p), sms.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatal(err)
	}
	b, err := svc.Binding(nil)
	if err != nil {
		t.Fatal(err)
	}
	form := twiliofake.Form(testSID, "SMmissing", twiliofake.InboundInput{From: markerNumber, To: numA, Body: markerBody})
	_, err = b.Resolver(t.Context(), nil, webhooks.Event{ID: 139, Payload: []byte(form.Encode())})
	if !errors.Is(err, webhooks.ErrUnresolved) {
		t.Fatalf("resolver = %v, want a permanent refusal before any database call", err)
	}
	text := logs.String()
	for _, field := range []string{"level=WARN", "code=sms_inbound_refused", "event_id=139"} {
		if !strings.Contains(text, field) {
			t.Fatalf("warning has no %s: %q", field, text)
		}
	}
	for _, marker := range []string{markerNumber, numA, markerBody, testToken} {
		if strings.Contains(text, marker) {
			t.Fatal("the warning contains private data")
		}
	}
}
