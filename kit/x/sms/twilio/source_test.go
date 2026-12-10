package twilio_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio/twiliofake"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

const replySID = "SM00000000000000000000000000000001"

// signed returns the body and the header of a reply that the fake signed for address.
func signed(address string, in twiliofake.InboundInput) ([]byte, http.Header) {
	form := twiliofake.Form(testSID, replySID, in)
	h := http.Header{}
	h.Set("Content-Type", "application/x-www-form-urlencoded")
	h.Set(twilio.SignatureHeader, twiliofake.Sign(testToken, address, form))
	return []byte(form.Encode()), h
}

func stopInput() twiliofake.InboundInput {
	return twiliofake.InboundInput{From: person, To: numA, Body: "STOP"}
}

// TestVerify checks the signature of ADR 0050 section 9.6.
func TestVerify(t *testing.T) {
	t.Parallel()
	_, p := newPair(t)
	src := p.Source()
	body, header := signed(hookURL, stopInput())
	if err := src.Verify(webhooks.Request{Header: header, Body: body, URL: hookURL}); err != nil {
		t.Fatalf("a signed reply: %v", err)
	}
	changed := strings.Replace(string(body), "STOP", "START", 1)
	noHeader := header.Clone()
	noHeader.Del(twilio.SignatureHeader)
	notBase64 := header.Clone()
	notBase64.Set(twilio.SignatureHeader, "not base64 !")
	otherToken := header.Clone()
	otherToken.Set(twilio.SignatureHeader, twiliofake.Sign("another-token", hookURL, twiliofake.Form(testSID, replySID, stopInput())))
	for _, c := range []struct {
		name   string
		header http.Header
		body   string
		url    string
	}{
		{"a changed value", header, changed, hookURL},
		{"a changed URL", header, string(body), hookOrigin + "/api/webhooks/other"},
		{"another origin", header, string(body), "https://other.example.test/api/webhooks/twilio_sms"},
		{"a URL with a slash added", header, string(body), hookURL + "/"},
		{"a URL with a query added", header, string(body), hookURL + "?a=1"},
		{"a missing header", noHeader, string(body), hookURL},
		{"a header that is not base64", notBase64, string(body), hookURL},
		{"another token", otherToken, string(body), hookURL},
		{"an empty URL", header, string(body), ""},
		{"a body that does not decode", header, "%zz", hookURL},
		{"an added field", header, string(body) + "&Extra=1", hookURL},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := src.Verify(webhooks.Request{Header: c.header, Body: []byte(c.body), URL: c.url})
			if !errors.Is(err, webhooks.ErrSignature) {
				t.Fatalf("Verify = %v, want webhooks.ErrSignature", err)
			}
		})
	}
}

// TestFixedVector guards the check against a change of both sides at once. The
// value comes from a separate HMAC-SHA1 tool over the URL and the sorted names and values.
func TestFixedVector(t *testing.T) {
	t.Parallel()
	const (
		token   = "test-auth-token-fixed"
		address = "https://hooks.example.test/api/webhooks/twilio_sms"
		want    = "LW4N1KB2dLfQJJMY9AZ+ymdV1Dg="
	)
	form := url.Values{
		"MessageSid": {"SM00000000000000000000000000000001"}, "AccountSid": {"ACtest0000000000000000000000000001"},
		"From": {"+15555550100"}, "To": {"+15555550111"}, "Body": {"Synthetic reply"}, "NumMedia": {"0"}, "NumSegments": {"1"},
	}
	if got := twilio.Signature(token, address, form); got != want {
		t.Fatalf("the adapter gives %s, want %s", got, want)
	}
	if got := twiliofake.Sign(token, address, form); got != want {
		t.Fatalf("the fake gives %s, want %s", got, want)
	}
	p, err := twilio.New(configDev(), twilio.Env{AccountSID: testSID, AuthToken: token})
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	h.Set(twilio.SignatureHeader, want)
	if err := p.Source().Verify(webhooks.Request{Header: h, Body: []byte(form.Encode()), URL: address}); err != nil {
		t.Fatalf("Verify of the fixed vector: %v", err)
	}
}

// TestRepeatedName checks a name that is present two times in the form. Both
// sides sign it the same way (ADR 0050 section 10.6), but the source refuses
// the reply: the vendor sends one value for each name of a reply, and the
// signature text of a repeated name is the same as the text of one value.
func TestRepeatedName(t *testing.T) {
	t.Parallel()
	form := url.Values{"Body": {"x"}, "Tag": {"b", "a", "b"}}
	adapter, fake := twilio.Signature(testToken, hookURL, form), twiliofake.Sign(testToken, hookURL, form)
	if adapter != fake {
		t.Fatalf("the adapter gives %s and the fake gives %s for a repeated name", adapter, fake)
	}
	_, p := newPair(t)
	h := http.Header{}
	h.Set(twilio.SignatureHeader, fake)
	if err := p.Source().Verify(webhooks.Request{Header: h, Body: []byte("Tag=b&Body=x&Tag=a&Tag=b"), URL: hookURL}); !errors.Is(err, webhooks.ErrSignature) {
		t.Fatalf("Verify of a repeated name = %v, want webhooks.ErrSignature", err)
	}
}

// TestForgedKeyword checks REV-M4c3 finding 1: a reply with the body
// "STARTBodySTOP" has the same signature text as a reply with the two values
// START and STOP of Body. The source refuses both changed forms before any
// database call, so the parse never reads a forged keyword.
func TestForgedKeyword(t *testing.T) {
	t.Parallel()
	_, p := newPair(t)
	body, header := signed(hookURL, twiliofake.InboundInput{From: person, To: numA, Body: "STARTBodySTOP"})
	if err := p.Source().Verify(webhooks.Request{Header: header, Body: body, URL: hookURL}); err != nil {
		t.Fatalf("the signed reply: %v", err)
	}
	original, err := url.ParseQuery(string(body))
	if err != nil {
		t.Fatal(err)
	}
	none := func(context.Context, pgx.Tx, webhooks.Event) (int64, error) { return 0, nil }
	m, err := webhooks.New(lazyPool(t), []webhooks.Binding{{Source: p.Source(), Resolver: none}}, webhooks.WithOrigin(hookOrigin))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(webhooks.Pattern, m)
	for _, values := range [][]string{{"START", "STOP"}, {"STOP", "START"}} {
		forged := url.Values{}
		for k, v := range original {
			forged[k] = v
		}
		forged["Body"] = values
		// The attack is real: the signature text does not change.
		if got := twilio.Signature(testToken, hookURL, forged); got != header.Get(twilio.SignatureHeader) {
			t.Fatalf("the form with Body=%v has another signature, so the test does not show the attack", values)
		}
		err := p.Source().Verify(webhooks.Request{Header: header, Body: []byte(forged.Encode()), URL: hookURL})
		if !errors.Is(err, webhooks.ErrSignature) {
			t.Fatalf("Verify of Body=%v with the original signature = %v, want webhooks.ErrSignature", values, err)
		}
		// The pool never connects, so a request that passes the check fails at the store with 500.
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, hookURL, strings.NewReader(forged.Encode()))
		r.Header = header.Clone()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("the handler gave %d for Body=%v, want 400 before any database call", w.Code, values)
		}
	}
}

// TestForgedName checks REV-M4c45 finding 1: a value of the reply can hold the
// text of a name. The body "Start Doing it" has the same signature text as the
// body "Start " with the name "Doing it" and an empty value, and the changed
// body is the keyword START. The source refuses a name outside the form of the
// names of the vendor, before any database call.
func TestForgedName(t *testing.T) {
	t.Parallel()
	_, p := newPair(t)
	body, header := signed(hookURL, twiliofake.InboundInput{From: person, To: numA, Body: "Start Doing it"})
	if err := p.Source().Verify(webhooks.Request{Header: header, Body: body, URL: hookURL}); err != nil {
		t.Fatalf("the signed reply: %v", err)
	}
	original, err := url.ParseQuery(string(body))
	if err != nil {
		t.Fatal(err)
	}
	none := func(context.Context, pgx.Tx, webhooks.Event) (int64, error) { return 0, nil }
	m, err := webhooks.New(lazyPool(t), []webhooks.Binding{{Source: p.Source(), Resolver: none}}, webhooks.WithOrigin(hookOrigin))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(webhooks.Pattern, m)
	for _, name := range []string{"Doing it", "Doing+it", "doing", "9Doing", "Doing_it", "Doing-it", "Doing.it", ""} {
		forged := url.Values{}
		for k, v := range original {
			forged[k] = v
		}
		forged.Set("Body", "Start ")
		forged.Set(name, "")
		// The attack is real for the first name: the signature text does not
		// change. Each other name checks only the form of the name.
		if got := twilio.Signature(testToken, hookURL, forged); name == "Doing it" && got != header.Get(twilio.SignatureHeader) {
			t.Fatal("the forged form has another signature, so the test does not show the attack")
		}
		in, err := p.ParseInbound([]byte(forged.Encode()))
		if err != nil || in.Body != "Start " {
			t.Fatalf("the forged form parses to %q, %v", in.Body, err)
		}
		err = p.Source().Verify(webhooks.Request{Header: header, Body: []byte(forged.Encode()), URL: hookURL})
		if !errors.Is(err, webhooks.ErrSignature) {
			t.Fatalf("Verify of the name %q = %v, want webhooks.ErrSignature", name, err)
		}
		// The pool never connects, so a request that passes the check fails at the store with 500.
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, hookURL, strings.NewReader(forged.Encode()))
		r.Header = header.Clone()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("the handler gave %d for the name %q, want 400 before any database call", w.Code, name)
		}
	}
}

// documentedNames are the names of a reply on the page messaging/guides/webhook-request
// of the vendor (read 2026-12-10), with OptOutType of the page messaging/tutorials/advanced-opt-out.
var documentedNames = []string{
	"MessageSid", "SmsSid", "SmsMessageSid", "AccountSid", "MessagingServiceSid", "From", "To", "Body",
	"NumMedia", "NumSegments", "MediaContentType0", "MediaUrl0", "MediaContentType9", "MediaUrl9",
	"ButtonPayload", "ButtonText", "ButtonType", "InteractiveData", "FlowData", "ChannelMetadata",
	"Latitude", "Longitude", "Address", "Label",
	"FromCity", "FromState", "FromZip", "FromCountry", "ToCity", "ToState", "ToZip", "ToCountry",
	"ProfileName", "WaId", "Forwarded", "FrequentlyForwarded",
	"ReferralBody", "ReferralHeadline", "ReferralSourceId", "ReferralSourceType", "ReferralSourceUrl",
	"ReferralMediaId", "ReferralMediaContentType", "ReferralMediaUrl", "ReferralNumMedia", "ReferralCtwaClid",
	"OriginalRepliedMessageSender", "OriginalRepliedMessageSid", "OptOutType",
}

// TestDocumentedNames checks that the name rule of Verify admits each documented
// name of a reply, also with an empty value. A lost STOP is worse than the risk
// of an unknown name, so the rule refuses only the form of a name.
func TestDocumentedNames(t *testing.T) {
	t.Parallel()
	_, p := newPair(t)
	form := twiliofake.Form(testSID, replySID, stopInput())
	for _, name := range documentedNames {
		if !form.Has(name) {
			form.Set(name, "")
		}
	}
	form.Set("UnknownLaterName", "x")
	h := http.Header{}
	h.Set(twilio.SignatureHeader, twiliofake.Sign(testToken, hookURL, form))
	if err := p.Source().Verify(webhooks.Request{Header: h, Body: []byte(form.Encode()), URL: hookURL}); err != nil {
		t.Fatalf("Verify of a reply with each documented name = %v", err)
	}
}

// TestVerifyPort checks REV-M4c3 finding 2: the vendor can sign the address
// with or without the default port of the scheme. The source checks both forms
// of the trusted URL, and no other port.
func TestVerifyPort(t *testing.T) {
	t.Parallel()
	_, p := newPair(t)
	src := p.Source()
	const path = "/api/webhooks/twilio_sms"
	for _, c := range []struct {
		name, trusted, signedFor string
		ok                       bool
	}{
		{"https with no port, signed with 443", "https://hooks.example.test" + path, "https://hooks.example.test:443" + path, true},
		{"https with 443, signed with no port", "https://hooks.example.test:443" + path, "https://hooks.example.test" + path, true},
		{"http with no port, signed with 80", "http://hooks.example.test" + path, "http://hooks.example.test:80" + path, true},
		{"http with 80, signed with no port", "http://hooks.example.test:80" + path, "http://hooks.example.test" + path, true},
		{"https with a query, signed with 443", "https://hooks.example.test" + path + "?a=1", "https://hooks.example.test:443" + path + "?a=1", true},
		{"https signed with 80", "https://hooks.example.test" + path, "https://hooks.example.test:80" + path, false},
		{"http signed with 443", "http://hooks.example.test" + path, "http://hooks.example.test:443" + path, false},
		{"https signed with another port", "https://hooks.example.test" + path, "https://hooks.example.test:8443" + path, false},
		{"another port, signed with no port", "https://hooks.example.test:8443" + path, "https://hooks.example.test" + path, false},
		{"another port, signed with 443", "https://hooks.example.test:8443" + path, "https://hooks.example.test:443" + path, false},
		{"another host, signed with 443", "https://hooks.example.test" + path, "https://other.example.test:443" + path, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			body, header := signed(c.signedFor, stopInput())
			err := src.Verify(webhooks.Request{Header: header, Body: body, URL: c.trusted})
			switch {
			case c.ok && err != nil:
				t.Fatalf("Verify = %v, want nil", err)
			case !c.ok && !errors.Is(err, webhooks.ErrSignature):
				t.Fatalf("Verify = %v, want webhooks.ErrSignature", err)
			}
		})
	}
}

// lazyPool returns a pool that never connects in the test. A query on it fails.
func lazyPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), "postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// TestHandlerLoopback checks that a reply that the fake signed for the external URL passes the
// handler of a module whose origin is the external origin, when the server sees a loopback address
// (ADR 0050 section 2.4). The pool never connects, so a request that passes the check fails at the
// store with 500, and a request that fails the check gets 400 before any database call.
func TestHandlerLoopback(t *testing.T) {
	t.Parallel()
	_, p := newPair(t)
	none := func(context.Context, pgx.Tx, webhooks.Event) (int64, error) { return 0, nil }
	module := func(opts ...webhooks.Option) http.Handler {
		m, err := webhooks.New(lazyPool(t), []webhooks.Binding{{Source: p.Source(), Resolver: none}}, opts...)
		if err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		mux.Handle(webhooks.Pattern, m)
		return mux
	}
	post := func(h http.Handler, body []byte, header http.Header) int {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1:8080/api/webhooks/twilio_sms", strings.NewReader(string(body)))
		r.Header = header.Clone()
		r.Host = "127.0.0.1:8080"
		r.Header.Set("X-Forwarded-Host", "attacker.example.test")
		r.Header.Set("X-Forwarded-Proto", "http")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	withOrigin := module(webhooks.WithOrigin(hookOrigin))
	body, header := signed(hookURL, stopInput())
	if code := post(withOrigin, body, header); code == http.StatusBadRequest {
		t.Fatal("a reply signed for the external URL failed the check behind a loopback address")
	}
	// A reply signed for the address that the server sees fails.
	local, localHeader := signed("http://127.0.0.1:8080/api/webhooks/twilio_sms", stopInput())
	if code := post(withOrigin, local, localHeader); code != http.StatusBadRequest {
		t.Fatalf("a reply signed for the local address got %d, want 400", code)
	}
	// A reply signed for the forwarded host fails: the module reads no header for the address.
	forwarded, forwardedHeader := signed("https://attacker.example.test/api/webhooks/twilio_sms", stopInput())
	if code := post(withOrigin, forwarded, forwardedHeader); code != http.StatusBadRequest {
		t.Fatalf("a reply signed for the forwarded host got %d, want 400", code)
	}
	// A module with no origin gives an empty Request.URL, and the source refuses each reply.
	if code := post(module(), body, header); code != http.StatusBadRequest {
		t.Fatalf("a module with no origin got %d, want 400", code)
	}
}

// TestMeta checks ADR 0050 section 9.6.
func TestMeta(t *testing.T) {
	t.Parallel()
	_, p := newPair(t)
	body, _ := signed(hookURL, stopInput())
	meta, err := p.Source().Meta(body)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Type != "message" || meta.Key != replySID {
		t.Fatalf("Meta = %+v, want the type message and the key %s", meta, replySID)
	}
	_, err = p.Source().Meta([]byte("From=%2B15555550100&Body=hi"))
	wantTry(t, err)
	_, err = p.Source().Meta([]byte("%zz"))
	wantTry(t, err)
}

// TestParseInbound checks ADR 0050 sections 9.7 and 9.8.
func TestParseInbound(t *testing.T) {
	t.Parallel()
	_, p := newPair(t)
	parse := func(form url.Values) sms.Inbound {
		t.Helper()
		in, err := p.ParseInbound([]byte(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	in := parse(twiliofake.Form(testSID, replySID, twiliofake.InboundInput{From: person, To: numA, Body: "Synthetic reply"}))
	want := sms.Inbound{ID: replySID, From: person, To: numA, Body: "Synthetic reply"}
	if in != want {
		t.Fatalf("ParseInbound = %+v, want %+v", in, want)
	}
	for _, c := range []struct {
		optOut string
		want   sms.Keyword
	}{
		{"STOP", sms.KeywordStop},
		{"START", sms.KeywordStart},
		{"HELP", sms.KeywordHelp},
		{"OTHER", sms.KeywordNone},
	} {
		got := parse(twiliofake.Form(testSID, replySID, twiliofake.InboundInput{From: person, To: numA, Body: "quit", OptOutType: c.optOut}))
		if got.Keyword != c.want {
			t.Errorf("OptOutType %s gives the keyword %q, want %q", c.optOut, got.Keyword, c.want)
		}
	}
	// With no OptOutType the adapter sets no keyword, also for a stop word: the service reads the body (6.3).
	if got := parse(twiliofake.Form(testSID, replySID, stopInput())); got.Keyword != sms.KeywordNone {
		t.Fatalf("a reply with no OptOutType has the keyword %q", got.Keyword)
	}
	// A reply with pictures parses as a text.
	media := twiliofake.Form(testSID, replySID, twiliofake.InboundInput{From: person, To: numA, Body: "See the picture"})
	media.Set("NumMedia", "1")
	media.Set("MediaUrl0", "https://media.example.test/m/1")
	media.Set("MediaContentType0", "image/jpeg")
	if got := parse(media); got.Body != "See the picture" || got.ID != replySID {
		t.Fatalf("a reply with media = %+v", got)
	}
	_, err := p.ParseInbound([]byte("From=%2B15555550100"))
	wantTry(t, err)
}
