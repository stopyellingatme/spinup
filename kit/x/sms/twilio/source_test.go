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

// TestRepeatedName checks a name that is present two times in the form. The rule
// is assumed (ADR 0050 section 10.6): no page of the vendor states it. Both sides
// add the name and a value for each different value, in byte order.
func TestRepeatedName(t *testing.T) {
	t.Parallel()
	form := url.Values{"Body": {"x"}, "Tag": {"b", "a", "b"}}
	adapter, fake := twilio.Signature(testToken, hookURL, form), twiliofake.Sign(testToken, hookURL, form)
	if adapter != fake {
		t.Fatalf("the adapter gives %s and the fake gives %s for a repeated name", adapter, fake)
	}
	// The order of the values in the body does not change the value.
	if other := twilio.Signature(testToken, hookURL, url.Values{"Body": {"x"}, "Tag": {"a", "b"}}); other != adapter {
		t.Fatalf("the order of the values changed the signature: %s and %s", adapter, other)
	}
	// The check of the adapter takes the body with the repeated name.
	_, p := newPair(t)
	h := http.Header{}
	h.Set(twilio.SignatureHeader, fake)
	if err := p.Source().Verify(webhooks.Request{Header: h, Body: []byte("Tag=b&Body=x&Tag=a&Tag=b"), URL: hookURL}); err != nil {
		t.Fatalf("Verify of a repeated name: %v", err)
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
