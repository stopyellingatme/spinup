package twiliofake_test

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/sms/twilio/twiliofake"
)

// trunkOne is a synthetic trunk ID.
const trunkOne = "TK0123456789abcdef0123456789abcdef"

func trunkForm(trunk string) string { return url.Values{"TrunkSid": {trunk}}.Encode() }

// TestNumbersTrunk checks T30, T31, and T33.
func TestNumbersTrunk(t *testing.T) {
	t.Parallel()
	f, h := newFake()
	const n = "+15555550127"
	f.Offer(n)
	sid := do(t, h, http.MethodPost, numbersAPI, buyForm(n)).body["sid"].(string)
	path := "/2010-04-01/Accounts/" + testSID + "/IncomingPhoneNumbers/" + sid + ".json"
	if _, ok := f.Trunk(n); ok {
		t.Fatal("Trunk of a number with no update has a value")
	}
	a := do(t, h, http.MethodPost, path, trunkForm(trunkOne))
	if a.status != http.StatusOK || a.body["sid"] != sid || a.body["phone_number"] != n || a.body["trunk_sid"] != trunkOne || a.body["sms_url"] != hookOne {
		t.Fatalf("update = %d %v, want 200 with the number, the trunk, and the address of the purchase", a.status, a.body)
	}
	if got, ok := f.Trunk(n); !ok || got != trunkOne {
		t.Fatalf("Trunk = %q, %v, want %s", got, ok, trunkOne)
	}
	// The list shows the trunk.
	list := do(t, h, http.MethodGet, numbersAPI+"?PhoneNumber="+url.QueryEscape(n), "")
	if e := list.body["incoming_phone_numbers"].([]any)[0].(map[string]any); e["trunk_sid"] != trunkOne {
		t.Fatalf("entry = %v, want the trunk", e)
	}
	// An unknown SID answers 404 (T31).
	wantError(t, do(t, h, http.MethodPost, "/2010-04-01/Accounts/"+testSID+"/IncomingPhoneNumbers/PNunknown.json", trunkForm(trunkOne)), http.StatusNotFound, 20404)
	// The fake supports no other field of the update.
	wantError(t, do(t, h, http.MethodPost, path, url.Values{"TrunkSid": {trunkOne}, "VoiceUrl": {"https://voice.example.test"}}.Encode()), http.StatusBadRequest, 0)
	wantError(t, do(t, h, http.MethodPost, path, url.Values{"FriendlyName": {"x"}}.Encode()), http.StatusBadRequest, 0)
	// Wrong credentials answer 401 (T3).
	if a := call(t, h, path, testSID, "wrong", trunkForm(trunkOne)); a.status != http.StatusUnauthorized {
		t.Fatalf("an update with a wrong token = %d, want 401", a.status)
	}
	// FailNext works for the update path, and the failure changes no trunk.
	f.FailNext(path, http.StatusInternalServerError, 0)
	wantError(t, do(t, h, http.MethodPost, path, trunkForm("TKother")), http.StatusInternalServerError, 0)
	if got, _ := f.Trunk(n); got != trunkOne {
		t.Fatalf("Trunk after a failed update = %q, want %s", got, trunkOne)
	}
	// A number that the fake does not have has no trunk.
	if _, ok := f.Trunk("+15555550199"); ok {
		t.Fatal("Trunk of an unknown number has a value")
	}
	// After a release the number has no trunk.
	if a := do(t, h, http.MethodDelete, path, ""); a.status != http.StatusNoContent {
		t.Fatalf("release = %d", a.status)
	}
	if _, ok := f.Trunk(n); ok {
		t.Fatal("Trunk of a released number has a value")
	}
}

// TestNumbersTrunkKeepsTexts checks T32: a number with a trunk sends and gets texts as before.
func TestNumbersTrunkKeepsTexts(t *testing.T) {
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
	const n = "+15555550128"
	f.Offer(n)
	sid := do(t, h, http.MethodPost, numbersAPI, buyForm(n)).body["sid"].(string)
	if a := do(t, h, http.MethodPost, "/2010-04-01/Accounts/"+testSID+"/IncomingPhoneNumbers/"+sid+".json", trunkForm(trunkOne)); a.status != http.StatusOK {
		t.Fatalf("update = %d", a.status)
	}
	if _, err := f.Inbound(t.Context(), twiliofake.InboundInput{From: person, To: n, Body: "Synthetic reply"}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != hookOne {
		t.Fatalf("the reply went to %v, want %s", got, hookOne)
	}
	if a := send(t, h, sendForm(person, n, "Synthetic text")); a.status != http.StatusCreated {
		t.Fatalf("a send from the number with a trunk = %d %v, want 201", a.status, a.body)
	}
}
