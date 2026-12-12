package retellfake

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// toolAgent makes an LLM with one custom tool and an agent, and returns the agent ID.
func toolAgent(t *testing.T, f *Fake, toolURL string) string {
	t.Helper()
	w := api(t, f, "POST", "/create-retell-llm", `{"general_prompt":"Be brief.","begin_message":"Hello.","general_tools":[
{"type":"custom","name":"lookup_order","description":"Find an order.","url":"`+toolURL+`","parameters":{"type":"object","properties":{}},
"method":"POST","timeout_ms":10000,"max_retry":0,"args_at_root":false}]}`)
	if w.Code != 201 {
		t.Fatalf("create-retell-llm = %d %s", w.Code, w.Body)
	}
	llm := field(t, w, "llm_id")
	w = api(t, f, "POST", "/create-agent", `{"response_engine":{"type":"retell-llm","llm_id":"`+llm+`"},"voice_id":"test-voice",
"webhook_url":"https://hooks.example.test/x","data_storage_setting":"everything","data_storage_retention_days":30}`)
	if w.Code != 201 {
		t.Fatalf("create-agent = %d %s", w.Code, w.Body)
	}
	return field(t, w, "agent_id")
}

// toolTarget records each tool request and answers with status.
type toolTarget struct {
	mu      sync.Mutex
	bodies  [][]byte
	headers []http.Header
	methods []string
	status  int
}

func (tt *toolTarget) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	tt.mu.Lock()
	tt.bodies = append(tt.bodies, body)
	tt.headers = append(tt.headers, r.Header.Clone())
	tt.methods = append(tt.methods, r.Method)
	status := tt.status
	tt.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"answer":"found"}`))
}

func (tt *toolTarget) count() int {
	tt.mu.Lock()
	defer tt.mu.Unlock()
	return len(tt.bodies)
}

func TestToolCall(t *testing.T) {
	t.Parallel()
	target := &toolTarget{status: 200}
	srv := httptest.NewServer(target)
	t.Cleanup(srv.Close)
	f := newFake()
	id := toolAgent(t, f, srv.URL+"/api/voice/tools/lookup_order")

	status, body, err := f.ToolCall(t.Context(), ToolCallInput{AgentID: id, Name: "lookup_order", Args: map[string]any{"order": "A-100"}})
	if err != nil {
		t.Fatal(err)
	}
	if status != 200 || string(body) != `{"answer":"found"}` {
		t.Fatalf("ToolCall = %d %s", status, body)
	}
	if target.count() != 1 || target.methods[0] != http.MethodPost || target.headers[0].Get("Content-Type") != "application/json" {
		t.Fatalf("the target got %d requests: %v", target.count(), target.methods)
	}
	var got struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
		Call struct {
			CallID    string `json:"call_id"`
			AgentID   string `json:"agent_id"`
			Direction string `json:"direction"`
		} `json:"call"`
	}
	if err := json.Unmarshal(target.bodies[0], &got); err != nil {
		t.Fatal(err)
	}
	if got.Name != "lookup_order" || got.Args["order"] != "A-100" || got.Call.AgentID != id || got.Call.CallID == "" || got.Call.Direction != "inbound" {
		t.Fatalf("the tool request = %s", target.bodies[0])
	}
	// The signature is the form of an event, and the adapter accepts it (F25).
	p, err := retell.New(config.Base{Env: "dev"}, retell.Env{APIKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.VerifyTool(webhooks.Request{Header: target.headers[0], Body: target.bodies[0], Now: start}); err != nil {
		t.Fatalf("VerifyTool: %v", err)
	}

	// After a 500 the fake sends no second request (F26).
	target.mu.Lock()
	target.status = 500
	target.mu.Unlock()
	status, _, err = f.ToolCall(t.Context(), ToolCallInput{AgentID: id, Name: "lookup_order", CallID: "call_given"})
	if err != nil || status != 500 {
		t.Fatalf("ToolCall after 500 = %d, %v", status, err)
	}
	if n := target.count(); n != 2 {
		t.Fatalf("the target got %d requests, want 2: one for each tool call", n)
	}
	if !strings.Contains(string(target.bodies[1]), `"call_id":"call_given"`) || !strings.Contains(string(target.bodies[1]), `"args":{}`) {
		t.Fatalf("the second request = %s", target.bodies[1])
	}

	// An unknown agent and an unknown tool fail with a Try: line and send nothing.
	for _, in := range []ToolCallInput{{AgentID: "agent_none", Name: "lookup_order"}, {AgentID: id, Name: "other_tool"}} {
		if _, _, err := f.ToolCall(t.Context(), in); err == nil || !strings.Contains(err.Error(), "\nTry: ") {
			t.Errorf("ToolCall(%+v) = %v, want an error with a Try: line", in, err)
		}
	}
	if n := target.count(); n != 2 {
		t.Fatalf("the target got %d requests, want 2", n)
	}

	// The control route runs one call and answers with the status and the body (F28).
	target.mu.Lock()
	target.status = 200
	target.mu.Unlock()
	w := do(t, f, "POST", "/_fake/tool-calls", "", `{"agent_id":"`+id+`","name":"lookup_order","args":{"order":"A-101"}}`)
	if w.Code != 200 {
		t.Fatalf("POST /_fake/tool-calls = %d %s", w.Code, w.Body)
	}
	var out struct {
		Status int    `json:"status"`
		Body   string `json:"body"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Status != 200 || out.Body != `{"answer":"found"}` {
		t.Fatalf("POST /_fake/tool-calls answered %s", w.Body)
	}
	if n := target.count(); n != 3 || !strings.Contains(string(target.bodies[2]), `"order":"A-101"`) {
		t.Fatalf("the target got %d requests", n)
	}
	// The control route sends from_number as the caller number of the call object.
	if !strings.Contains(string(target.bodies[2]), `"from_number":""`) {
		t.Fatalf("a call with no from_number sent %s", target.bodies[2])
	}
	w = do(t, f, "POST", "/_fake/tool-calls", "", `{"agent_id":"`+id+`","name":"lookup_order","from_number":"`+caller+`"}`)
	if w.Code != 200 {
		t.Fatalf("POST /_fake/tool-calls with from_number = %d %s", w.Code, w.Body)
	}
	var sent struct {
		Call struct {
			FromNumber string `json:"from_number"`
		} `json:"call"`
	}
	if n := target.count(); n != 4 {
		t.Fatalf("the target got %d requests, want 4", n)
	}
	if err := json.Unmarshal(target.bodies[3], &sent); err != nil || sent.Call.FromNumber != caller {
		t.Fatalf("the tool request = %s, want from_number %s", target.bodies[3], caller)
	}
	for body, want := range map[string]int{
		`{"agent_id":"` + id + `"}`: 400,
		`not json`:                  400,
		`{"agent_id":"agent_none","name":"lookup_order"}`: 404,
		`{"agent_id":"` + id + `","name":"other_tool"}`:   404,
	} {
		if w := do(t, f, "POST", "/_fake/tool-calls", "", body); w.Code != want {
			t.Errorf("POST /_fake/tool-calls %s = %d, want %d", body, w.Code, want)
		}
	}
}

func TestToolPayload(t *testing.T) {
	t.Parallel()
	a := ToolPayload(ToolCallInput{AgentID: "agent_1", Name: "lookup_order", CallID: "call_1", Args: map[string]any{"n": 1}})
	if string(a) != `{"name":"lookup_order","call":{"call_id":"call_1","agent_id":"agent_1","direction":"inbound","from_number":"","to_number":""},"args":{"n":1}}` {
		t.Fatalf("ToolPayload = %s", a)
	}
	b, c := ToolPayload(ToolCallInput{AgentID: "agent_1", Name: "x"}), ToolPayload(ToolCallInput{AgentID: "agent_1", Name: "x"})
	if string(b) == string(c) || !strings.Contains(string(b), `"args":{}`) {
		t.Fatalf("two payloads with no call ID: %s and %s", b, c)
	}
}

func TestToolsNeedFields(t *testing.T) {
	t.Parallel()
	f := newFake()
	w := api(t, f, "POST", "/create-retell-llm", `{"general_prompt":"Be brief."}`)
	llm := field(t, w, "llm_id")
	for _, tool := range []string{
		`{"name":"a","url":"https://app.example.test/a"}`,
		`{"type":"custom","url":"https://app.example.test/a"}`,
		`{"type":"custom","name":"a"}`,
		`{"type":"","name":"a","url":"https://app.example.test/a"}`,
	} {
		body := `{"general_prompt":"Be brief.","general_tools":[` + tool + `]}`
		if w := api(t, f, "POST", "/create-retell-llm", body); w.Code != 400 {
			t.Errorf("create-retell-llm with %s = %d, want 400", tool, w.Code)
		}
		if w := api(t, f, "PATCH", "/update-retell-llm/"+llm, body); w.Code != 400 {
			t.Errorf("update-retell-llm with %s = %d, want 400", tool, w.Code)
		}
	}
	// Another tool type needs no url (F22 covers custom tools only).
	if w := api(t, f, "PATCH", "/update-retell-llm/"+llm, `{"general_tools":[{"type":"end_call","name":"end"}]}`); w.Code != 200 {
		t.Errorf("an end_call tool got %d, want 200", w.Code)
	}
	// An update with no general_tools keeps the list. An empty list removes each tool.
	id := toolAgent(t, f, "https://app.example.test/api/voice/tools/lookup_order")
	a, _ := f.Agent(id)
	if len(a.Tools) != 1 || a.Tools[0].Name != "lookup_order" || a.Tools[0].MaxRetry == nil || *a.Tools[0].MaxRetry != 0 ||
		a.Tools[0].ArgsAtRoot == nil || *a.Tools[0].ArgsAtRoot || a.Tools[0].TimeoutMS != 10000 {
		t.Fatalf("tools = %+v", a.Tools)
	}
	if w := api(t, f, "PATCH", "/update-retell-llm/"+a.LLMID, `{"general_prompt":"Be short."}`); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if a, _ := f.Agent(id); len(a.Tools) != 1 {
		t.Fatalf("an update with no general_tools changed the tools: %+v", a.Tools)
	}
	if w := api(t, f, "PATCH", "/update-retell-llm/"+a.LLMID, `{"general_tools":[]}`); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if a, _ := f.Agent(id); len(a.Tools) != 0 {
		t.Fatalf("an empty list kept the tools: %+v", a.Tools)
	}
}
