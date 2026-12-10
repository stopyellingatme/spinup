package twilio_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio/twiliofake"
)

// The paths of the number calls of the test account.
const (
	numbersPath = "/2010-04-01/Accounts/" + testSID + "/IncomingPhoneNumbers.json"
	searchPath  = "/2010-04-01/Accounts/" + testSID + "/AvailablePhoneNumbers/US/Local.json"
	claimTag    = "order-0123456789abcdef0123456789abcdef"
)

// numbersPair returns a fake and an adapter that talks to it with no socket and no wait between tries.
func numbersPair(t *testing.T) (*twiliofake.Fake, *twilio.Provider) {
	t.Helper()
	f := twiliofake.New(twiliofake.Options{AccountSID: testSID, AuthToken: testToken})
	return f, scripted(t, f.Transport())
}

// scripted returns an adapter in production over rt with no wait between tries.
func scripted(t *testing.T, rt http.RoundTripper) *twilio.Provider {
	t.Helper()
	p, err := twilio.New(config.Base{Env: "production"}, twilio.Env{AccountSID: testSID, AuthToken: testToken}, twilio.WithTransport(rt), twilio.NoWait())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// step is one answer of a script: a status and a body, or a function.
type step struct {
	status int
	body   string
	fn     func(*http.Request) (*http.Response, error)
}

// reply answers with status and body.
func reply(status int, body string) step { return step{status: status, body: body} }

// act answers with fn.
func act(fn func(*http.Request) (*http.Response, error)) step { return step{fn: fn} }

// script is a transport of a test. It records each request and answers with the
// next step of its list. The last step repeats.
type script struct {
	mu     sync.Mutex
	steps  []step
	got    []*http.Request
	bodies []string
}

func newScript(steps ...step) *script { return &script{steps: steps} }

func (s *script) RoundTrip(r *http.Request) (*http.Response, error) {
	body := ""
	if r.Body != nil {
		data, _ := io.ReadAll(r.Body)
		body = string(data)
	}
	s.mu.Lock()
	next := s.steps[min(len(s.got), len(s.steps)-1)]
	s.got = append(s.got, r)
	s.bodies = append(s.bodies, body)
	s.mu.Unlock()
	if next.fn != nil {
		return next.fn(r)
	}
	return &http.Response{StatusCode: next.status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(next.body)), Request: r}, nil
}

func (s *script) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.got)
}

func boughtBody() string {
	return `{"sid":"PN00000000000000000000000000000007","phone_number":"` + numFree + `","friendly_name":"` + claimTag + `","sms_url":"` + hookURL + `"}`
}

// TestBuyResults checks each row of the table of ADR 0054 section 7.4 with the count of requests.
func TestBuyResults(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		answer  step
		ok      bool
		refused bool
		code    string
	}{
		{"a 2xx with sid and phone_number", reply(201, boughtBody()), true, false, ""},
		{"a 200 with sid and phone_number", reply(200, boughtBody()), true, false, ""},
		{"a 400 with the code 21422", reply(400, `{"code":21422,"message":"PhoneNumber is not available.","status":400}`), false, true, "21422"},
		{"a 401", reply(401, `{"code":20003,"message":"Authenticate","status":401}`), false, true, "20003"},
		{"a 403", reply(403, ``), false, true, "http_403"},
		{"a 429", reply(429, `{"message":"Too Many Requests","status":429}`), false, true, "http_429"},
		{"a 4xx with no readable code", reply(422, `not json`), false, true, "http_422"},
		{"a 2xx with no sid", reply(201, `{"phone_number":"`+numFree+`"}`), false, false, "http_201"},
		{"a 2xx with no phone_number", reply(201, `{"sid":"PN1"}`), false, false, "http_201"},
		{"a 3xx", reply(302, ``), false, false, "http_302"},
		{"a 500", reply(500, `{"message":"error","status":500}`), false, false, "http_500"},
		{"a 503", reply(503, ``), false, false, "http_503"},
		{"a time limit", act(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}), false, false, "timeout"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rt := newScript(c.answer)
			p := scripted(t, rt)
			ctx := t.Context()
			if c.code == "timeout" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 20*time.Millisecond)
				defer cancel()
			}
			got, err := p.BuyNumber(ctx, numFree, hookURL, claimTag)
			if n := rt.count(); n != 1 {
				t.Fatalf("the transport got %d requests, want 1", n)
			}
			if c.ok {
				want := sms.OwnedNumber{ProviderID: "PN00000000000000000000000000000007", Number: numFree, Tag: claimTag, InboundURL: hookURL}
				if err != nil || got != want {
					t.Fatalf("BuyNumber = %+v, %v, want %+v", got, err, want)
				}
				return
			}
			var be *sms.BuyError
			if !errors.As(err, &be) {
				t.Fatalf("BuyNumber error = %v, want a *sms.BuyError", err)
			}
			if be.Refused != c.refused || be.Code != c.code || !codePattern.MatchString(be.Code) {
				t.Fatalf("BuyError = %+v, want Refused %v and the code %s", be, c.refused, c.code)
			}
		})
	}
}

// TestBuyTransportFails checks the last paragraph of ADR 0054 section 7.4: a
// transport that fails before the send and one that fails after it give one
// request each and a BuyError with no Refused.
func TestBuyTransportFails(t *testing.T) {
	t.Parallel()
	before := newScript(act(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	}))
	after := newScript(act(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "read", Net: "tcp", Err: io.ErrUnexpectedEOF}
	}))
	for name, rt := range map[string]*script{"before": before, "after": after} {
		_, err := scripted(t, rt).BuyNumber(t.Context(), numFree, hookURL, claimTag)
		var be *sms.BuyError
		if !errors.As(err, &be) || be.Refused || be.Code != "network" {
			t.Fatalf("%s the send: BuyNumber = %v, want a BuyError with no Refused and the code network", name, err)
		}
		if n := rt.count(); n != 1 {
			t.Fatalf("%s the send: the transport got %d requests, want 1", name, n)
		}
	}
	if after.bodies[0] == "" {
		t.Fatal("the transport that fails after the send did not read the body")
	}
}

// TestBuyRequest checks the body of ADR 0054 sections 7.2 and 7.3, and the read of the tag.
func TestBuyRequest(t *testing.T) {
	t.Parallel()
	f, p := numbersPair(t)
	f.Offer(numFree)
	got, err := p.BuyNumber(t.Context(), numFree, hookURL, claimTag)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got.ProviderID, "PN") || got.Number != numFree || got.Tag != claimTag || got.InboundURL != hookURL {
		t.Fatalf("BuyNumber = %+v", got)
	}
	reqs := f.Requests()
	if len(reqs) != 1 || reqs[0].Method != http.MethodPost || reqs[0].Path != numbersPath {
		t.Fatalf("requests = %+v, want one POST %s", reqs, numbersPath)
	}
	form, err := url.ParseQuery(string(reqs[0].Body))
	if err != nil {
		t.Fatal(err)
	}
	want := url.Values{"PhoneNumber": {numFree}, "SmsUrl": {hookURL}, "SmsMethod": {"POST"}, "FriendlyName": {claimTag}}
	if form.Encode() != want.Encode() {
		t.Fatalf("form = %v, want only %v", form, want)
	}
	for name := range reqs[0].Header {
		if strings.Contains(strings.ToLower(name), "idempotency") {
			t.Fatalf("the purchase has the header %s, and the transport could send it again", name)
		}
	}
	if owned := f.Owned(); len(owned) != 1 || owned[0].Tag != claimTag || owned[0].InboundURL != hookURL || owned[0].SID != got.ProviderID {
		t.Fatalf("Owned = %+v", owned)
	}
	// FindNumber returns the tag and the address (ADR 0054 section 7.5).
	found, err := p.FindNumber(t.Context(), numFree)
	if err != nil || found != got {
		t.Fatalf("FindNumber = %+v, %v, want %+v", found, err, got)
	}

	// A tag of 65 characters, and the other arguments that the adapter cannot send, give no request.
	for _, c := range []struct{ number, inbound, tag string }{
		{numFree, hookURL, strings.Repeat("a", 65)},
		{numFree, hookURL, ""},
		{numFree, "", claimTag},
		{"5555550131", hookURL, claimTag},
	} {
		_, err := p.BuyNumber(t.Context(), c.number, c.inbound, c.tag)
		var be *sms.BuyError
		if !errors.As(err, &be) || !be.Refused || be.Code != "bad_argument" {
			t.Fatalf("BuyNumber(%q, %q, %d characters) = %v, want a BuyError with the code bad_argument", c.number, c.inbound, len(c.tag), err)
		}
	}
	if _, err := p.BuyNumber(t.Context(), numA2, hookURL, strings.Repeat("a", 64)); err == nil || !strings.Contains(err.Error(), "21422") {
		t.Fatalf("a tag of 64 characters for a number that is not offered = %v, want the code 21422 of the fake", err)
	}
	if n := len(f.Requests()); n != 3 {
		t.Fatalf("the fake got %d requests, want 3", n)
	}
}

// TestBuyDeadline checks the time limit of 30 seconds of a purchase (ADR 0054 section 7.3).
// The caller context has no deadline, so the deadline of the request is the limit of the adapter.
func TestBuyDeadline(t *testing.T) {
	t.Parallel()
	var (
		left time.Duration
		has  bool
	)
	rt := newScript(act(func(r *http.Request) (*http.Response, error) {
		var d time.Time
		d, has = r.Context().Deadline()
		left = time.Until(d)
		return newScript(reply(201, boughtBody())).RoundTrip(r)
	}))
	if _, err := scripted(t, rt).BuyNumber(context.Background(), numFree, hookURL, claimTag); err != nil {
		t.Fatal(err)
	}
	if !has || left < 25*time.Second || left > 30*time.Second {
		t.Fatalf("the purchase had the deadline %v with %s left, want about 30s", has, left)
	}
}

// lostAnswer is a transport over the fake. The fake does each purchase, and then
// the transport loses the answer: it waits for the end of the request context and
// returns its error, or it returns a 500 in place of the answer of the fake. Each
// other request gets the answer of the fake.
type lostAnswer struct {
	next http.RoundTripper
	// status is the status in place of the answer. Zero means the time limit.
	status int
}

func (l lostAnswer) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := l.next.RoundTrip(r)
	if err != nil || r.Method != http.MethodPost || r.URL.Path != numbersPath {
		return res, err
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("the fake did not buy: HTTP status %d", res.StatusCode)
	}
	if l.status == 0 {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	return &http.Response{StatusCode: l.status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"message":"error","status":500}`)), Request: r}, nil
}

// TestBuyAnswerLost checks a purchase that the vendor did, with an answer that got
// lost: one request, the number in the account with the tag and the address of the
// purchase, and a BuyError with no Refused. A read then finds the number, so the
// settle of ADR 0054 section 4.2 can make the order bought.
func TestBuyAnswerLost(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		status int
		code   string
	}{
		{"a time limit", 0, "timeout"},
		{"a 500", http.StatusInternalServerError, "http_500"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := twiliofake.New(twiliofake.Options{AccountSID: testSID, AuthToken: testToken})
			f.Offer(numFree)
			p := scripted(t, lostAnswer{next: f.Transport(), status: c.status})
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			_, err := p.BuyNumber(ctx, numFree, hookURL, claimTag)
			var be *sms.BuyError
			if !errors.As(err, &be) || be.Refused || be.Code != c.code {
				t.Fatalf("BuyNumber = %v, want a BuyError with no Refused and the code %s", err, c.code)
			}
			if reqs := f.Requests(); len(reqs) != 1 || reqs[0].Method != http.MethodPost || reqs[0].Path != numbersPath {
				t.Fatalf("requests = %+v, want one POST %s", reqs, numbersPath)
			}
			owned := f.Owned()
			if len(owned) != 1 || owned[0].Number != numFree || owned[0].Tag != claimTag || owned[0].InboundURL != hookURL {
				t.Fatalf("Owned = %+v, want the number with the tag and the address of the purchase", owned)
			}
			found, err := p.FindNumber(t.Context(), numFree)
			if err != nil || found.ProviderID != owned[0].SID || found.Tag != claimTag || found.InboundURL != hookURL {
				t.Fatalf("FindNumber = %+v, %v, want the number of the purchase", found, err)
			}
		})
	}
}

// availableBody returns an answer of a search with n good entries, one entry that
// needs an address, and one entry with no sms capability. The keys of capabilities
// are in upper case in a part of the entries.
func availableBody(n int) string {
	var entries []string
	entries = append(entries,
		`{"phone_number":"+15555550160","locality":"Fiction","region":"ZZ","iso_country":"US","address_requirements":"any","capabilities":{"voice":true,"sms":true,"mms":true}}`,
		`{"phone_number":"+15555550161","locality":"Fiction","region":"ZZ","iso_country":"US","address_requirements":"none","capabilities":{"voice":true,"sms":false,"mms":false}}`,
		`{"phone_number":"+15555550162","locality":"Fiction","region":"ZZ","iso_country":"US","capabilities":{"voice":true,"sms":true,"mms":true}}`,
	)
	for i := range n {
		caps := `{"voice":true,"sms":true,"mms":false}`
		if i%2 == 1 {
			caps = `{"voice":false,"SMS":true,"MMS":true}`
		}
		entries = append(entries, fmt.Sprintf(`{"phone_number":"+1555555%04d","locality":"Fiction","region":"ZZ","iso_country":"US","address_requirements":"none","capabilities":%s}`, 100+i, caps))
	}
	return `{"available_phone_numbers":[` + strings.Join(entries, ",") + `]}`
}

// TestSearchNumbers checks ADR 0054 sections 7.1 and 7.7.
func TestSearchNumbers(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		limit, page, results int
	}{
		{0, 30, 10},
		{3, 9, 3},
		{50, 150, 50},
		{5, 15, 2},
	} {
		good := 60
		if c.limit == 5 {
			good = 2
		}
		rt := newScript(reply(200, availableBody(good)))
		list, err := scripted(t, rt).SearchNumbers(t.Context(), sms.NumberSearch{Country: "US", AreaCode: "555", Contains: "01", Limit: c.limit})
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != c.results {
			t.Fatalf("limit %d: %d results, want %d", c.limit, len(list), c.results)
		}
		for _, n := range list {
			if !n.SMS || n.Number == "+15555550160" || n.Number == "+15555550161" || n.Number == "+15555550162" || n.Country != "US" || n.Locality != "Fiction" {
				t.Fatalf("limit %d: result %+v is a number that the filter drops", c.limit, n)
			}
		}
		if !list[0].Voice || list[0].MMS || (len(list) > 1 && (!list[1].MMS || list[1].Voice)) {
			t.Fatalf("the capabilities do not match: %+v", list[:2])
		}
		r := rt.got[0]
		q := r.URL.Query()
		if rt.count() != 1 || r.Method != http.MethodGet || r.URL.Path != searchPath || q.Get("SmsEnabled") != "true" || q.Get("PageSize") != strconv.Itoa(c.page) ||
			q.Get("AreaCode") != "555" || q.Get("Contains") != "01" || len(q) != 4 {
			t.Fatalf("limit %d: request %s %s, want GET %s with SmsEnabled=true, PageSize=%d, AreaCode, and Contains", c.limit, r.Method, r.URL, searchPath, c.page)
		}
	}
	// A limit of 51, and other arguments that the adapter cannot send: an error and no request.
	rt := newScript(reply(200, availableBody(1)))
	p := scripted(t, rt)
	for _, q := range []sms.NumberSearch{{Country: "US", Limit: 51}, {Country: "US", Limit: -1}, {Country: "us"}, {Country: "US", AreaCode: "5a5"}} {
		_, err := p.SearchNumbers(t.Context(), q)
		wantTry(t, err)
	}
	if rt.count() != 0 {
		t.Fatalf("the transport got %d requests, want none", rt.count())
	}
	// A 404 is an error that says that the vendor has no numbers of that kind for the country.
	rt = newScript(reply(404, `{"code":20404,"message":"The requested resource was not found","status":404}`))
	_, err := scripted(t, rt).SearchNumbers(t.Context(), sms.NumberSearch{Country: "US"})
	wantTry(t, err)
	if !strings.Contains(err.Error(), "no local numbers") || !strings.Contains(err.Error(), "US") || rt.count() != 1 {
		t.Fatalf("a 404 = %v after %d requests, want one error that names the country", err, rt.count())
	}
	// A read with the retry of ADR 0054 section 7.7.
	rt = newScript(reply(429, ``), reply(503, ``), reply(200, availableBody(1)))
	if list, err := scripted(t, rt).SearchNumbers(t.Context(), sms.NumberSearch{Country: "US"}); err != nil || len(list) != 1 || rt.count() != 3 {
		t.Fatalf("a 429, a 503, and a 200 = %v, %v after %d requests, want one result after 3", list, err, rt.count())
	}
	// The fake with no Offer call (ADR 0054 section 8.2).
	_, fp := numbersPair(t)
	list, err := fp.SearchNumbers(t.Context(), sms.NumberSearch{Country: "US", AreaCode: "212"})
	if err != nil || len(list) != 5 || list[0].Number != "+12125550100" {
		t.Fatalf("a search of the fake = %+v, %v", list, err)
	}
}

// TestFindNumber checks ADR 0054 section 7.5.
func TestFindNumber(t *testing.T) {
	t.Parallel()
	f, p := numbersPair(t)
	_, err := p.FindNumber(t.Context(), numFree)
	if !errors.Is(err, sms.ErrNumberNotOwned) {
		t.Fatalf("FindNumber of a number that the account does not have = %v, want sms.ErrNumberNotOwned", err)
	}
	wantTry(t, err)
	f.AddNumber(numFree, hookURL)
	got, err := p.FindNumber(t.Context(), numFree)
	if err != nil || got.Number != numFree || got.Tag != "" || got.InboundURL != hookURL || !strings.HasPrefix(got.ProviderID, "PN") {
		t.Fatalf("FindNumber of a number of AddNumber = %+v, %v", got, err)
	}
	if r := f.Requests()[0]; r.Method != http.MethodGet || r.Path != numbersPath {
		t.Fatalf("request = %s %s, want GET %s", r.Method, r.Path, numbersPath)
	}
	// A 500 and then a 200: two requests and a success.
	before := len(f.Requests())
	f.FailNext(numbersPath, 500, 0)
	if _, err := p.FindNumber(t.Context(), numFree); err != nil {
		t.Fatal(err)
	}
	if n := len(f.Requests()) - before; n != 2 {
		t.Fatalf("a 500 and a 200: %d requests, want 2", n)
	}
	// Three 500 answers: three requests and an error.
	before = len(f.Requests())
	for range 3 {
		f.FailNext(numbersPath, 500, 0)
	}
	_, err = p.FindNumber(t.Context(), numFree)
	wantTry(t, err)
	if errors.Is(err, sms.ErrNumberNotOwned) || !strings.Contains(err.Error(), "500") {
		t.Fatalf("three 500 answers = %v, want an error with the status", err)
	}
	if n := len(f.Requests()) - before; n != 3 {
		t.Fatalf("three 500 answers: %d requests, want 3", n)
	}
	// A list with a part match and the exact number: the exact entry is the result.
	rt := newScript(reply(200, `{"incoming_phone_numbers":[{"sid":"PN1","phone_number":"+15555550139","friendly_name":"x","sms_url":"https://a.example.test"},`+
		`{"sid":"PN2","phone_number":"`+numFree+`","friendly_name":"`+claimTag+`","sms_url":"`+hookURL+`"}]}`))
	got, err = scripted(t, rt).FindNumber(t.Context(), numFree)
	if err != nil || got != (sms.OwnedNumber{ProviderID: "PN2", Number: numFree, Tag: claimTag, InboundURL: hookURL}) {
		t.Fatalf("FindNumber in a list with a part match = %+v, %v", got, err)
	}
	if q := rt.got[0].URL.Query(); q.Get("PhoneNumber") != numFree || len(q) != 1 {
		t.Fatalf("the query is %v, want only PhoneNumber", q)
	}
	rt = newScript(reply(200, `{"incoming_phone_numbers":[{"sid":"PN1","phone_number":"+15555550139"}]}`))
	if _, err := scripted(t, rt).FindNumber(t.Context(), numFree); !errors.Is(err, sms.ErrNumberNotOwned) {
		t.Fatalf("a list with only a part match = %v, want sms.ErrNumberNotOwned", err)
	}
	// A network error, and then an answer: two requests.
	rt = newScript(act(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "read", Net: "tcp", Err: io.ErrUnexpectedEOF}
	}), reply(200, `{"incoming_phone_numbers":[]}`))
	if _, err := scripted(t, rt).FindNumber(t.Context(), numFree); !errors.Is(err, sms.ErrNumberNotOwned) || rt.count() != 2 {
		t.Fatalf("a network error and an empty list = %v after %d requests", err, rt.count())
	}
	// A 4xx other than 429 is not tried again.
	rt = newScript(reply(401, ``))
	if _, err := scripted(t, rt).FindNumber(t.Context(), numFree); err == nil || rt.count() != 1 {
		t.Fatalf("a 401 = %v after %d requests, want an error after 1", err, rt.count())
	}
}

// TestReleaseNumber checks ADR 0054 section 7.6.
func TestReleaseNumber(t *testing.T) {
	t.Parallel()
	f, p := numbersPair(t)
	f.Offer(numFree)
	got, err := p.BuyNumber(t.Context(), numFree, hookURL, claimTag)
	if err != nil {
		t.Fatal(err)
	}
	path := "/2010-04-01/Accounts/" + testSID + "/IncomingPhoneNumbers/" + got.ProviderID + ".json"
	// A 204.
	if err := p.ReleaseNumber(t.Context(), got.ProviderID); err != nil {
		t.Fatal(err)
	}
	if r := f.Requests()[1]; r.Method != http.MethodDelete || r.Path != path {
		t.Fatalf("request = %s %s, want DELETE %s", r.Method, r.Path, path)
	}
	if len(f.Owned()) != 0 {
		t.Fatalf("Owned after the release = %+v", f.Owned())
	}
	// A 404: the account does not have the number.
	if err := p.ReleaseNumber(t.Context(), got.ProviderID); err != nil {
		t.Fatalf("a release of an unknown SID = %v, want a success", err)
	}
	// A 500 three times: an error with the status and no body text.
	rt := newScript(reply(500, `{"message":"BODY-MARKER-QX7","status":500}`))
	err = scripted(t, rt).ReleaseNumber(t.Context(), got.ProviderID)
	wantTry(t, err)
	if !strings.Contains(err.Error(), "500") || strings.Contains(err.Error(), "BODY-MARKER") || rt.count() != 3 {
		t.Fatalf("three 500 answers = %v after %d requests, want an error with the status and no body after 3", err, rt.count())
	}
	// A 500 and then a 204: a success after two requests.
	rt = newScript(reply(500, ``), reply(204, ``))
	if err := scripted(t, rt).ReleaseNumber(t.Context(), got.ProviderID); err != nil || rt.count() != 2 {
		t.Fatalf("a 500 and a 204 = %v after %d requests", err, rt.count())
	}
	// A 400 is not tried again.
	rt = newScript(reply(400, ``))
	if err := scripted(t, rt).ReleaseNumber(t.Context(), got.ProviderID); err == nil || rt.count() != 1 {
		t.Fatalf("a 400 = %v after %d requests, want an error after 1", err, rt.count())
	}
	// An ID that is not an ID: an error and no request.
	rt = newScript(reply(204, ``))
	wantTry(t, scripted(t, rt).ReleaseNumber(t.Context(), "PN1/../x"))
	if rt.count() != 0 {
		t.Fatalf("the transport got %d requests, want none", rt.count())
	}
}

// TestNumberMarkers checks ADR 0054 section 7.8: no error text holds a body of the vendor.
// The fake answers a purchase with its own error text, and the transports of the
// test answer with a marker in the body.
func TestNumberMarkers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var errs []error
	keep := func(err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("got no error, want an error for the marker test (error %d)", len(errs)+1)
		}
		errs = append(errs, err)
	}
	marked := `{"code":21422,"message":"The number ` + markerNumber + ` BODY-MARKER-QX7","more_info":"BODY-MARKER-QX7","status":%d}`
	for _, status := range []int{400, 401, 404, 409, 429, 500, 503, 302} {
		answer := reply(status, fmt.Sprintf(marked, status))
		p := scripted(t, newScript(answer))
		_, err := p.BuyNumber(ctx, markerNumber, hookURL, claimTag)
		keep(err)
		_, err = p.SearchNumbers(ctx, sms.NumberSearch{Country: "US"})
		keep(err)
		_, err = p.FindNumber(ctx, markerNumber)
		keep(err)
		if status != 404 {
			keep(p.ReleaseNumber(ctx, "PN1"))
		}
	}
	// A 2xx answer that does not parse.
	p := scripted(t, newScript(reply(200, `BODY-MARKER-QX7 `+markerNumber)))
	_, err := p.SearchNumbers(ctx, sms.NumberSearch{Country: "US"})
	keep(err)
	_, err = p.FindNumber(ctx, markerNumber)
	keep(err)
	_, err = p.BuyNumber(ctx, markerNumber, hookURL, claimTag)
	keep(err)
	// A transport error with the markers in its text.
	p = scripted(t, newScript(act(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "read", Net: "tcp", Err: errors.New("BODY-MARKER-QX7 " + markerNumber)}
	})))
	_, err = p.FindNumber(ctx, markerNumber)
	keep(err)
	keep(p.ReleaseNumber(ctx, "PN1"))
	_, err = p.SearchNumbers(ctx, sms.NumberSearch{Country: "US"})
	keep(err)
	// The fake refuses a purchase of a number that it does not offer.
	f, fp := numbersPair(t)
	f.Offer()
	_, err = fp.BuyNumber(ctx, markerNumber, hookURL, claimTag)
	keep(err)
	// The guard.
	q, err := twilio.New(configDev(), twilio.Env{AccountSID: testSID, AuthToken: testToken}, twilio.WithNetwork(newScript(reply(201, boughtBody()))))
	if err != nil {
		t.Fatal(err)
	}
	keep(q.CanBuy())
	_, err = q.BuyNumber(ctx, markerNumber, hookURL, claimTag)
	keep(err)

	for _, err := range errs {
		for _, text := range errorTexts(err) {
			for _, marker := range []string{markerDigits, "BODY-MARKER", "PhoneNumber is not available"} {
				if strings.Contains(text, marker) {
					t.Errorf("the error text %q holds the marker %q", text, marker)
				}
			}
		}
	}
}
