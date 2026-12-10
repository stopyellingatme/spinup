package retell

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/voice"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

var _ voice.ToolCaller = (*Provider)(nil)

// MaxToolResult is the largest body of a tool result in bytes. The vendor page
// states a limit of 15000 characters, and a limit in bytes is the stricter one.
const MaxToolResult = 15000

// The limits of ToolSpec.Timeout (ADR 0049 section T1).
const (
	minToolTimeout = time.Second
	maxToolTimeout = 120 * time.Second
)

// emptySchema is the parameters of a tool with no argument: an object schema with no property.
var emptySchema = json.RawMessage(`{"type":"object","properties":{}}`)

var toolNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// customTool is one entry of general_tools (ADR 0049 section T3.2). No field
// has omitempty: the adapter always sends max_retry and args_at_root (T3.3).
type customTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	URL         string          `json:"url"`
	Parameters  json.RawMessage `json:"parameters"`
	Method      string          `json:"method"`
	TimeoutMS   int64           `json:"timeout_ms"`
	MaxRetry    int             `json:"max_retry"`
	ArgsAtRoot  bool            `json:"args_at_root"`
}

// tools checks the tools of a spec and returns the general_tools list. With no
// tool it returns an empty list, not nil, so the vendor removes each old tool.
func tools(specs []voice.ToolSpec) ([]customTool, error) {
	refuse := func(why, try string) ([]customTool, error) {
		return nil, fmt.Errorf("retell: put the agent: %s\nTry: %s", why, try)
	}
	out := make([]customTool, 0, len(specs))
	seen := make(map[string]bool, len(specs))
	for i, s := range specs {
		switch {
		case !toolNamePattern.MatchString(s.Name):
			return refuse(fmt.Sprintf("AgentSpec.Tools[%d].Name %q does not match ^[a-z][a-z0-9_]{0,63}$", i, s.Name),
				"use a name with a lowercase letter first, then lowercase letters, digits, or underscores")
		case seen[s.Name]:
			return refuse(fmt.Sprintf("two tools have the name %q", s.Name), "give each tool of an agent its own name")
		case strings.TrimSpace(s.Description) == "":
			return refuse(fmt.Sprintf("the tool %q has no description", s.Name), "write in ToolSpec.Description when the agent calls the tool")
		case strings.TrimSpace(s.URL) == "":
			return refuse(fmt.Sprintf("the tool %q has no URL", s.Name), "set ToolSpec.URL with voice.ToolURL")
		case s.Timeout != 0 && (s.Timeout < minToolTimeout || s.Timeout > maxToolTimeout):
			return refuse(fmt.Sprintf("the tool %q has the time limit %s, outside 1 to 120 seconds", s.Name, s.Timeout),
				"set ToolSpec.Timeout from 1 to 120 seconds, or leave it zero for 10 seconds")
		}
		if u, err := url.Parse(s.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return refuse(fmt.Sprintf("the tool %q has the URL %q, which is not an http or https address", s.Name, s.URL), "set ToolSpec.URL with voice.ToolURL")
		}
		params := emptySchema
		if len(bytes.TrimSpace(s.Parameters)) > 0 {
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(s.Parameters, &obj); err != nil || obj == nil {
				return refuse(fmt.Sprintf("the parameters of the tool %q are not a JSON object", s.Name),
					`write a JSON Schema object in ToolSpec.Parameters, for example {"type":"object","properties":{}}`)
			}
			params = s.Parameters
		}
		timeout := s.Timeout
		if timeout == 0 {
			timeout = voice.DefaultToolTimeout
		}
		seen[s.Name] = true
		out = append(out, customTool{Type: "custom", Name: s.Name, Description: s.Description, URL: s.URL,
			Parameters: params, Method: "POST", TimeoutMS: timeout.Milliseconds(), MaxRetry: 0, ArgsAtRoot: false})
	}
	return out, nil
}

// VerifyTool checks the header X-Retell-Signature of a tool request with the
// check of an event (ADR 0049 section T3.4). It returns webhooks.ErrSignature
// when the check fails. The form of the header value of a tool call is not
// verified at the vendor (Provenance entry F25).
func (p *Provider) VerifyTool(req webhooks.Request) error { return verify(p.key, p.now, req) }

type toolBody struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
	Call callBody        `json:"call"`
}

// ParseTool reads a verified tool request (ADR 0049 section T3.5). It reads
// name, args, and the call object with the field map of an event. It accepts an
// unknown field. A body with no args gives the empty object.
func (p *Provider) ParseTool(body []byte) (voice.ToolCall, error) {
	var in toolBody
	if err := webhooks.DecodeJSON(body, &in); err != nil {
		return voice.ToolCall{}, fmt.Errorf("retell: read the tool call: %w", err)
	}
	switch {
	case in.Name == "":
		return voice.ToolCall{}, errors.New("retell: read the tool call: the body has no name\nTry: check that the tool has args_at_root false, so that the body holds name, call, and args")
	case in.Call.CallID == "":
		return voice.ToolCall{}, errors.New("retell: read the tool call: the body has no call.call_id\nTry: check that the tool has args_at_root false, so that the body holds the call object")
	case in.Call.AgentID == "":
		return voice.ToolCall{}, errors.New("retell: read the tool call: the body has no call.agent_id\nTry: check that the tool has args_at_root false, so that the body holds the call object")
	}
	args := json.RawMessage(bytes.TrimSpace(in.Args))
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage(`{}`)
	} else if args[0] != '{' {
		return voice.ToolCall{}, errors.New("retell: read the tool call: args is not a JSON object\nTry: check the parameters schema of the tool, which must be an object schema")
	}
	return voice.ToolCall{Name: in.Name, Args: args, Call: in.Call.neutral()}, nil
}

// EncodeToolResult marshals result to one JSON object (ADR 0049 section
// T3.6). A nil map gives {}. It fails for a body over MaxToolResult bytes.
func (p *Provider) EncodeToolResult(result map[string]any) ([]byte, error) {
	if result == nil {
		return []byte(`{}`), nil
	}
	out, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("retell: encode the tool result: the result is not valid JSON (%T)\nTry: return only strings, numbers, booleans, lists, and maps in the result", err)
	}
	if len(out) > MaxToolResult {
		return nil, fmt.Errorf("retell: encode the tool result: the result has %d bytes, over the limit of %d bytes of the vendor\nTry: return a shorter result", len(out), MaxToolResult)
	}
	return out, nil
}
