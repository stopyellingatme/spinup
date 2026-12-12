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

	"github.com/stopyellingatme/spinup/kit/x/sms/twilio"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio/twiliofake"
)

// The numbers of the tests are from the range that is reserved for fiction.
const (
	testSID   = "ACtest0000000000000000000000000001"
	testToken = "test-auth-token-one"
	person    = "+15555550100"
	sender    = "+15555550111"
	sendPath  = "/2010-04-01/Accounts/" + testSID + "/Messages.json"
)

type answer struct {
	status int
	body   map[string]any
}

// call sends one POST to the handler of the fake with HTTP Basic of user and pass.
func call(t *testing.T, h http.Handler, path, user, pass, body string) answer {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	if user != "" || pass != "" {
		r.SetBasicAuth(user, pass)
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	a := answer{status: w.Code}
	if err := json.Unmarshal(w.Body.Bytes(), &a.body); err != nil {
		t.Fatalf("POST %s: the answer %q is not JSON: %v", path, w.Body, err)
	}
	return a
}

func newFake() (*twiliofake.Fake, http.Handler) {
	f := twiliofake.New(twiliofake.Options{AccountSID: testSID, AuthToken: testToken})
	f.AddNumber(sender, "")
	return f, f.Handler()
}

func sendForm(to, from, body string) string {
	v := url.Values{}
	for name, value := range map[string]string{"To": to, "From": from, "Body": body} {
		if value != "" {
			v.Set(name, value)
		}
	}
	return v.Encode()
}

func send(t *testing.T, h http.Handler, form string) answer {
	t.Helper()
	return call(t, h, sendPath, testSID, testToken, form)
}

// wantError checks the error JSON of T6.
func wantError(t *testing.T, a answer, status, code int) {
	t.Helper()
	if a.status != status {
		t.Fatalf("status = %d, want %d: %v", a.status, status, a.body)
	}
	if a.body["status"] != float64(status) || a.body["message"] == "" {
		t.Fatalf("error body = %v, want the fields status and message", a.body)
	}
	if code == 0 {
		return
	}
	if a.body["code"] != float64(code) || !strings.HasSuffix(a.body["more_info"].(string), "/errors/"+itoa(code)) {
		t.Fatalf("error body = %v, want the code %d and more_info", a.body, code)
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestCredentials(t *testing.T) {
	t.Parallel()
	f, h := newFake()
	form := sendForm(person, sender, "Synthetic text")
	wantError(t, call(t, h, sendPath, testSID, "wrong-token", form), 401, 20003)
	wantError(t, call(t, h, sendPath, "", "", form), 401, 20003)
	wantError(t, call(t, h, "/2010-04-01/Accounts/ACother/Messages.json", testSID, testToken, form), 401, 20003)
	if len(f.Messages()) != 0 {
		t.Fatal("a call with wrong credentials stored a text")
	}
	if n := len(f.Requests()); n != 3 {
		t.Fatalf("Requests holds %d requests, want 3", n)
	}
	// The dev values are the default.
	d := twiliofake.New(twiliofake.Options{})
	d.AddNumber(sender, "")
	path := "/2010-04-01/Accounts/" + twilio.DevAccountSID + "/Messages.json"
	if a := call(t, d.Handler(), path, twilio.DevAccountSID, twilio.DevAuthToken, form); a.status != 201 {
		t.Fatalf("a send with the dev values got %d %v", a.status, a.body)
	}
}

func TestSendRefusals(t *testing.T) {
	t.Parallel()
	f, h := newFake()
	wantError(t, send(t, h, sendForm("", sender, "x")), 400, 21604)
	wantError(t, send(t, h, sendForm(person, "", "x")), 400, 21603)
	wantError(t, send(t, h, sendForm(person, sender, "")), 400, 21602)
	wantError(t, send(t, h, sendForm(person, sender, strings.Repeat("é", 1601))), 400, 21617)
	wantError(t, send(t, h, sendForm(person, "+15555550199", "x")), 400, 21606)
	if a := send(t, h, sendForm(person, sender, strings.Repeat("é", 1600))); a.status != 201 {
		t.Fatalf("a body of 1600 characters got %d %v, want 201", a.status, a.body)
	}
	if len(f.Messages()) != 1 {
		t.Fatalf("the fake holds %d texts, want 1", len(f.Messages()))
	}
}

func TestSendAccepted(t *testing.T) {
	t.Parallel()
	f, h := newFake()
	a := send(t, h, sendForm(person, sender, "Synthetic text"))
	sid, _ := a.body["sid"].(string)
	if a.status != 201 || !strings.HasPrefix(sid, "SM") || len(sid) != 34 || a.body["status"] != "queued" {
		t.Fatalf("answer = %d %v, want 201 with sid and the status queued", a.status, a.body)
	}
	msgs := f.Messages()
	if len(msgs) != 1 || msgs[0].SID != sid || msgs[0].To != person || msgs[0].From != sender || msgs[0].Body != "Synthetic text" || msgs[0].Status != "queued" {
		t.Fatalf("Messages = %+v", msgs)
	}
	reqs := f.Requests()
	if len(reqs) != 1 || reqs[0].Method != http.MethodPost || reqs[0].Path != sendPath || string(reqs[0].Body) != sendForm(person, sender, "Synthetic text") {
		t.Fatalf("Requests = %+v", reqs)
	}
}

func TestStopAndStart(t *testing.T) {
	t.Parallel()
	f, h := newFake()
	ctx := t.Context()
	for _, word := range []string{" stop ", "STOPALL", "Unsubscribe", "CANCEL", "END", "QUIT", "REVOKE", "OPTOUT"} {
		if _, err := f.Inbound(ctx, twiliofake.InboundInput{From: person, To: sender, Body: word}); err != nil {
			t.Fatal(err)
		}
		if !f.Blocked(sender, person) {
			t.Fatalf("%q did not block the person", word)
		}
		wantError(t, send(t, h, sendForm(person, sender, "Synthetic text")), 400, 21610)
		// A stop holds for this sender number only.
		if f.Blocked("+15555550112", person) {
			t.Fatal("the block holds for another sender")
		}
		start := "START"
		if word == "END" {
			start = "unstop"
		}
		if _, err := f.Inbound(ctx, twiliofake.InboundInput{From: person, To: sender, Body: start}); err != nil {
			t.Fatal(err)
		}
		if f.Blocked(sender, person) {
			t.Fatalf("%s did not remove the block", start)
		}
	}
	// A stop word with more words is no keyword, and YES is no start word of the fake.
	if _, err := f.Inbound(ctx, twiliofake.InboundInput{From: person, To: sender, Body: "please stop now"}); err != nil {
		t.Fatal(err)
	}
	if f.Blocked(sender, person) {
		t.Fatal("a text with a stop word and more words blocked the person")
	}
	if a := send(t, h, sendForm(person, sender, "Synthetic text")); a.status != 201 {
		t.Fatalf("a send after START got %d %v", a.status, a.body)
	}
	if _, err := f.Inbound(ctx, twiliofake.InboundInput{From: person, To: "+15555550199", Body: "STOP"}); err == nil {
		t.Fatal("a reply to a number that the fake does not have gave no error")
	}
}

// TestInbound uses a real listener: Inbound posts one signed form request, also after a 500 (T11, T12, T15).
func TestInbound(t *testing.T) {
	t.Parallel()
	type got struct {
		header http.Header
		body   string
		path   string
	}
	var mu sync.Mutex
	var seen []got
	status := http.StatusNoContent
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, got{r.Header.Clone(), string(body), r.Method + " " + r.URL.RequestURI()})
		code := status
		mu.Unlock()
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	address := srv.URL + "/api/webhooks/twilio_sms"
	f := twiliofake.New(twiliofake.Options{AccountSID: testSID, AuthToken: testToken})
	f.AddNumber(sender, address)
	in := twiliofake.InboundInput{From: person, To: sender, Body: "Synthetic reply", OptOutType: "HELP"}
	sid, err := f.Inbound(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(seen) != 1 {
		t.Fatalf("the listener got %d requests, want 1", len(seen))
	}
	first := seen[0]
	mu.Unlock()
	if first.path != "POST /api/webhooks/twilio_sms" || first.header.Get("Content-Type") != "application/x-www-form-urlencoded" {
		t.Fatalf("request = %s, Content-Type %q", first.path, first.header.Get("Content-Type"))
	}
	form, err := url.ParseQuery(first.body)
	if err != nil {
		t.Fatal(err)
	}
	want := twiliofake.Form(testSID, sid, in)
	if form.Encode() != want.Encode() {
		t.Fatalf("form = %v, want %v", form, want)
	}
	for _, name := range []string{"MessageSid", "AccountSid", "From", "To", "Body", "NumMedia", "NumSegments", "OptOutType"} {
		if !form.Has(name) {
			t.Errorf("the reply has no %s", name)
		}
	}
	if got := first.header.Get(twilio.SignatureHeader); got != twiliofake.Sign(testToken, address, form) {
		t.Fatalf("X-Twilio-Signature = %q, want the signature over the address and the form", got)
	}
	// With no OptOutType in the input the form has no such field (T13).
	if twiliofake.Form(testSID, sid, twiliofake.InboundInput{From: person, To: sender, Body: "x"}).Has("OptOutType") {
		t.Fatal("the form has OptOutType with no value in the input")
	}

	// A 500 gives an error and no second request.
	mu.Lock()
	status = http.StatusInternalServerError
	mu.Unlock()
	if _, err := f.Inbound(t.Context(), twiliofake.InboundInput{From: person, To: sender, Body: "Another reply"}); err == nil {
		t.Fatal("a 500 of the inbound address gave no error")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 {
		t.Fatalf("the listener got %d requests, want 2: the fake does not send a reply again", len(seen))
	}
}

func TestFailNextAndRedact(t *testing.T) {
	t.Parallel()
	f, h := newFake()
	f.FailNext(sendPath, 503, 0)
	wantError(t, send(t, h, sendForm(person, sender, "Synthetic text")), 503, 0)
	f.FailNext(sendPath, 400, 21211)
	wantError(t, send(t, h, sendForm(person, sender, "Synthetic text")), 400, 21211)
	a := send(t, h, sendForm(person, sender, "Synthetic text"))
	if a.status != 201 {
		t.Fatalf("the send after the failures got %d", a.status)
	}
	sid := a.body["sid"].(string)
	path := "/2010-04-01/Accounts/" + testSID + "/Messages/" + sid + ".json"
	wantError(t, call(t, h, path, testSID, testToken, "Body=x"), 400, 0)
	if r := call(t, h, path, testSID, testToken, "Body="); r.status != 200 || r.body["body"] != "" || r.body["sid"] != sid {
		t.Fatalf("redact = %d %v, want 200 with an empty body", r.status, r.body)
	}
	if f.Messages()[0].Body != "" {
		t.Fatal("the body stayed after the redact")
	}
	wantError(t, call(t, h, "/2010-04-01/Accounts/"+testSID+"/Messages/SMnone.json", testSID, testToken, "Body="), 404, 20404)
	wantError(t, call(t, h, path, testSID, "wrong", "Body="), 401, 20003)
	if n := len(f.Requests()); n != 7 {
		t.Fatalf("Requests holds %d requests, want 7", n)
	}
}

// TestControlRoutes checks the control routes of ADR 0050 section 10.3 (T16, T17, T18).
func TestControlRoutes(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	f := twiliofake.New(twiliofake.Options{AccountSID: testSID, AuthToken: testToken})
	h := f.Handler()
	control := func(method, path, body string) answer {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		a := answer{status: w.Code}
		if err := json.Unmarshal(w.Body.Bytes(), &a.body); err != nil {
			t.Fatalf("%s %s: %q: %v", method, path, w.Body, err)
		}
		return a
	}
	if a := control(http.MethodPost, "/_fake/numbers", `{"number":"`+sender+`","url":"`+srv.URL+`/hook"}`); a.status != 201 {
		t.Fatalf("POST /_fake/numbers = %d %v", a.status, a.body)
	}
	if a := control(http.MethodPost, "/_fake/numbers", `{"number":"5555"}`); a.status != 400 {
		t.Fatalf("POST /_fake/numbers with a bad number = %d", a.status)
	}
	if a := send(t, h, sendForm(person, sender, "Synthetic text")); a.status != 201 {
		t.Fatalf("a send from the new number got %d %v", a.status, a.body)
	}
	a := control(http.MethodPost, "/_fake/inbound", `{"from":"`+person+`","to":"`+sender+`","body":"STOP"}`)
	if a.status != 201 || a.body["message_sid"] == "" {
		t.Fatalf("POST /_fake/inbound = %d %v", a.status, a.body)
	}
	mu.Lock()
	if len(bodies) != 1 || !strings.Contains(bodies[0], "Body=STOP") {
		t.Fatalf("the inbound address got %v", bodies)
	}
	mu.Unlock()
	if !f.Blocked(sender, person) {
		t.Fatal("POST /_fake/inbound with STOP did not block the person")
	}
	if a := control(http.MethodPost, "/_fake/inbound", `{"from":"`+person+`","to":"+15555550199","body":"x"}`); a.status != 404 {
		t.Fatalf("POST /_fake/inbound to an unknown number = %d", a.status)
	}
	list := control(http.MethodGet, "/_fake/messages", "")
	msgs, _ := list.body["messages"].([]any)
	if list.status != 200 || len(msgs) != 1 || msgs[0].(map[string]any)["to"] != person {
		t.Fatalf("GET /_fake/messages = %d %v", list.status, list.body)
	}
	// The control routes are not API requests.
	if n := len(f.Requests()); n != 1 {
		t.Fatalf("Requests holds %d requests, want only the send", n)
	}
}

// TestTransport checks that the transport serves the fake with no socket.
func TestTransport(t *testing.T) {
	t.Parallel()
	f, _ := newFake()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://api.twilio.com"+sendPath, strings.NewReader(sendForm(person, sender, "Synthetic text")))
	if err != nil {
		t.Fatal(err)
	}
	r.SetBasicAuth(testSID, testToken)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := f.Transport().RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated || len(f.Messages()) != 1 {
		t.Fatalf("status %d, messages %d", res.StatusCode, len(f.Messages()))
	}
}
