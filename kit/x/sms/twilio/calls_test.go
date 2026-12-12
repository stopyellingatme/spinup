package twilio_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio/twiliofake"
)

// testTrunk is a synthetic trunk ID.
const testTrunk = "TK0123456789abcdef0123456789abcdef"

var _ sms.CallRouter = (*twilio.Provider)(nil)

// trunkProvider returns an adapter in production with the trunk over rt, with no wait between tries.
func trunkProvider(t *testing.T, rt http.RoundTripper, trunk string) *twilio.Provider {
	t.Helper()
	p, err := twilio.New(config.Base{Env: "production"}, twilio.Env{AccountSID: testSID, AuthToken: testToken, TrunkSID: trunk},
		twilio.WithTransport(rt), twilio.NoWait())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// boughtAtFake buys numFree at the fake through the adapter and returns its SID.
func boughtAtFake(t *testing.T, f *twiliofake.Fake, p *twilio.Provider) string {
	t.Helper()
	f.Offer(numFree)
	o, err := p.BuyNumber(t.Context(), numFree, hookURL, claimTag)
	if err != nil {
		t.Fatal(err)
	}
	return o.ProviderID
}

func numberPathOf(sid string) string {
	return "/2010-04-01/Accounts/" + testSID + "/IncomingPhoneNumbers/" + sid + ".json"
}

// TestRouteCallsRequest checks ADR 0054 section 11.4: one POST with TrunkSid and no other field.
func TestRouteCallsRequest(t *testing.T) {
	t.Parallel()
	f := twiliofake.New(twiliofake.Options{AccountSID: testSID, AuthToken: testToken})
	p := trunkProvider(t, f.Transport(), testTrunk)
	sid := boughtAtFake(t, f, p)
	if err := p.RouteCalls(t.Context(), sid); err != nil {
		t.Fatal(err)
	}
	reqs := f.Requests()
	if len(reqs) != 2 {
		t.Fatalf("the fake got %d requests, want the purchase and one update", len(reqs))
	}
	r := reqs[1]
	if r.Method != http.MethodPost || r.Path != numberPathOf(sid) {
		t.Fatalf("request %s %s, want POST %s", r.Method, r.Path, numberPathOf(sid))
	}
	form, err := url.ParseQuery(string(r.Body))
	if err != nil || form.Encode() != (url.Values{"TrunkSid": {testTrunk}}).Encode() {
		t.Fatalf("form = %v, %v, want only TrunkSid", form, err)
	}
	if got, ok := f.Trunk(numFree); !ok || got != testTrunk {
		t.Fatalf("Trunk = %q, %v, want %s", got, ok, testTrunk)
	}
	for name := range r.Header {
		if strings.Contains(strings.ToLower(name), "idempotency") {
			t.Fatalf("the update has the header %s", name)
		}
	}
	// The purchase holds no trunk (ADR 0054 section 7.3).
	if strings.Contains(string(reqs[0].Body), "Trunk") {
		t.Fatalf("the purchase body %q holds a trunk", reqs[0].Body)
	}
	// A repeat is safe: one more request with the same body.
	if err := p.RouteCalls(t.Context(), sid); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Trunk(numFree); got != testTrunk || len(f.Requests()) != 3 {
		t.Fatalf("after the repeat: Trunk = %q and %d requests", got, len(f.Requests()))
	}
}

// TestRouteCallsAnswers checks that each answer that is not 2xx is an error with the
// status and no body, after one request.
func TestRouteCallsAnswers(t *testing.T) {
	t.Parallel()
	const secretBody = `{"code":20404,"message":"synthetic body text +15555550131","status":404}`
	for _, status := range []int{http.StatusInternalServerError, http.StatusNotFound, http.StatusTooManyRequests, http.StatusUnauthorized} {
		rt := newScript(reply(status, secretBody))
		err := trunkProvider(t, rt, testTrunk).RouteCalls(t.Context(), "PN00000000000000000000000000000007")
		wantTry(t, err)
		if n := rt.count(); n != 1 {
			t.Fatalf("status %d: the transport got %d requests, want 1", status, n)
		}
		if !strings.Contains(err.Error(), strconv.Itoa(status)) || strings.Contains(err.Error(), "synthetic body") || strings.Contains(err.Error(), numFree) {
			t.Fatalf("status %d: error %q, want the status and no body text", status, err)
		}
		if errors.Is(err, sms.ErrCallsNotConfigured) {
			t.Fatalf("status %d: error %v is ErrCallsNotConfigured", status, err)
		}
	}
	// A 2xx answer is a success.
	for _, status := range []int{http.StatusOK, http.StatusAccepted} {
		rt := newScript(reply(status, `{}`))
		if err := trunkProvider(t, rt, testTrunk).RouteCalls(t.Context(), "PN1"); err != nil {
			t.Fatalf("status %d: %v", status, err)
		}
	}
	// A network error is one request and an error.
	rt := newScript(act(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("synthetic network text +15555550131")
	}))
	err := trunkProvider(t, rt, testTrunk).RouteCalls(t.Context(), "PN1")
	wantTry(t, err)
	if rt.count() != 1 || strings.Contains(err.Error(), "synthetic network") {
		t.Fatalf("a network error: %d requests and error %q, want 1 and no text of the transport", rt.count(), err)
	}
	// A provider ID that is not valid gives no request.
	rt = newScript(reply(200, `{}`))
	wantTry(t, trunkProvider(t, rt, testTrunk).RouteCalls(t.Context(), "PN1/../x"))
	if rt.count() != 0 {
		t.Fatal("a provider ID that is not valid made a request")
	}
}

// TestRouteCallsDeadline checks the time limit of 30 seconds of the update.
func TestRouteCallsDeadline(t *testing.T) {
	t.Parallel()
	var left time.Duration
	rt := newScript(act(func(r *http.Request) (*http.Response, error) {
		d, ok := r.Context().Deadline()
		if !ok {
			t.Error("the update has no deadline")
		}
		left = time.Until(d)
		return newScript(reply(200, `{}`)).RoundTrip(r)
	}))
	if err := trunkProvider(t, rt, testTrunk).RouteCalls(context.Background(), "PN1"); err != nil {
		t.Fatal(err)
	}
	if left < 25*time.Second || left > 30*time.Second {
		t.Fatalf("the update had %s left, want about 30s", left)
	}
}

// TestRouteCallsNoTrunk checks ADR 0054 section 11.4: no trunk gives ErrCallsNotConfigured and no request,
// in CheckTrunk and in RouteCalls.
func TestRouteCallsNoTrunk(t *testing.T) {
	t.Parallel()
	rt := newScript(reply(200, `{}`))
	p := trunkProvider(t, rt, "")
	check := p.CheckTrunk()
	wantTry(t, check)
	if !errors.Is(check, sms.ErrCallsNotConfigured) || !strings.Contains(check.Error(), "TWILIO_TRUNK_SID") {
		t.Fatalf("CheckTrunk = %v, want ErrCallsNotConfigured that names TWILIO_TRUNK_SID", check)
	}
	if err := trunkProvider(t, rt, testTrunk).CheckTrunk(); err != nil {
		t.Fatalf("CheckTrunk with a trunk = %v, want nil", err)
	}
	err := p.RouteCalls(t.Context(), "PN1")
	wantTry(t, err)
	if !errors.Is(err, sms.ErrCallsNotConfigured) {
		t.Fatalf("error %v, want ErrCallsNotConfigured", err)
	}
	if !strings.Contains(err.Error(), "TWILIO_TRUNK_SID") {
		t.Fatalf("error %q does not name TWILIO_TRUNK_SID", err)
	}
	if rt.count() != 0 {
		t.Fatalf("the transport got %d requests, want none", rt.count())
	}
}

// TestTrunkValue checks the start check of TWILIO_TRUNK_SID (ADR 0054 section 11.4).
func TestTrunkValue(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"TK0123 456789", " " + testTrunk, testTrunk + " ", strings.Repeat("a", 65), "TK1/../x", "TK1\n"} {
		_, err := twilio.New(config.Base{Env: "production"}, twilio.Env{AccountSID: testSID, AuthToken: testToken, TrunkSID: v})
		wantTry(t, err)
		if !strings.Contains(err.Error(), "TWILIO_TRUNK_SID") || (len(v) > 3 && strings.Contains(err.Error(), v)) {
			t.Fatalf("New with the trunk %q = %q, want an error that names the variable and not the value", v, err)
		}
	}
	for _, v := range []string{"", "T", strings.Repeat("a", 64), testTrunk} {
		if _, err := twilio.New(config.Base{Env: "production"}, twilio.Env{AccountSID: testSID, AuthToken: testToken, TrunkSID: v}); err != nil {
			t.Fatalf("New with the trunk %q: %v", v, err)
		}
	}
}

// TestRouteCallsKeepsTexts checks T32: after the update, a text to the number still
// goes to its SmsUrl, and a send from it still works.
func TestRouteCallsKeepsTexts(t *testing.T) {
	t.Parallel()
	target := &inProcess{h: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })}
	f := twiliofake.New(twiliofake.Options{AccountSID: testSID, AuthToken: testToken, Client: &http.Client{Transport: target}})
	p := trunkProvider(t, f.Transport(), testTrunk)
	sid := boughtAtFake(t, f, p)
	if err := p.RouteCalls(t.Context(), sid); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Inbound(t.Context(), twiliofake.InboundInput{From: person, To: numFree, Body: "Synthetic reply"}); err != nil {
		t.Fatal(err)
	}
	if sent := target.deliveries(); len(sent) != 1 || sent[0].url != hookURL {
		t.Fatalf("the fake sent %d replies, want 1 to %s", len(sent), hookURL)
	}
	if _, err := p.Send(t.Context(), sms.Outbound{To: person, From: numFree, Body: testBody}); err != nil {
		t.Fatalf("a send from the number with a trunk: %v", err)
	}
	if got := f.Messages(); len(got) != 1 || got[0].From != numFree {
		t.Fatalf("Messages = %+v, want one text from the number", got)
	}
}
