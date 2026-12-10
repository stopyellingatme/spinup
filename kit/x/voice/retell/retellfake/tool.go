package retellfake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/voice/retell"
)

// ToolCallInput describes one synthetic tool call.
type ToolCallInput struct {
	AgentID string
	Name    string
	Args    map[string]any
	// CallID is the call ID. Empty means a new ID.
	CallID string
	// FromNumber is the from_number field of the call. Empty means no number.
	FromNumber string
}

// defaultToolTimeout is the wait of a tool with no timeout_ms: the default of the vendor page.
const defaultToolTimeout = 120 * time.Second

// errToolTarget marks a tool call that the fake cannot send: an unknown agent or tool.
var errToolTarget = errors.New("retellfake: no such tool")

// ToolCall signs one tool request and posts it to the URL of the tool of the
// agent. It returns the status and the body of the answer (F24 to F27). It
// sends the request one time, also after an answer outside 2xx, because the
// adapter sends max_retry 0 (F26). It waits timeout_ms of the tool, or 120
// seconds with no timeout_ms.
func (f *Fake) ToolCall(ctx context.Context, in ToolCallInput) (status int, body []byte, err error) {
	f.mu.Lock()
	a, ok := f.agents[in.AgentID]
	var tool *Tool
	if ok {
		if l := f.llms[a.LLMID]; l != nil {
			for i := range l.tools {
				if l.tools[i].Type == "custom" && l.tools[i].Name == in.Name {
					t := cloneTools(l.tools[i : i+1])[0]
					tool = &t
				}
			}
		}
		if in.CallID == "" {
			in.CallID = f.id("call_")
		}
	}
	f.mu.Unlock()
	if !ok {
		return 0, nil, fmt.Errorf("%w: run a tool call: the fake does not know the agent %q\nTry: put the agent first, and pass its ID in ToolCallInput.AgentID", errToolTarget, in.AgentID)
	}
	if tool == nil {
		return 0, nil, fmt.Errorf("%w: run a tool call: the agent %s has no custom tool %q\nTry: put the agent with the tool in AgentSpec.Tools", errToolTarget, in.AgentID, in.Name)
	}
	payload := ToolPayload(in)
	if tool.ArgsAtRoot != nil && *tool.ArgsAtRoot {
		payload = argsJSON(in.Args)
	}
	method := tool.Method
	if method == "" {
		method = http.MethodPost
	}
	wait := defaultToolTimeout
	if tool.TimeoutMS > 0 {
		wait = time.Duration(tool.TimeoutMS) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, tool.URL, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, fmt.Errorf("retellfake: run a tool call: the URL of the tool %q is not valid\nTry: put the agent with a tool URL from voice.ToolURL", in.Name)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(retell.SignatureHeader, Sign(f.o.Key, payload, f.o.Now()))
	res, err := f.o.Client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("retellfake: run a tool call: the tool URL %s did not answer: %w\nTry: check that the app runs and serves the tool route", tool.URL, err)
	}
	defer res.Body.Close()
	body, err = io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return res.StatusCode, body, fmt.Errorf("retellfake: run a tool call: read the answer: %w\nTry: check the server logs of the app", err)
	}
	return res.StatusCode, body, nil
}

// payloadSeq numbers the call IDs of ToolPayload with no CallID.
var payloadSeq atomic.Int64

// ToolPayload returns the body of one tool request: name, call, and args (F24,
// F27). A test posts it straight to a handler. With no CallID it uses a new ID.
// With no Args it sends the empty object.
func ToolPayload(in ToolCallInput) []byte {
	callID := in.CallID
	if callID == "" {
		callID = "call_payload_" + strconv.FormatInt(payloadSeq.Add(1), 10)
	}
	data, _ := json.Marshal(struct {
		Name string          `json:"name"`
		Call toolCall        `json:"call"`
		Args json.RawMessage `json:"args"`
	}{in.Name, toolCall{CallID: callID, AgentID: in.AgentID, Direction: "inbound", FromNumber: in.FromNumber}, argsJSON(in.Args)})
	return data
}

// toolCall is the call object of a tool request (F27).
type toolCall struct {
	CallID     string `json:"call_id"`
	AgentID    string `json:"agent_id"`
	Direction  string `json:"direction"`
	FromNumber string `json:"from_number"`
	ToNumber   string `json:"to_number"`
}

func argsJSON(args map[string]any) json.RawMessage {
	if args == nil {
		return json.RawMessage(`{}`)
	}
	data, err := json.Marshal(args)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return data
}

// F28.
func (f *Fake) controlToolCall(w http.ResponseWriter, r *http.Request, body []byte) {
	var in struct {
		AgentID string         `json:"agent_id"`
		Name    string         `json:"name"`
		Args    map[string]any `json:"args"`
		CallID  string         `json:"call_id"`
		// FromNumber is the signed caller number of the tool request.
		FromNumber string `json:"from_number"`
	}
	if err := json.Unmarshal(body, &in); err != nil || in.AgentID == "" || in.Name == "" {
		writeError(w, http.StatusBadRequest, "the body must be JSON with agent_id and name, and can hold args, call_id, and from_number")
		return
	}
	status, out, err := f.ToolCall(r.Context(), ToolCallInput{AgentID: in.AgentID, Name: in.Name, Args: in.Args, CallID: in.CallID, FromNumber: in.FromNumber})
	if errors.Is(err, errToolTarget) {
		writeError(w, http.StatusNotFound, "the agent or the tool does not exist")
		return
	}
	if err != nil && status == 0 {
		writeError(w, http.StatusBadGateway, "the tool URL did not answer")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": status, "body": string(out)})
}
