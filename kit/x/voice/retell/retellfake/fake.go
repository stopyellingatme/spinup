// Package retellfake is an in-memory fake of the Retell API for tests and dev
// (ADR 0046 section 6). It holds no recorded payload. Each behavior of the fake
// has an entry in [Provenance] with its source page and the date.
package retellfake

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/voice/retell"
)

// Options configure the fake.
type Options struct {
	// Key is the API key that the fake accepts and signs with. Empty means retell.DevKey.
	Key string
	// Now is the clock. Zero means time.Now.
	Now func() time.Time
	// Client sends the events. Zero means a client with a time limit of 10 seconds.
	Client *http.Client
}

// Request is one request that the fake got.
type Request struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

// Agent is one stored agent with the fields of its response engine.
type Agent struct {
	ID            string
	LLMID         string
	Name          string
	GeneralPrompt string
	BeginMessage  string
	VoiceID       string
	WebhookURL    string
	WebhookEvents []string
	// DataStorageSetting is everything when the last agent call had no setting (F18).
	DataStorageSetting string
	// DataStorageRetentionDays is 0 when the last agent call had no days: the vendor would keep the data for ever (F18).
	DataStorageRetentionDays int
	Version                  int
	Published                bool
	// Tools holds the general_tools of the response engine of the agent (F22).
	Tools []Tool
}

// Tool is one entry of general_tools of a response engine (F22).
type Tool struct {
	Type        string
	Name        string
	Description string
	URL         string
	Parameters  json.RawMessage
	Method      string
	// TimeoutMS is 0 when the call had no timeout_ms.
	TimeoutMS int
	// MaxRetry and ArgsAtRoot are nil when the call did not send the field.
	MaxRetry   *int
	ArgsAtRoot *bool
}

func cloneTools(in []Tool) []Tool {
	if in == nil {
		return nil
	}
	out := make([]Tool, len(in))
	for i, t := range in {
		out[i] = t
		out[i].Parameters = slices.Clone(t.Parameters)
		if t.MaxRetry != nil {
			n := *t.MaxRetry
			out[i].MaxRetry = &n
		}
		if t.ArgsAtRoot != nil {
			b := *t.ArgsAtRoot
			out[i].ArgsAtRoot = &b
		}
	}
	return out
}

// CallInput describes a synthetic call.
type CallInput struct {
	AgentID    string
	From       string
	To         string
	Transcript string
	Summary    string
	Duration   time.Duration
	// Start is the start time of the call. Zero means the clock of the fake in Call, and time.Now in Payload.
	Start time.Time
}

type llm struct {
	id, prompt, begin string
	tools             []Tool
}

type failure struct {
	path   string
	status int
}

// Fake is a concurrent, in-memory Retell API and event sender.
type Fake struct {
	mu       sync.Mutex
	o        Options
	counters map[string]int
	llms     map[string]*llm
	agents   map[string]*Agent
	numbers  map[string]*phoneNumber
	requests []Request
	failures []failure
	// storage holds one problem for each agent call with a missing storage field.
	storage []string
}

// New returns a fake with no listener.
func New(o Options) *Fake {
	if o.Key == "" {
		o.Key = retell.DevKey
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Client == nil {
		o.Client = &http.Client{Timeout: 10 * time.Second}
	}
	return &Fake{o: o, counters: map[string]int{}, llms: map[string]*llm{}, agents: map[string]*Agent{}, numbers: map[string]*phoneNumber{}}
}

// route is one route of the fake. Each one has an entry in Provenance.
type route struct {
	method, pattern string
	control         bool
	serve           func(f *Fake, w http.ResponseWriter, r *http.Request, body []byte)
}

var routes = []route{
	{http.MethodPost, "/create-retell-llm", false, (*Fake).createLLM},
	{http.MethodPatch, "/update-retell-llm/{llm_id}", false, (*Fake).updateLLM},
	{http.MethodDelete, "/delete-retell-llm/{llm_id}", false, (*Fake).deleteLLM},
	{http.MethodDelete, "/delete-agent/{agent_id}", false, (*Fake).deleteAgent},
	{http.MethodPost, "/create-agent", false, (*Fake).createAgent},
	{http.MethodPatch, "/update-agent/{agent_id}", false, (*Fake).updateAgent},
	{http.MethodPatch, "/update-phone-number/{phone_number}", false, (*Fake).updateNumber},
	{http.MethodPost, "/import-phone-number", false, (*Fake).importNumber},
	{http.MethodGet, "/get-phone-number/{number}", false, (*Fake).getNumber},
	{http.MethodDelete, "/delete-phone-number/{number}", false, (*Fake).deleteNumber},
	{http.MethodPost, "/_fake/numbers", true, (*Fake).controlNumber},
	{http.MethodPost, "/_fake/calls", true, (*Fake).controlCall},
	{http.MethodPost, "/_fake/tool-calls", true, (*Fake).controlToolCall},
}

// routeNames returns "METHOD pattern" for each route.
func routeNames() []string {
	out := make([]string, 0, len(routes))
	for _, r := range routes {
		out = append(out, r.method+" "+r.pattern)
	}
	return out
}

// Handler serves the API of the vendor and the control routes.
func (f *Fake) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range routes {
		mux.HandleFunc(rt.method+" "+rt.pattern, func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			if err != nil {
				writeError(w, http.StatusBadRequest, "the body could not be read")
				return
			}
			if !f.admit(w, r, body, rt.control) {
				return
			}
			rt.serve(f, w, r, body)
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if f.admit(w, r, body, false) {
			writeError(w, http.StatusNotFound, "the fake has no such route")
		}
	})
	return mux
}

// admit records the request, checks the key of an API route (F1, F2), and
// answers a failure of FailNext. It reports whether the route runs.
func (f *Fake) admit(w http.ResponseWriter, r *http.Request, body []byte, control bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, Request{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: slices.Clone(body)})
	if !control && !hmac.Equal([]byte(r.Header.Get("Authorization")), []byte("Bearer "+f.o.Key)) {
		writeError(w, http.StatusUnauthorized, "the API key is missing or not valid")
		return false
	}
	for i, fail := range f.failures {
		if fail.path == r.URL.Path {
			f.failures = append(f.failures[:i], f.failures[i+1:]...)
			writeError(w, fail.status, "an injected failure")
			return false
		}
	}
	return true
}

type transport struct{ h http.Handler }

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer r.Body.Close()
	} else {
		// A client request with no body has a nil Body. A handler expects http.NoBody, as on a server.
		r = r.Clone(r.Context())
		r.Body = http.NoBody
	}
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, r)
	res := rec.Result()
	res.Request = r
	return res, nil
}

// Transport returns a transport that serves each request from the fake with no socket.
func (f *Fake) Transport() http.RoundTripper { return transport{f.Handler()} }

// Requests returns each request that the fake got: the method, the path, the header, and the body.
func (f *Fake) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Request, len(f.requests))
	for i, r := range f.requests {
		out[i] = Request{Method: r.Method, Path: r.Path, Header: r.Header.Clone(), Body: slices.Clone(r.Body)}
	}
	return out
}

// FailNext makes the next request on path answer with status.
func (f *Fake) FailNext(path string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures = append(f.failures, failure{path, status})
}

// Agent returns the stored agent with its prompt, greeting, voice, events URL, event list, storage setting, and retention days.
// A retention of 0 means that the vendor would keep the data for ever.
func (f *Fake) Agent(id string) (Agent, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.agents[id]
	if !ok {
		return Agent{}, false
	}
	return f.view(a), true
}

func (f *Fake) view(a *Agent) Agent {
	out := *a
	out.WebhookEvents = slices.Clone(a.WebhookEvents)
	if l := f.llms[a.LLMID]; l != nil {
		out.GeneralPrompt, out.BeginMessage, out.Tools = l.prompt, l.begin, cloneTools(l.tools)
	}
	return out
}

// AddNumber makes a phone number that BindNumber can use. The number has the
// type retell-twilio: a number that the vendor sold (F37).
func (f *Fake) AddNumber(number string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.numbers[number]; !ok {
		f.numbers[number] = &phoneNumber{typ: typeSold}
	}
}

// Number returns the agent ID that the number is bound to. It works for a
// number of AddNumber and for an imported number.
func (f *Fake) Number(number string) (agentID string, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.numbers[number]
	if n == nil {
		return "", false
	}
	return n.agent, n.agent != ""
}

// Imported returns the termination address and the user name of an imported number.
// hasPassword says whether the import sent a password. The fake does not return the password.
func (f *Fake) Imported(number string) (terminationURI, username string, hasPassword, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.numbers[number]
	if n == nil || n.typ != typeImported {
		return "", "", false, false
	}
	return n.termination, n.username, n.hasPassword, true
}

// CheckStorage returns an error that names the first create or update call of an agent
// with no data_storage_setting or no data_storage_retention_days. It returns nil when each call had both.
func (f *Fake) CheckStorage() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.storage) == 0 {
		return nil
	}
	return fmt.Errorf("retellfake: %s, so the vendor would keep each transcript, recording, and log, or keep them for ever\nTry: send data_storage_setting and data_storage_retention_days with each create-agent and update-agent call", f.storage[0])
}

// Publish marks the current version of an agent as published.
func (f *Fake) Publish(agentID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.agents[agentID]
	if !ok {
		return fmt.Errorf("retellfake: publish the agent %q: the fake does not know the agent\nTry: make the agent first", agentID)
	}
	a.Published = true
	return nil
}

func (f *Fake) id(prefix string) string {
	f.counters[prefix]++
	return prefix + strconv.Itoa(f.counters[prefix])
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	data, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// writeError answers with status. The body of an error is a guess (F2).
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error_message": message})
}

func decode(body []byte, dst any) error {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	return json.Unmarshal(body, dst)
}

// toolFields is one entry of general_tools (F22).
type toolFields struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	URL         string          `json:"url"`
	Parameters  json.RawMessage `json:"parameters"`
	Method      string          `json:"method"`
	TimeoutMS   int             `json:"timeout_ms"`
	MaxRetry    *int            `json:"max_retry"`
	ArgsAtRoot  *bool           `json:"args_at_root"`
}

// readTools reads general_tools (F22, F23). A custom tool needs type, name,
// and url. Each entry needs a type. It returns a refusal text for a missing field.
func readTools(in []toolFields) ([]Tool, string) {
	out := make([]Tool, 0, len(in))
	for i, t := range in {
		if t.Type == "" {
			return nil, fmt.Sprintf("general_tools[%d] has no type", i)
		}
		if t.Type == "custom" && (t.Name == "" || t.URL == "") {
			return nil, fmt.Sprintf("general_tools[%d] is a custom tool with no name or no url", i)
		}
		out = append(out, Tool{Type: t.Type, Name: t.Name, Description: t.Description, URL: t.URL,
			Parameters: slices.Clone(t.Parameters), Method: t.Method, TimeoutMS: t.TimeoutMS, MaxRetry: t.MaxRetry, ArgsAtRoot: t.ArgsAtRoot})
	}
	return out, ""
}

// F3, F22, F23.
func (f *Fake) createLLM(w http.ResponseWriter, _ *http.Request, body []byte) {
	var in struct {
		GeneralPrompt string       `json:"general_prompt"`
		BeginMessage  string       `json:"begin_message"`
		GeneralTools  []toolFields `json:"general_tools"`
	}
	if err := decode(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, "the body is not valid JSON")
		return
	}
	tools, refused := readTools(in.GeneralTools)
	if refused != "" {
		writeError(w, http.StatusBadRequest, refused)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	l := &llm{id: f.id("llm_"), prompt: in.GeneralPrompt, begin: in.BeginMessage, tools: tools}
	f.llms[l.id] = l
	writeJSON(w, http.StatusCreated, map[string]any{"llm_id": l.id, "general_prompt": l.prompt, "begin_message": l.begin, "version": 0})
}

// F4, F9, F22, F23.
func (f *Fake) updateLLM(w http.ResponseWriter, r *http.Request, body []byte) {
	var in struct {
		GeneralPrompt *string       `json:"general_prompt"`
		BeginMessage  *string       `json:"begin_message"`
		GeneralTools  *[]toolFields `json:"general_tools"`
	}
	if err := decode(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, "the body is not valid JSON")
		return
	}
	var tools []Tool
	if in.GeneralTools != nil {
		var refused string
		if tools, refused = readTools(*in.GeneralTools); refused != "" {
			writeError(w, http.StatusBadRequest, refused)
			return
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.llms[r.PathValue("llm_id")]
	if l == nil {
		writeError(w, http.StatusNotFound, "the response engine does not exist")
		return
	}
	if in.GeneralPrompt != nil {
		l.prompt = *in.GeneralPrompt
	}
	if in.BeginMessage != nil {
		l.begin = *in.BeginMessage
	}
	if in.GeneralTools != nil {
		l.tools = tools
	}
	writeJSON(w, http.StatusOK, map[string]any{"llm_id": l.id, "general_prompt": l.prompt, "begin_message": l.begin})
}

// agentFields are the agent fields of F5 and F7.
type agentFields struct {
	ResponseEngine *struct {
		Type  string `json:"type"`
		LLMID string `json:"llm_id"`
	} `json:"response_engine"`
	VoiceID       *string         `json:"voice_id"`
	AgentName     *string         `json:"agent_name"`
	WebhookURL    *string         `json:"webhook_url"`
	WebhookEvents []string        `json:"webhook_events"`
	Setting       json.RawMessage `json:"data_storage_setting"`
	Days          json.RawMessage `json:"data_storage_retention_days"`
}

var settings = []string{"everything", "everything_except_pii", "basic_attributes_only"}

// storage reads the two storage fields (F5, F18, F19). A missing field or null
// gives the default of the vendor and a problem for CheckStorage.
func storage(in agentFields, call string) (setting string, days int, problem, refused string) {
	var missing []string
	setting = "everything"
	if len(in.Setting) == 0 || string(in.Setting) == "null" {
		missing = append(missing, "data_storage_setting")
	} else if err := json.Unmarshal(in.Setting, &setting); err != nil || !slices.Contains(settings, setting) {
		return "", 0, "", "data_storage_setting must be one of " + strings.Join(settings, ", ")
	}
	if len(in.Days) == 0 || string(in.Days) == "null" {
		missing = append(missing, "data_storage_retention_days")
	} else if err := json.Unmarshal(in.Days, &days); err != nil || days < 1 || days > retell.MaxRetentionDays {
		return "", 0, "", "data_storage_retention_days must be an integer from 1 to 730"
	}
	if len(missing) > 0 {
		problem = "the call " + call + " had no " + strings.Join(missing, " and no ")
	}
	return setting, days, problem, ""
}

// F5, F6, F18, F19.
func (f *Fake) createAgent(w http.ResponseWriter, r *http.Request, body []byte) {
	var in agentFields
	if err := decode(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, "the body is not valid JSON")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if in.ResponseEngine == nil || f.llms[in.ResponseEngine.LLMID] == nil {
		writeError(w, http.StatusBadRequest, "response_engine is required and must name a response engine")
		return
	}
	if in.VoiceID == nil || *in.VoiceID == "" {
		writeError(w, http.StatusBadRequest, "voice_id is required")
		return
	}
	call := r.Method + " " + r.URL.Path
	setting, days, problem, refused := storage(in, call)
	if refused != "" {
		writeError(w, http.StatusBadRequest, refused)
		return
	}
	a := &Agent{ID: f.id("agent_"), LLMID: in.ResponseEngine.LLMID, VoiceID: *in.VoiceID, WebhookEvents: defaultEvents()}
	apply(a, in)
	a.DataStorageSetting, a.DataStorageRetentionDays = setting, days
	f.agents[a.ID] = a
	if problem != "" {
		f.storage = append(f.storage, problem)
	}
	writeJSON(w, http.StatusCreated, agentJSON(a))
}

// F7, F8, F9, F18, F19.
func (f *Fake) updateAgent(w http.ResponseWriter, r *http.Request, body []byte) {
	var in agentFields
	if err := decode(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, "the body is not valid JSON")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	a := f.agents[r.PathValue("agent_id")]
	if a == nil {
		writeError(w, http.StatusNotFound, "the agent does not exist")
		return
	}
	if a.Published {
		writeError(w, http.StatusBadRequest, "a published version cannot be edited")
		return
	}
	if in.ResponseEngine != nil && f.llms[in.ResponseEngine.LLMID] == nil {
		writeError(w, http.StatusBadRequest, "response_engine must name a response engine")
		return
	}
	if in.VoiceID != nil && *in.VoiceID == "" {
		writeError(w, http.StatusBadRequest, "voice_id must not be empty")
		return
	}
	setting, days, problem, refused := storage(in, r.Method+" "+r.URL.Path)
	if refused != "" {
		writeError(w, http.StatusBadRequest, refused)
		return
	}
	if in.ResponseEngine != nil {
		a.LLMID = in.ResponseEngine.LLMID
	}
	if in.VoiceID != nil {
		a.VoiceID = *in.VoiceID
	}
	apply(a, in)
	a.DataStorageSetting, a.DataStorageRetentionDays = setting, days
	if problem != "" {
		f.storage = append(f.storage, problem)
	}
	writeJSON(w, http.StatusOK, agentJSON(a))
}

func apply(a *Agent, in agentFields) {
	if in.AgentName != nil {
		a.Name = *in.AgentName
	}
	if in.WebhookURL != nil {
		a.WebhookURL = *in.WebhookURL
	}
	if in.WebhookEvents != nil {
		a.WebhookEvents = slices.Clone(in.WebhookEvents)
	}
}

// defaultEvents is the event list of an agent with no list (F12).
func defaultEvents() []string { return []string{"call_started", "call_ended", "call_analyzed"} }

func agentJSON(a *Agent) map[string]any {
	return map[string]any{
		"agent_id": a.ID, "version": a.Version, "is_published": a.Published, "agent_name": a.Name, "voice_id": a.VoiceID,
		"response_engine": map[string]any{"type": "retell-llm", "llm_id": a.LLMID},
		"webhook_url":     a.WebhookURL, "webhook_events": a.WebhookEvents,
		"data_storage_setting": a.DataStorageSetting, "data_storage_retention_days": a.DataStorageRetentionDays,
	}
}

// F9, F10.
func (f *Fake) updateNumber(w http.ResponseWriter, r *http.Request, body []byte) {
	var in struct {
		InboundAgents []struct {
			AgentID string  `json:"agent_id"`
			Weight  float64 `json:"weight"`
		} `json:"inbound_agents"`
	}
	if err := decode(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, "the body is not valid JSON")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	number := r.PathValue("phone_number")
	n := f.numbers[number]
	if n == nil {
		writeError(w, http.StatusNotFound, "the phone number does not exist")
		return
	}
	if in.InboundAgents == nil {
		writeJSON(w, http.StatusOK, map[string]any{"phone_number": number})
		return
	}
	sum := 0.0
	for _, e := range in.InboundAgents {
		if e.AgentID == "" || e.Weight <= 0 || e.Weight > 1 {
			writeError(w, http.StatusBadRequest, "each entry of inbound_agents needs an agent_id and a weight above 0 and at most 1")
			return
		}
		sum += e.Weight
	}
	if math.Abs(sum-1) > 1e-9 {
		writeError(w, http.StatusBadRequest, "the weights of inbound_agents must add up to 1")
		return
	}
	agent := ""
	if len(in.InboundAgents) > 0 {
		agent = in.InboundAgents[0].AgentID
	}
	n.agent = agent
	writeJSON(w, http.StatusOK, map[string]any{"phone_number": number, "inbound_agents": in.InboundAgents})
}

// F20.
func (f *Fake) controlNumber(w http.ResponseWriter, _ *http.Request, body []byte) {
	var in struct {
		Number string `json:"number"`
	}
	if err := json.Unmarshal(body, &in); err != nil || !strings.HasPrefix(in.Number, "+") || len(in.Number) < 2 {
		writeError(w, http.StatusBadRequest, `the body must be {"number": "+15555550100"}, with a number in E.164 form`)
		return
	}
	f.AddNumber(in.Number)
	writeJSON(w, http.StatusCreated, map[string]string{"number": in.Number})
}

// F21.
func (f *Fake) controlCall(w http.ResponseWriter, r *http.Request, body []byte) {
	var in struct {
		AgentID    string `json:"agent_id"`
		From       string `json:"from"`
		To         string `json:"to"`
		Transcript string `json:"transcript"`
		Summary    string `json:"summary"`
		DurationMS int64  `json:"duration_ms"`
	}
	if err := json.Unmarshal(body, &in); err != nil || in.AgentID == "" {
		writeError(w, http.StatusBadRequest, "the body must be JSON with agent_id, and can hold from, to, transcript, summary, and duration_ms")
		return
	}
	if _, ok := f.Agent(in.AgentID); !ok {
		writeError(w, http.StatusNotFound, "the agent does not exist")
		return
	}
	id, err := f.Call(r.Context(), CallInput{AgentID: in.AgentID, From: in.From, To: in.To, Transcript: in.Transcript,
		Summary: in.Summary, Duration: time.Duration(in.DurationMS) * time.Millisecond})
	var refused *metadataError
	if errors.As(err, &refused) {
		writeError(w, http.StatusBadRequest, refused.Error())
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"call_id": id, "error_message": "an event was not delivered"})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"call_id": id})
}

// metadataOnly is the storage setting of an agent that keeps only the basic facts of a call.
const metadataOnly = "basic_attributes_only"

// metadataError is the refusal of a call of an agent with basic_attributes_only
// (ADR 0046 section 6.6). Which fields an event of such an agent holds is not
// verified, so the fake does not simulate its events (F21).
type metadataError struct{ agentID string }

func (e *metadataError) Error() string {
	return fmt.Sprintf("retellfake: run a call: the agent %s has the storage setting %s. The event content of such an agent is not verified at the vendor, so the fake sends no events for it (ADR 0046 section 6.6)\n"+
		"Try: put the agent with the storage mode with content (voice.StoreContent, data_storage_setting everything) to run calls in the fake", e.agentID, metadataOnly)
}

// sends is the number of tries of one event: the first send and 3 more (F16).
const sends = 4

// Call runs one synthetic call: it sends call_started, call_ended, and call_analyzed to the events URL of the agent.
// It sends only the events in the event list of the agent. It sends an event again after an answer outside 2xx
// or a network error, at most 3 more times, with no wait. After the last failed try it goes on with the next event,
// and at the end it returns an error that names each event that it could not deliver.
func (f *Fake) Call(ctx context.Context, c CallInput) (callID string, err error) {
	f.mu.Lock()
	a, ok := f.agents[c.AgentID]
	var target string
	var events []string
	if ok {
		target, events = a.WebhookURL, slices.Clone(a.WebhookEvents)
		callID = f.id("call_")
	}
	f.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("retellfake: run a call: the fake does not know the agent %q\nTry: put the agent first, and pass its ID in CallInput.AgentID", c.AgentID)
	}
	if a.DataStorageSetting == metadataOnly {
		return "", &metadataError{agentID: c.AgentID}
	}
	if target == "" {
		return callID, fmt.Errorf("retellfake: run the call %s: the agent %s has no webhook_url\nTry: put the agent with an events URL", callID, c.AgentID)
	}
	if c.Start.IsZero() {
		c.Start = f.o.Now()
	}
	var failed []string
	for _, event := range []string{"call_started", "call_ended", "call_analyzed"} {
		if !slices.Contains(events, event) {
			continue
		}
		if !f.deliver(ctx, target, Payload(event, c, callID)) {
			failed = append(failed, event)
		}
	}
	if len(failed) > 0 {
		return callID, fmt.Errorf("retellfake: run the call %s: the events URL did not take %s after %d tries\nTry: check that the app runs and answers 2xx at %s", callID, strings.Join(failed, ", "), sends, target)
	}
	return callID, nil
}

func (f *Fake) deliver(ctx context.Context, target string, body []byte) bool {
	for range sends {
		if ctx.Err() != nil {
			return false
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
		if err != nil {
			return false
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(retell.SignatureHeader, Sign(f.o.Key, body, f.o.Now()))
		res, err := f.o.Client.Do(req)
		if err != nil {
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		_ = res.Body.Close()
		if res.StatusCode >= 200 && res.StatusCode < 300 {
			return true
		}
	}
	return false
}

// Sign returns the header value for body at the time at (F15).
func Sign(key string, body []byte, at time.Time) string {
	ts := strconv.FormatInt(at.UnixMilli(), 10)
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(body)
	mac.Write([]byte(ts))
	return "v=" + ts + ",d=" + hex.EncodeToString(mac.Sum(nil))
}

type payloadCall struct {
	CallID         string        `json:"call_id"`
	AgentID        string        `json:"agent_id"`
	CallStatus     string        `json:"call_status"`
	Direction      string        `json:"direction"`
	FromNumber     string        `json:"from_number"`
	ToNumber       string        `json:"to_number"`
	StartTimestamp int64         `json:"start_timestamp"`
	EndTimestamp   *int64        `json:"end_timestamp,omitempty"`
	DurationMS     *int64        `json:"duration_ms,omitempty"`
	Transcript     *string       `json:"transcript,omitempty"`
	CallAnalysis   *callAnalysis `json:"call_analysis,omitempty"`
}

type callAnalysis struct {
	CallSummary string `json:"call_summary"`
}

// Payload returns the body of one event for a call. A test posts it straight to a handler.
// call_started holds no end time and no transcript. call_ended adds the end, the duration, and the
// transcript. call_analyzed also holds the summary (F11, F13, F14).
func Payload(event string, c CallInput, callID string) []byte {
	start := c.Start
	if start.IsZero() {
		start = time.Now()
	}
	p := payloadCall{CallID: callID, AgentID: c.AgentID, CallStatus: "ongoing", Direction: "inbound",
		FromNumber: c.From, ToNumber: c.To, StartTimestamp: start.UnixMilli()}
	if event != "call_started" {
		end, ms, text := start.Add(c.Duration).UnixMilli(), c.Duration.Milliseconds(), c.Transcript
		p.CallStatus, p.EndTimestamp, p.DurationMS, p.Transcript = "ended", &end, &ms, &text
	}
	if event == "call_analyzed" {
		p.CallAnalysis = &callAnalysis{CallSummary: c.Summary}
	}
	data, _ := json.Marshal(struct {
		Event string      `json:"event"`
		Call  payloadCall `json:"call"`
	}{event, p})
	return data
}

func (f *Fake) deleteAgent(w http.ResponseWriter, r *http.Request, _ []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := r.PathValue("agent_id")
	if f.agents[id] == nil {
		writeError(w, http.StatusNotFound, "the agent does not exist")
		return
	}
	delete(f.agents, id)
	w.WriteHeader(http.StatusNoContent)
}

func (f *Fake) deleteLLM(w http.ResponseWriter, r *http.Request, _ []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := r.PathValue("llm_id")
	if f.llms[id] == nil {
		writeError(w, http.StatusNotFound, "the response engine does not exist")
		return
	}
	delete(f.llms, id)
	w.WriteHeader(http.StatusNoContent)
}
