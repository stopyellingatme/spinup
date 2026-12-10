package retellfake

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/voice/retell"
)

const (
	key    = "fake-test-key"
	number = "+15555550100"
	caller = "+15555550123"
)

var start = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func newFake() *Fake {
	return New(Options{Key: key, Now: func() time.Time { return start }})
}

// do sends one request to the handler of the fake.
func do(t *testing.T, f *Fake, method, path, auth, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequestWithContext(t.Context(), method, "http://retell.fake"+path, nil)
	} else {
		r = httptest.NewRequestWithContext(t.Context(), method, "http://retell.fake"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	f.Handler().ServeHTTP(w, r)
	return w
}

func api(t *testing.T, f *Fake, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	return do(t, f, method, path, "Bearer "+key, body)
}

func field(t *testing.T, w *httptest.ResponseRecorder, name string) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode %s: %v", w.Body, err)
	}
	s, _ := m[name].(string)
	return s
}

// agent makes an LLM and an agent with both storage fields and the storage
// setting everything, and returns the agent ID.
func agent(t *testing.T, f *Fake, url string) string {
	t.Helper()
	return agentWith(t, f, url, "everything")
}

// agentWith makes an LLM and an agent with the storage setting and returns the agent ID.
func agentWith(t *testing.T, f *Fake, url, setting string) string {
	t.Helper()
	w := api(t, f, "POST", "/create-retell-llm", `{"general_prompt":"Be brief.","begin_message":"Hello."}`)
	if w.Code != 201 {
		t.Fatalf("create-retell-llm = %d %s", w.Code, w.Body)
	}
	llm := field(t, w, "llm_id")
	w = api(t, f, "POST", "/create-agent", `{"response_engine":{"type":"retell-llm","llm_id":"`+llm+`"},"voice_id":"test-voice",
"webhook_url":"`+url+`","webhook_events":["call_started","call_ended","call_analyzed"],
"data_storage_setting":"`+setting+`","data_storage_retention_days":30}`)
	if w.Code != 201 {
		t.Fatalf("create-agent = %d %s", w.Code, w.Body)
	}
	return field(t, w, "agent_id")
}

func TestDefaultKey(t *testing.T) {
	t.Parallel()
	f := New(Options{})
	if w := do(t, f, "POST", "/create-retell-llm", "Bearer "+retell.DevKey, `{}`); w.Code != 201 {
		t.Fatalf("the default key got %d", w.Code)
	}
}

func TestAuth(t *testing.T) {
	t.Parallel()
	f := newFake()
	for _, auth := range []string{"", "Bearer wrong", key, "Basic " + key, "Bearer " + key + " "} {
		if w := do(t, f, "POST", "/create-retell-llm", auth, `{}`); w.Code != 401 {
			t.Errorf("Authorization %q got %d, want 401", auth, w.Code)
		}
	}
	if len(f.Requests()) != 5 {
		t.Fatalf("Requests = %d, want 5", len(f.Requests()))
	}
}

func TestCreateAgentNeedsFields(t *testing.T) {
	t.Parallel()
	f := newFake()
	llm := field(t, api(t, f, "POST", "/create-retell-llm", `{}`), "llm_id")
	for _, body := range []string{
		`{"response_engine":{"type":"retell-llm","llm_id":"` + llm + `"},"data_storage_setting":"everything","data_storage_retention_days":1}`,
		`{"voice_id":"v","data_storage_setting":"everything","data_storage_retention_days":1}`,
		`{"response_engine":{"type":"retell-llm","llm_id":"llm_unknown"},"voice_id":"v"}`,
		`{"response_engine":{"type":"retell-llm","llm_id":"` + llm + `"},"voice_id":""}`,
		`not json`,
	} {
		if w := api(t, f, "POST", "/create-agent", body); w.Code != 400 {
			t.Errorf("create-agent %s got %d, want 400", body, w.Code)
		}
	}
}

func TestUpdates(t *testing.T) {
	t.Parallel()
	f := newFake()
	id := agent(t, f, "http://127.0.0.1:1/hook")
	a, _ := f.Agent(id)
	if w := api(t, f, "PATCH", "/update-retell-llm/"+a.LLMID, `{"general_prompt":"Be short.","begin_message":"Hi."}`); w.Code != 200 {
		t.Fatalf("update-retell-llm = %d", w.Code)
	}
	if w := api(t, f, "PATCH", "/update-agent/"+id, `{"voice_id":"test-voice-b","agent_name":"n","data_storage_setting":"everything","data_storage_retention_days":730}`); w.Code != 200 || field(t, w, "agent_id") != id {
		t.Fatalf("update-agent = %d %s", w.Code, w.Body)
	}
	a, _ = f.Agent(id)
	if a.GeneralPrompt != "Be short." || a.BeginMessage != "Hi." || a.VoiceID != "test-voice-b" || a.Name != "n" ||
		a.DataStorageSetting != "everything" || a.DataStorageRetentionDays != 730 || a.WebhookURL != "http://127.0.0.1:1/hook" {
		t.Fatalf("agent = %+v", a)
	}
	for _, p := range []string{"/update-retell-llm/llm_unknown", "/update-agent/agent_unknown", "/update-phone-number/+15555550199"} {
		if w := api(t, f, "PATCH", p, `{}`); w.Code != 404 {
			t.Errorf("%s got %d, want 404", p, w.Code)
		}
	}
	if w := api(t, f, "GET", "/list-agents", ""); w.Code != 404 {
		t.Errorf("an unknown route got %d, want 404", w.Code)
	}
	if err := f.Publish(id); err != nil {
		t.Fatal(err)
	}
	if a, _ := f.Agent(id); !a.Published {
		t.Fatal("the agent is not published")
	}
	if w := api(t, f, "PATCH", "/update-agent/"+id, `{"voice_id":"test-voice-c","data_storage_setting":"everything","data_storage_retention_days":1}`); w.Code != 400 {
		t.Fatalf("an update after Publish got %d, want 400", w.Code)
	}
	if a, _ := f.Agent(id); a.VoiceID != "test-voice-b" {
		t.Fatal("a refused update changed the agent")
	}
	if err := f.Publish("agent_unknown"); err == nil {
		t.Fatal("Publish of an unknown agent = nil")
	}
}

func TestNumbers(t *testing.T) {
	t.Parallel()
	f := newFake()
	id := agent(t, f, "http://127.0.0.1:1/hook")
	f.AddNumber(number)
	if _, ok := f.Number(number); ok {
		t.Fatal("a new number is bound")
	}
	for _, body := range []string{
		`{"inbound_agents":[{"agent_id":"` + id + `","weight":0.5}]}`,
		`{"inbound_agents":[{"agent_id":"` + id + `","weight":0.7},{"agent_id":"` + id + `","weight":0.7}]}`,
		`{"inbound_agents":[{"agent_id":"` + id + `","weight":0}]}`,
		`{"inbound_agents":[{"agent_id":"","weight":1}]}`,
		`{"inbound_agents":[{"agent_id":"` + id + `","weight":1.5},{"agent_id":"` + id + `","weight":-0.5}]}`,
	} {
		if w := api(t, f, "PATCH", "/update-phone-number/"+number, body); w.Code != 400 {
			t.Errorf("%s got %d, want 400", body, w.Code)
		}
	}
	if _, ok := f.Number(number); ok {
		t.Fatal("a refused call bound the number")
	}
	if w := api(t, f, "PATCH", "/update-phone-number/"+number, `{"inbound_agents":[{"agent_id":"`+id+`","weight":0.25},{"agent_id":"other","weight":0.75}]}`); w.Code != 200 {
		t.Fatalf("weights that add up to 1 got %d", w.Code)
	}
	if got, ok := f.Number(number); !ok || got != id {
		t.Fatalf("Number = %q, %v", got, ok)
	}
	if _, ok := f.Number("+15555550199"); ok {
		t.Fatal("an unknown number is bound")
	}
}

func TestRequestsAndFailNext(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.FailNext("/create-retell-llm", 503)
	if w := api(t, f, "POST", "/create-retell-llm", `{"general_prompt":"a"}`); w.Code != 503 {
		t.Fatalf("FailNext: got %d, want 503", w.Code)
	}
	if w := api(t, f, "POST", "/create-retell-llm", `{"general_prompt":"b"}`); w.Code != 201 || field(t, w, "llm_id") == "" {
		t.Fatalf("the call after FailNext got %d", w.Code)
	}
	reqs := f.Requests()
	if len(reqs) != 2 || reqs[0].Method != http.MethodPost || reqs[0].Path != "/create-retell-llm" || string(reqs[0].Body) != `{"general_prompt":"a"}` ||
		string(reqs[1].Body) != `{"general_prompt":"b"}` || reqs[1].Header.Get("Authorization") != "Bearer "+key {
		t.Fatalf("Requests = %+v", reqs)
	}
	reqs[0].Body[0] = 'x'
	if f.Requests()[0].Body[0] != '{' {
		t.Fatal("Requests returns the memory of the fake")
	}
}

func TestStorageFields(t *testing.T) {
	t.Parallel()
	f := newFake()
	llm := field(t, api(t, f, "POST", "/create-retell-llm", `{}`), "llm_id")
	engine := `"response_engine":{"type":"retell-llm","llm_id":"` + llm + `"},"voice_id":"v"`
	if err := f.CheckStorage(); err != nil {
		t.Fatalf("CheckStorage with no agent call = %v", err)
	}
	full := field(t, api(t, f, "POST", "/create-agent", `{`+engine+`,"data_storage_setting":"everything","data_storage_retention_days":5}`), "agent_id")
	if err := f.CheckStorage(); err != nil {
		t.Fatal(err)
	}
	w := api(t, f, "POST", "/create-agent", `{`+engine+`}`)
	if w.Code != 201 {
		t.Fatalf("a raw call with no storage field got %d", w.Code)
	}
	a, _ := f.Agent(field(t, w, "agent_id"))
	if a.DataStorageSetting != "everything" || a.DataStorageRetentionDays != 0 {
		t.Fatalf("agent = %+v, want everything and a retention of 0", a)
	}
	err := f.CheckStorage()
	if err == nil || !strings.Contains(err.Error(), "POST /create-agent") || !strings.Contains(err.Error(), "data_storage_setting") {
		t.Fatalf("CheckStorage = %v, want an error that names the call", err)
	}
	// An update with no storage field gets the defaults of the vendor too.
	g := newFake()
	id := agent(t, g, "http://127.0.0.1:1/hook")
	if w := api(t, g, "PATCH", "/update-agent/"+id, `{"voice_id":"v2","data_storage_setting":"everything"}`); w.Code != 200 {
		t.Fatalf("update-agent = %d", w.Code)
	}
	if a, _ := g.Agent(id); a.DataStorageRetentionDays != 0 {
		t.Fatalf("retention = %d, want 0", a.DataStorageRetentionDays)
	}
	if err := g.CheckStorage(); err == nil || !strings.Contains(err.Error(), "PATCH /update-agent/"+id) || !strings.Contains(err.Error(), "data_storage_retention_days") {
		t.Fatalf("CheckStorage = %v", err)
	}
	for _, body := range []string{
		`{` + engine + `,"data_storage_setting":"some","data_storage_retention_days":5}`,
		`{` + engine + `,"data_storage_setting":"everything","data_storage_retention_days":731}`,
		`{` + engine + `,"data_storage_setting":"everything","data_storage_retention_days":0}`,
	} {
		if w := api(t, f, "POST", "/create-agent", body); w.Code != 400 {
			t.Errorf("%s got %d, want 400", body, w.Code)
		}
	}
	if w := api(t, f, "PATCH", "/update-agent/"+full, `{"data_storage_setting":"everything","data_storage_retention_days":731}`); w.Code != 400 {
		t.Errorf("an update with 731 days got %d, want 400", w.Code)
	}
	if w := api(t, f, "POST", "/create-agent", `{`+engine+`,"data_storage_setting":"everything_except_pii","data_storage_retention_days":730}`); w.Code != 201 {
		t.Errorf("the third setting got %d, want 201", w.Code)
	}
}

// listener records each event that it gets and answers with the status of answer.
type listener struct {
	mu     sync.Mutex
	got    []string
	bodies [][]byte
	answer func(event string, try int) int
	tries  map[string]int
	t      *testing.T
}

func (l *listener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var ev struct {
		Event string `json:"event"`
	}
	_ = json.Unmarshal(body, &ev)
	sig := r.Header.Get(retell.SignatureHeader)
	parts := strings.SplitN(sig, ",", 2)
	ts := strings.TrimPrefix(parts[0], "v=")
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(body)
	mac.Write([]byte(ts))
	if len(parts) != 2 || parts[1] != "d="+hex.EncodeToString(mac.Sum(nil)) || ts != strconv.FormatInt(start.UnixMilli(), 10) {
		l.t.Errorf("the event %s has the signature %q", ev.Event, sig)
	}
	if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
		l.t.Errorf("the event is %s with the type %q", r.Method, r.Header.Get("Content-Type"))
	}
	l.mu.Lock()
	l.tries[ev.Event]++
	try := l.tries[ev.Event]
	l.got = append(l.got, ev.Event)
	l.bodies = append(l.bodies, body)
	l.mu.Unlock()
	w.WriteHeader(l.answer(ev.Event, try))
}

func serve(t *testing.T, answer func(string, int) int) (*listener, string) {
	t.Helper()
	l := &listener{answer: answer, tries: map[string]int{}, t: t}
	srv := httptest.NewServer(l)
	t.Cleanup(srv.Close)
	return l, srv.URL + "/api/webhooks/retell"
}

func TestCall(t *testing.T) {
	t.Parallel()
	l, url := serve(t, func(event string, try int) int {
		if event == "call_ended" && try < 3 {
			return 500
		}
		return 204
	})
	f := newFake()
	id := agent(t, f, url)
	in := CallInput{AgentID: id, From: caller, To: number, Transcript: "Agent: Hello.", Summary: "Short.", Duration: 9 * time.Second}
	callID, err := f.Call(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"call_started", "call_ended", "call_ended", "call_ended", "call_analyzed"}
	if strings.Join(l.got, " ") != strings.Join(want, " ") {
		t.Fatalf("events = %v, want %v", l.got, want)
	}
	in.Start = start
	if !bytes.Equal(l.bodies[0], Payload("call_started", in, callID)) || !bytes.Equal(l.bodies[4], Payload("call_analyzed", in, callID)) {
		t.Fatalf("the bodies are not the payloads of the call: %s", l.bodies[0])
	}
	second, err := f.Call(t.Context(), in)
	if err != nil || second == callID {
		t.Fatalf("a second call = %q, %v, want a new call ID", second, err)
	}
	if _, err := f.Call(t.Context(), CallInput{AgentID: "agent_unknown"}); err == nil {
		t.Fatal("a call of an unknown agent = nil")
	}
}

// TestCallRefusesMetadataOnly follows ADR 0046 section 6.6. The content of an
// event of an agent with basic_attributes_only is not verified, so the fake
// does not simulate it.
func TestCallRefusesMetadataOnly(t *testing.T) {
	t.Parallel()
	l, url := serve(t, func(string, int) int { return 204 })
	f := newFake()
	id := agentWith(t, f, url, "basic_attributes_only")
	_, err := f.Call(t.Context(), CallInput{AgentID: id, From: caller, To: number, Transcript: "Agent: Hello.", Summary: "Short."})
	if err == nil {
		t.Fatal("Call of a metadata-only agent = nil, want a refusal")
	}
	msg := err.Error()
	lines := strings.Split(msg, "\n")
	if !strings.Contains(msg, "basic_attributes_only") || !strings.Contains(msg, "not verified") ||
		!strings.HasPrefix(lines[len(lines)-1], "Try: ") || !strings.Contains(lines[len(lines)-1], "everything") {
		t.Fatalf("Call = %q, want a refusal that names the storage mode and ends with a Try: line that names everything", msg)
	}
	if w := do(t, f, "POST", "/_fake/calls", "", `{"agent_id":"`+id+`"}`); w.Code != 400 || !strings.Contains(w.Body.String(), "basic_attributes_only") {
		t.Fatalf("POST /_fake/calls = %d %s, want 400 with the refusal", w.Code, w.Body)
	}
	if len(l.got) != 0 {
		t.Fatalf("the fake sent events for a metadata-only agent: %v", l.got)
	}
}

func TestCallGivesUp(t *testing.T) {
	t.Parallel()
	l, url := serve(t, func(event string, _ int) int {
		if event == "call_started" {
			return 500
		}
		return 200
	})
	f := newFake()
	id := agent(t, f, url)
	_, err := f.Call(t.Context(), CallInput{AgentID: id, From: caller, To: number})
	if err == nil || !strings.Contains(err.Error(), "call_started") || !strings.Contains(err.Error(), "Try:") {
		t.Fatalf("Call = %v, want an error that names call_started", err)
	}
	want := "call_started call_started call_started call_started call_ended call_analyzed"
	if strings.Join(l.got, " ") != want {
		t.Fatalf("events = %v, want %s", l.got, want)
	}
}

func TestPayload(t *testing.T) {
	t.Parallel()
	in := CallInput{AgentID: "agent_1", From: caller, To: number, Transcript: "Agent: Hello.", Summary: "Short.", Duration: 2 * time.Second, Start: start}
	type call struct {
		CallID       string         `json:"call_id"`
		AgentID      string         `json:"agent_id"`
		Status       string         `json:"call_status"`
		Direction    string         `json:"direction"`
		From         string         `json:"from_number"`
		To           string         `json:"to_number"`
		Start        int64          `json:"start_timestamp"`
		End          *int64         `json:"end_timestamp"`
		Duration     *int64         `json:"duration_ms"`
		Transcript   *string        `json:"transcript"`
		CallAnalysis map[string]any `json:"call_analysis"`
	}
	read := func(event string) call {
		var p struct {
			Event string `json:"event"`
			Call  call   `json:"call"`
		}
		if err := json.Unmarshal(Payload(event, in, "call_1"), &p); err != nil || p.Event != event {
			t.Fatalf("Payload(%s): %v %+v", event, err, p)
		}
		return p.Call
	}
	s := read("call_started")
	if s.CallID != "call_1" || s.AgentID != "agent_1" || s.Direction != "inbound" || s.From != caller || s.To != number ||
		s.Start != start.UnixMilli() || s.End != nil || s.Transcript != nil || s.CallAnalysis != nil || s.Duration != nil {
		t.Fatalf("call_started = %+v", s)
	}
	e := read("call_ended")
	if e.End == nil || *e.End != start.UnixMilli()+2000 || *e.Duration != 2000 || *e.Transcript != in.Transcript || e.CallAnalysis != nil {
		t.Fatalf("call_ended = %+v", e)
	}
	a := read("call_analyzed")
	if *a.Transcript != in.Transcript || a.CallAnalysis["call_summary"] != "Short." {
		t.Fatalf("call_analyzed = %+v", a)
	}
}

func TestControlRoutes(t *testing.T) {
	t.Parallel()
	l, url := serve(t, func(string, int) int { return 204 })
	f := newFake()
	if w := do(t, f, "POST", "/_fake/numbers", "", `{"number":"`+number+`"}`); w.Code != 201 {
		t.Fatalf("POST /_fake/numbers = %d %s", w.Code, w.Body)
	}
	id := agent(t, f, url)
	if w := api(t, f, "PATCH", "/update-phone-number/"+number, `{"inbound_agents":[{"agent_id":"`+id+`","weight":1}]}`); w.Code != 200 {
		t.Fatalf("the number of the control route is not known: %d", w.Code)
	}
	w := do(t, f, "POST", "/_fake/calls", "", `{"agent_id":"`+id+`","from":"`+caller+`","to":"`+number+`","transcript":"Agent: Hello.","summary":"Short.","duration_ms":3000}`)
	if w.Code != 201 || !strings.HasPrefix(field(t, w, "call_id"), "call_") {
		t.Fatalf("POST /_fake/calls = %d %s", w.Code, w.Body)
	}
	if strings.Join(l.got, " ") != "call_started call_ended call_analyzed" {
		t.Fatalf("events = %v", l.got)
	}
	for _, c := range []struct{ path, body string }{
		{"/_fake/numbers", `{"number":""}`},
		{"/_fake/numbers", `{"number":"5555550100"}`},
		{"/_fake/numbers", `not json`},
		{"/_fake/calls", `{"agent_id":"agent_unknown"}`},
		{"/_fake/calls", `{"agent_id":""}`},
	} {
		if w := do(t, f, "POST", c.path, "", c.body); w.Code < 400 || w.Code >= 500 {
			t.Errorf("%s %s got %d, want a 4xx", c.path, c.body, w.Code)
		}
	}
}

func TestTransport(t *testing.T) {
	t.Parallel()
	f := newFake()
	c := &http.Client{Transport: f.Transport()}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://api.retellai.com/create-retell-llm", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d", res.StatusCode)
	}
}
