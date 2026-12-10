package twiliofake_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/sms/twilio/twiliofake"
)

// The paths of the number routes of the test account.
const (
	numbersAPI = "/2010-04-01/Accounts/" + testSID + "/IncomingPhoneNumbers.json"
	searchUS   = "/2010-04-01/Accounts/" + testSID + "/AvailablePhoneNumbers/US/Local.json"
	hookOne    = "https://hooks.example.test/api/webhooks/twilio_sms"
	tagOne     = "order-0123456789abcdef0123456789abcdef"
)

// do sends one request with the test credentials to the handler and decodes a JSON answer.
func do(t *testing.T, h http.Handler, method, target, body string) answer {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	r.SetBasicAuth(testSID, testToken)
	if body != "" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	a := answer{status: w.Code}
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &a.body); err != nil {
			t.Fatalf("%s %s: the answer %q is not JSON: %v", method, target, w.Body, err)
		}
	}
	return a
}

// numbersOf returns the field phone_number of each entry of the list name.
func numbersOf(t *testing.T, a answer, name string) []string {
	t.Helper()
	if a.status != http.StatusOK {
		t.Fatalf("status = %d, want 200: %v", a.status, a.body)
	}
	raw, ok := a.body[name].([]any)
	if !ok {
		t.Fatalf("the answer has no list %s: %v", name, a.body)
	}
	out := make([]string, 0, len(raw))
	for _, e := range raw {
		out = append(out, e.(map[string]any)["phone_number"].(string))
	}
	return out
}

func buyForm(number string) string {
	return url.Values{"PhoneNumber": {number}, "SmsUrl": {hookOne}, "SmsMethod": {"POST"}, "FriendlyName": {tagOne}}.Encode()
}

// TestNumbersDefaultOffer checks ADR 0054 section 8.2 (T29).
func TestNumbersDefaultOffer(t *testing.T) {
	t.Parallel()
	_, h := newFake()
	got := numbersOf(t, do(t, h, http.MethodGet, searchUS+"?AreaCode=212&SmsEnabled=true&PageSize=30", ""), "available_phone_numbers")
	want := []string{"+12125550100", "+12125550101", "+12125550102", "+12125550103", "+12125550104"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("search with the area code 212 = %v, want %v", got, want)
	}
	got = numbersOf(t, do(t, h, http.MethodGet, searchUS+"?SmsEnabled=true", ""), "available_phone_numbers")
	if len(got) != 5 || got[0] != "+15555550100" || got[4] != "+15555550104" {
		t.Fatalf("search with no area code = %v, want +15555550100 to +15555550104", got)
	}
	a := do(t, h, http.MethodGet, searchUS+"?SmsEnabled=true", "")
	entry := a.body["available_phone_numbers"].([]any)[0].(map[string]any)
	caps := entry["capabilities"].(map[string]any)
	if entry["address_requirements"] != "none" || entry["iso_country"] != "US" || caps["sms"] != true {
		t.Fatalf("entry = %v, want no address requirement, the country US, and the capability sms", entry)
	}
	// A filter with no match is an empty list (T20).
	if got := numbersOf(t, do(t, h, http.MethodGet, searchUS+"?Contains=999999", ""), "available_phone_numbers"); len(got) != 0 {
		t.Fatalf("a search with no match = %v, want an empty list", got)
	}
	if got := numbersOf(t, do(t, h, http.MethodGet, searchUS+"?PageSize=2", ""), "available_phone_numbers"); len(got) != 2 {
		t.Fatalf("a search with PageSize=2 = %v, want 2 numbers", got)
	}
	// A purchase of a default number works.
	if a := do(t, h, http.MethodPost, numbersAPI, buyForm("+12125550103")); a.status != http.StatusCreated {
		t.Fatalf("a purchase of a default number = %d %v, want 201", a.status, a.body)
	}
	// The bought number is not offered again.
	got = numbersOf(t, do(t, h, http.MethodGet, searchUS+"?AreaCode=212", ""), "available_phone_numbers")
	if len(got) != 4 || strings.Contains(strings.Join(got, ","), "+12125550103") {
		t.Fatalf("search after the purchase = %v, want 4 numbers with no +12125550103", got)
	}
}

// TestNumbersOfferBuyAndList checks ADR 0054 sections 8.1 and 8.3 (T21, T22, T23).
func TestNumbersOfferBuyAndList(t *testing.T) {
	t.Parallel()
	f, h := newFake()
	const a1, a2, other = "+15555550121", "+15555550122", "+15555550123"
	f.Offer(a1, a2)
	if got := numbersOf(t, do(t, h, http.MethodGet, searchUS+"?AreaCode=555", ""), "available_phone_numbers"); strings.Join(got, ",") != a1+","+a2 {
		t.Fatalf("search after Offer = %v, want only %s and %s", got, a1, a2)
	}
	a := do(t, h, http.MethodPost, numbersAPI, buyForm(a1))
	sid, _ := a.body["sid"].(string)
	if a.status != http.StatusCreated || !strings.HasPrefix(sid, "PN") || a.body["phone_number"] != a1 || a.body["friendly_name"] != tagOne || a.body["sms_url"] != hookOne {
		t.Fatalf("purchase = %d %v, want 201 with a sid that starts with PN, the number, the tag, and the address", a.status, a.body)
	}
	owned := f.Owned()
	want := []twiliofake.OwnedNumber{{SID: sid, Number: a1, Tag: tagOne, InboundURL: hookOne}}
	// newFake adds the sender number with AddNumber: it is a number of the account with an empty tag.
	if len(owned) != 2 || owned[1] != want[0] || owned[0].Number != sender || owned[0].Tag != "" || !strings.HasPrefix(owned[0].SID, "PN") {
		t.Fatalf("Owned = %+v, want %+v and the sender number with an empty tag", owned, want)
	}
	// A second purchase of the same number, a number that is not offered, and a number of AddNumber: 400 with 21422.
	for _, n := range []string{a1, other, sender} {
		wantError(t, do(t, h, http.MethodPost, numbersAPI, buyForm(n)), http.StatusBadRequest, 21422)
	}
	// The list with the filter returns the exact number (T23).
	list := do(t, h, http.MethodGet, numbersAPI+"?PhoneNumber="+url.QueryEscape(a1), "")
	if got := numbersOf(t, list, "incoming_phone_numbers"); len(got) != 1 || got[0] != a1 {
		t.Fatalf("list of %s = %v", a1, got)
	}
	entry := list.body["incoming_phone_numbers"].([]any)[0].(map[string]any)
	if entry["sid"] != sid || entry["friendly_name"] != tagOne || entry["sms_url"] != hookOne {
		t.Fatalf("entry = %v, want the sid, the tag, and the address of the purchase", entry)
	}
	list = do(t, h, http.MethodGet, numbersAPI+"?PhoneNumber="+url.QueryEscape(sender), "")
	if got := numbersOf(t, list, "incoming_phone_numbers"); len(got) != 1 || list.body["incoming_phone_numbers"].([]any)[0].(map[string]any)["friendly_name"] != "" {
		t.Fatalf("list of the number of AddNumber = %v, want one entry with an empty tag", list.body)
	}
	if got := numbersOf(t, do(t, h, http.MethodGet, numbersAPI+"?PhoneNumber="+url.QueryEscape(other), ""), "incoming_phone_numbers"); len(got) != 0 {
		t.Fatalf("list of a number that the account does not have = %v, want an empty list", got)
	}
	// After Offer with no number, a search returns an empty list.
	f.Offer()
	if got := numbersOf(t, do(t, h, http.MethodGet, searchUS, ""), "available_phone_numbers"); len(got) != 0 {
		t.Fatalf("search after an empty Offer = %v", got)
	}
}

// TestNumbersRelease checks T24 and T27.
func TestNumbersRelease(t *testing.T) {
	t.Parallel()
	f, h := newFake()
	const n = "+15555550124"
	f.Offer(n)
	sid := do(t, h, http.MethodPost, numbersAPI, buyForm(n)).body["sid"].(string)
	path := "/2010-04-01/Accounts/" + testSID + "/IncomingPhoneNumbers/" + sid + ".json"
	if a := do(t, h, http.MethodDelete, path, ""); a.status != http.StatusNoContent {
		t.Fatalf("release = %d %v, want 204", a.status, a.body)
	}
	for _, o := range f.Owned() {
		if o.Number == n {
			t.Fatalf("Owned holds the released number: %+v", f.Owned())
		}
	}
	wantError(t, do(t, h, http.MethodDelete, path, ""), http.StatusNotFound, 20404)
	wantError(t, do(t, h, http.MethodDelete, "/2010-04-01/Accounts/"+testSID+"/IncomingPhoneNumbers/PNunknown.json", ""), http.StatusNotFound, 20404)
	// A released number sends no text (T27, T8).
	wantError(t, send(t, h, sendForm(person, n, "Synthetic text")), http.StatusBadRequest, 21606)
}

// TestNumbersFailNext checks that FailNext works for each new path.
func TestNumbersFailNext(t *testing.T) {
	t.Parallel()
	f, h := newFake()
	const n = "+15555550125"
	f.Offer(n)
	f.FailNext(numbersAPI, http.StatusInternalServerError, 0)
	wantError(t, do(t, h, http.MethodPost, numbersAPI, buyForm(n)), http.StatusInternalServerError, 0)
	if len(f.Owned()) != 1 {
		t.Fatalf("a failed purchase bought the number: %+v", f.Owned())
	}
	sid := do(t, h, http.MethodPost, numbersAPI, buyForm(n)).body["sid"].(string)
	f.FailNext(numbersAPI, http.StatusServiceUnavailable, 0)
	wantError(t, do(t, h, http.MethodGet, numbersAPI+"?PhoneNumber="+url.QueryEscape(n), ""), http.StatusServiceUnavailable, 0)
	f.FailNext(searchUS, http.StatusTooManyRequests, 20429)
	wantError(t, do(t, h, http.MethodGet, searchUS, ""), http.StatusTooManyRequests, 20429)
	path := "/2010-04-01/Accounts/" + testSID + "/IncomingPhoneNumbers/" + sid + ".json"
	f.FailNext(path, http.StatusInternalServerError, 0)
	wantError(t, do(t, h, http.MethodDelete, path, ""), http.StatusInternalServerError, 0)
	if a := do(t, h, http.MethodDelete, path, ""); a.status != http.StatusNoContent {
		t.Fatalf("release after the failure = %d, want 204", a.status)
	}
	if got := len(f.Requests()); got != 6 {
		t.Fatalf("the fake recorded %d requests, want 6", got)
	}
}

// TestNumbersInbound checks T25 and T27: a reply to a bought number goes to its
// SmsUrl, and a released number gets none.
func TestNumbersInbound(t *testing.T) {
	t.Parallel()
	var (
		mu  sync.Mutex
		got []string
	)
	target := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		got = append(got, r.URL.String())
		mu.Unlock()
		return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})
	f := twiliofake.New(twiliofake.Options{AccountSID: testSID, AuthToken: testToken, Client: &http.Client{Transport: target}})
	h := f.Handler()
	const n = "+15555550126"
	f.Offer(n)
	sid := do(t, h, http.MethodPost, numbersAPI, buyForm(n)).body["sid"].(string)
	if _, err := f.Inbound(t.Context(), twiliofake.InboundInput{From: person, To: n, Body: "STOP"}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != hookOne {
		t.Fatalf("the reply went to %v, want %s", got, hookOne)
	}
	if a := send(t, h, sendForm(person, n, "Synthetic text")); a.status != http.StatusBadRequest {
		t.Fatalf("a send to a person who stopped texts = %d, want 400", a.status)
	}
	if a := do(t, h, http.MethodDelete, "/2010-04-01/Accounts/"+testSID+"/IncomingPhoneNumbers/"+sid+".json", ""); a.status != http.StatusNoContent {
		t.Fatalf("release = %d", a.status)
	}
	if _, err := f.Inbound(t.Context(), twiliofake.InboundInput{From: person, To: n, Body: "START"}); err == nil {
		t.Fatal("a reply to a released number got no error")
	}
	if len(got) != 1 {
		t.Fatalf("a released number got a reply: %v", got)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
