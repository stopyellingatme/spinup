package twiliofake_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/sms/twilio/twiliofake"
)

func TestReadMessage(t *testing.T) {
	f, h := newFake()
	request := func(method, path, body, token string) answer {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		r.SetBasicAuth(testSID, token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		a := answer{status: w.Code}
		if err := json.Unmarshal(w.Body.Bytes(), &a.body); err != nil {
			t.Fatal(err)
		}
		return a
	}
	const body = "  Synthetic reply\n"
	sid, err := f.Inbound(t.Context(), twiliofake.InboundInput{From: person, To: sender, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	sent := send(t, h, sendForm(person, sender, body))
	control := request(http.MethodPost, "/_fake/inbound", `{"from":"`+person+`","to":"`+sender+`","body":"control reply"}`, testToken)
	if control.status != 201 {
		t.Fatalf("control inbound = %+v", control)
	}
	for _, c := range []struct {
		sid, from, to, body, direction string
	}{
		{sid, person, sender, body, "inbound"},
		{sent.body["sid"].(string), sender, person, body, "outbound-api"},
		{control.body["message_sid"].(string), person, sender, "control reply", "inbound"},
	} {
		path := strings.TrimSuffix(sendPath, ".json") + "/" + c.sid + ".json"
		a := request(http.MethodGet, path, "", testToken)
		if a.status != 200 || a.body["direction"] != c.direction || a.body["from"] != c.from || a.body["to"] != c.to || a.body["body"] != c.body {
			t.Fatalf("read message = %+v", a)
		}
		wantError(t, request(http.MethodGet, path, "", "wrong-token"), 401, 20003)
		otherAccount := strings.Replace(path, testSID, "ACother", 1)
		wantError(t, request(http.MethodGet, otherAccount, "", testToken), 401, 20003)
	}
	path := strings.TrimSuffix(sendPath, ".json") + "/SMmissing.json"
	wantError(t, request(http.MethodGet, path, "", testToken), 404, 20404)
	if len(f.Messages()) != 1 {
		t.Fatal("the inbound records changed the list of sent texts")
	}
}
