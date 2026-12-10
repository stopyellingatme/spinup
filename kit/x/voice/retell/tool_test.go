package retell_test

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/voice"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell/retellfake"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

const toolOrigin = "https://app.example.test"

func toolSpec(t *testing.T, name string) voice.ToolSpec {
	t.Helper()
	u, err := voice.ToolURL(toolOrigin, name)
	if err != nil {
		t.Fatal(err)
	}
	return voice.ToolSpec{Name: name, Description: "Call this tool to " + name + ".", URL: u}
}

func TestPutAgentTools(t *testing.T) {
	t.Parallel()
	f, p := newPair(t, retell.Env{})
	s := spec(voice.StoreContent, 30)
	lookup := toolSpec(t, "lookup_order")
	lookup.Parameters = json.RawMessage(`{"type":"object","properties":{"order":{"type":"string"}},"required":["order"]}`)
	lookup.Timeout = 30 * time.Second
	hours := toolSpec(t, "opening_hours")
	s.Tools = []voice.ToolSpec{lookup, hours}
	ref, err := p.PutAgent(t.Context(), voice.AgentRef{}, s)
	if err != nil {
		t.Fatal(err)
	}
	a, ok := f.Agent(ref.ID)
	if !ok || len(a.Tools) != 2 {
		t.Fatalf("agent = %+v", a)
	}
	for i, want := range []struct {
		spec    voice.ToolSpec
		schema  string
		timeout int
	}{
		{lookup, string(lookup.Parameters), 30000},
		{hours, `{"type":"object","properties":{}}`, 10000},
	} {
		got := a.Tools[i]
		if got.Type != "custom" || got.Name != want.spec.Name || got.Description != want.spec.Description || got.URL != want.spec.URL ||
			got.Method != http.MethodPost || got.TimeoutMS != want.timeout || got.MaxRetry == nil || *got.MaxRetry != 0 ||
			got.ArgsAtRoot == nil || *got.ArgsAtRoot {
			t.Errorf("tool %d = %+v", i, got)
		}
		if string(got.Parameters) != want.schema {
			t.Errorf("tool %d parameters = %s, want %s", i, got.Parameters, want.schema)
		}
	}

	// A put with one tool removes the other.
	s.Tools = []voice.ToolSpec{hours}
	if _, err := p.PutAgent(t.Context(), ref, s); err != nil {
		t.Fatal(err)
	}
	if a, _ := f.Agent(ref.ID); len(a.Tools) != 1 || a.Tools[0].Name != "opening_hours" {
		t.Fatalf("tools after one = %+v", a.Tools)
	}
	// A put with no tool sends an empty list.
	s.Tools = nil
	if _, err := p.PutAgent(t.Context(), ref, s); err != nil {
		t.Fatal(err)
	}
	reqs := f.Requests()
	last := decode(t, reqs[len(reqs)-2].Body)
	if list, ok := last["general_tools"].([]any); !ok || len(list) != 0 {
		t.Fatalf("update-retell-llm with no tool sent general_tools = %#v", last["general_tools"])
	}
	if a, _ := f.Agent(ref.ID); len(a.Tools) != 0 {
		t.Fatalf("tools after none = %+v", a.Tools)
	}
}

func TestPutAgentToolsRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		edit func(*voice.ToolSpec)
		twin bool
	}{
		{"no description", func(s *voice.ToolSpec) { s.Description = " " }, false},
		{"no URL", func(s *voice.ToolSpec) { s.URL = "" }, false},
		{"a URL with no host", func(s *voice.ToolSpec) { s.URL = "/api/voice/tools/lookup_order" }, false},
		{"a bad name", func(s *voice.ToolSpec) { s.Name = "Lookup-Order" }, false},
		{"a time limit below 1 second", func(s *voice.ToolSpec) { s.Timeout = 500 * time.Millisecond }, false},
		{"a negative time limit", func(s *voice.ToolSpec) { s.Timeout = -time.Second }, false},
		{"a time limit over 120 seconds", func(s *voice.ToolSpec) { s.Timeout = 121 * time.Second }, false},
		{"parameters that are not an object", func(s *voice.ToolSpec) { s.Parameters = json.RawMessage(`[1]`) }, false},
		{"two tools of one name", func(*voice.ToolSpec) {}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, p := newPair(t, retell.Env{})
			s := spec(voice.StoreContent, 30)
			tool := toolSpec(t, "lookup_order")
			c.edit(&tool)
			s.Tools = []voice.ToolSpec{tool}
			if c.twin {
				s.Tools = append(s.Tools, tool)
			}
			_, err := p.PutAgent(t.Context(), voice.AgentRef{}, s)
			wantTry(t, err)
			if n := len(f.Requests()); n != 0 {
				t.Fatalf("the adapter sent %d requests before the refusal", n)
			}
		})
	}
	// The limits 1 and 120 seconds pass.
	f, p := newPair(t, retell.Env{})
	s := spec(voice.StoreContent, 30)
	one, two := toolSpec(t, "one"), toolSpec(t, "two")
	one.Timeout, two.Timeout = time.Second, 120*time.Second
	s.Tools = []voice.ToolSpec{one, two}
	ref, err := p.PutAgent(t.Context(), voice.AgentRef{}, s)
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := f.Agent(ref.ID); a.Tools[0].TimeoutMS != 1000 || a.Tools[1].TimeoutMS != 120000 {
		t.Fatalf("tools = %+v", a.Tools)
	}
}

// TestPutAgentNoToolsSameRequests states the one difference that this change
// makes for a spec with no tool: the response engine calls hold an empty
// general_tools list (ADR 0049 section T3.2). Each other field is as before.
func TestPutAgentNoToolsSameRequests(t *testing.T) {
	t.Parallel()
	f, p := newPair(t, retell.Env{})
	s := spec(voice.StoreContent, 30)
	ref, err := p.PutAgent(t.Context(), voice.AgentRef{}, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.PutAgent(t.Context(), ref, s); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"POST /create-retell-llm":   {"begin_message", "general_prompt", "general_tools"},
		"POST /create-agent":        {"agent_name", "data_storage_retention_days", "data_storage_setting", "response_engine", "voice_id", "webhook_events", "webhook_url"},
		"PATCH /update-retell-llm/": {"begin_message", "general_prompt", "general_tools"},
		"PATCH /update-agent/":      {"agent_name", "data_storage_retention_days", "data_storage_setting", "response_engine", "voice_id", "webhook_events", "webhook_url"},
	}
	reqs := f.Requests()
	if len(reqs) != 4 {
		t.Fatalf("requests = %v", paths(f))
	}
	for _, r := range reqs {
		key := r.Method + " " + r.Path
		if i := strings.LastIndex(key, "/"); strings.HasPrefix(key, "PATCH") {
			key = key[:i+1]
		}
		body := decode(t, r.Body)
		got := slices.Sorted(maps.Keys(body))
		if !slices.Equal(got, want[key]) {
			t.Errorf("%s has the fields %v, want %v", key, got, want[key])
		}
		if list, ok := body["general_tools"]; ok {
			if l, isList := list.([]any); !isList || len(l) != 0 {
				t.Errorf("%s general_tools = %#v, want an empty list", key, list)
			}
		}
	}
}

func TestVerifyTool(t *testing.T) {
	t.Parallel()
	_, p := newPair(t, retell.Env{})
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	body := retellfake.ToolPayload(retellfake.ToolCallInput{AgentID: "agent_1", Name: "lookup_order", CallID: "call_1"})
	signed := func(b []byte, at time.Time) http.Header {
		return http.Header{retell.SignatureHeader: {retellfake.Sign(testKey, b, at)}}
	}
	if err := p.VerifyTool(webhooks.Request{Header: signed(body, now), Body: body, Now: now}); err != nil {
		t.Fatalf("a signed payload: %v", err)
	}
	// The window is 5 minutes on each side.
	for _, d := range []time.Duration{5 * time.Minute, -5 * time.Minute} {
		if err := p.VerifyTool(webhooks.Request{Header: signed(body, now.Add(d)), Body: body, Now: now}); err != nil {
			t.Fatalf("a signature %s away: %v", d, err)
		}
	}
	changed := append([]byte(nil), body...)
	changed[len(changed)-2] = ' '
	sig := retellfake.Sign(testKey, body, now)
	digest := []byte(sig)
	if digest[len(digest)-1] == '0' {
		digest[len(digest)-1] = '1'
	} else {
		digest[len(digest)-1] = '0'
	}
	for name, req := range map[string]webhooks.Request{
		"a changed byte":        {Header: signed(body, now), Body: changed, Now: now},
		"a changed digest":      {Header: http.Header{retell.SignatureHeader: {string(digest)}}, Body: body, Now: now},
		"an old timestamp":      {Header: signed(body, now.Add(-5*time.Minute-time.Millisecond)), Body: body, Now: now},
		"a future timestamp":    {Header: signed(body, now.Add(5*time.Minute+time.Millisecond)), Body: body, Now: now},
		"no header":             {Header: http.Header{}, Body: body, Now: now},
		"another form":          {Header: http.Header{retell.SignatureHeader: {"sha256=" + strings.TrimPrefix(sig, "v=")}}, Body: body, Now: now},
		"the digest first":      {Header: http.Header{retell.SignatureHeader: {"d=" + strings.SplitN(sig, ",d=", 2)[1] + "," + strings.SplitN(sig, ",", 2)[0]}}, Body: body, Now: now},
		"another key":           {Header: http.Header{retell.SignatureHeader: {retellfake.Sign("another-key", body, now)}}, Body: body, Now: now},
		"a timestamp with text": {Header: http.Header{retell.SignatureHeader: {"v=abc,d=00"}}, Body: body, Now: now},
	} {
		if err := p.VerifyTool(req); !errors.Is(err, webhooks.ErrSignature) {
			t.Errorf("%s: VerifyTool = %v, want webhooks.ErrSignature", name, err)
		}
	}
}

// TestVerifyToolUsesClock checks that a zero Request.Now uses the clock of the adapter.
func TestVerifyToolUsesClock(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	_, p := newPair(t, retell.Env{}, retell.WithClock(func() time.Time { return now }))
	body := retellfake.ToolPayload(retellfake.ToolCallInput{AgentID: "agent_1", Name: "a", CallID: "call_1"})
	h := http.Header{retell.SignatureHeader: {retellfake.Sign(testKey, body, now)}}
	if err := p.VerifyTool(webhooks.Request{Header: h, Body: body}); err != nil {
		t.Fatal(err)
	}
	old := http.Header{retell.SignatureHeader: {retellfake.Sign(testKey, body, now.Add(-time.Hour))}}
	if err := p.VerifyTool(webhooks.Request{Header: old, Body: body}); !errors.Is(err, webhooks.ErrSignature) {
		t.Fatalf("an old signature: %v", err)
	}
}

func TestParseTool(t *testing.T) {
	t.Parallel()
	_, p := newPair(t, retell.Env{})
	call, err := p.ParseTool([]byte(`{"name":"lookup_order","args":{"order":"A-100"},"extra":true,
"call":{"call_id":"call_1","agent_id":"agent_1","direction":"inbound","from_number":"+15555550123","to_number":"+15555550100",
"start_timestamp":1796904000000,"transcript":"User: Hello.","unknown_field":{"x":1}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if call.Name != "lookup_order" || string(call.Args) != `{"order":"A-100"}` || call.Call.ID != "call_1" || call.Call.AgentID != "agent_1" ||
		!call.Call.Inbound || call.Call.From != testCaller || call.Call.To != testNumber || call.Call.Transcript != "User: Hello." ||
		!call.Call.StartedAt.Equal(time.UnixMilli(1796904000000)) {
		t.Fatalf("ParseTool = %+v", call)
	}
	for _, body := range []string{
		`{"name":"lookup_order","call":{"call_id":"call_1","agent_id":"agent_1"}}`,
		`{"name":"lookup_order","args":null,"call":{"call_id":"call_1","agent_id":"agent_1"}}`,
	} {
		call, err := p.ParseTool([]byte(body))
		if err != nil || string(call.Args) != `{}` {
			t.Errorf("ParseTool(%s) = %+v, %v, want the empty object", body, call, err)
		}
	}
	for _, body := range []string{
		`{"args":{},"call":{"call_id":"call_1","agent_id":"agent_1"}}`,
		`{"name":"a","args":{},"call":{"agent_id":"agent_1"}}`,
		`{"name":"a","args":{},"call":{"call_id":"call_1"}}`,
		`{"name":"a","args":{}}`,
		`{"order":"A-100"}`,
		`{"name":"a","args":"text","call":{"call_id":"call_1","agent_id":"agent_1"}}`,
		`not json`,
		`{"name":"a","name":"b","call":{"call_id":"call_1","agent_id":"agent_1"}}`,
	} {
		_, err := p.ParseTool([]byte(body))
		if err == nil {
			t.Errorf("ParseTool(%s) gave no error", body)
			continue
		}
		wantTry(t, err)
	}
}

func TestEncodeToolResult(t *testing.T) {
	t.Parallel()
	_, p := newPair(t, retell.Env{})
	out, err := p.EncodeToolResult(map[string]any{"status": "shipped", "count": 2})
	if err != nil || string(out) != `{"count":2,"status":"shipped"}` {
		t.Fatalf("EncodeToolResult = %s, %v", out, err)
	}
	if out, err := p.EncodeToolResult(nil); err != nil || string(out) != `{}` {
		t.Fatalf("EncodeToolResult(nil) = %s, %v", out, err)
	}
	// The limit is 15000 bytes: {"t":"..."} has 8 bytes around the text.
	if _, err := p.EncodeToolResult(map[string]any{"t": strings.Repeat("a", retell.MaxToolResult-8)}); err != nil {
		t.Fatalf("a result of 15000 bytes: %v", err)
	}
	_, err = p.EncodeToolResult(map[string]any{"t": strings.Repeat("a", retell.MaxToolResult-7)})
	wantTry(t, err)
	_, err = p.EncodeToolResult(map[string]any{"c": make(chan int)})
	wantTry(t, err)
}
