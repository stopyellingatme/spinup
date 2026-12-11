package voice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/app"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// ToolSpec describes one function that the agent can call during a call (ADR 0049 section T1).
type ToolSpec struct {
	// Name matches ^[a-z][a-z0-9_]{0,63}$. It is unique in one agent.
	Name string
	// Description tells the agent when to call the tool. Required.
	Description string
	// Parameters is a JSON Schema object for the arguments. Empty means a tool with no argument.
	Parameters json.RawMessage
	// URL is the address that the vendor calls. Required. Build it with ToolURL.
	URL string
	// Timeout is how long the vendor waits for the answer. Zero means 10 seconds. The range is 1 to 120 seconds.
	Timeout time.Duration
}

// ToolCall is one verified call of a tool.
type ToolCall struct {
	// Name is ToolSpec.Name.
	Name string
	// Args is the JSON object of the arguments. The speech model wrote it. Treat each value as input of a caller.
	Args json.RawMessage
	// Call holds what the vendor says about the call. ID and AgentID are always present.
	Call Call
}

// ToolCaller is the tool part of a vendor. An adapter implements it beside Provider.
type ToolCaller interface {
	// VerifyTool checks the signature of one tool request. It returns webhooks.ErrSignature when the check fails.
	// It makes no database call and no network call.
	VerifyTool(req webhooks.Request) error
	// ParseTool reads a verified body.
	ParseTool(body []byte) (ToolCall, error)
	// EncodeToolResult returns the body of the answer for result. It fails for a result that the vendor cannot take.
	EncodeToolResult(result map[string]any) ([]byte, error)
}

// Tool works one tool call of a tenant. The result goes to the agent.
//
// tenantID comes from the signed agent ID, through the resolver of the app.
// A tool never reads a tenant from call.Args. Each query of a tool has the
// tenant predicate with tenantID. The kit gives a tool call no deduplication,
// so a tool that writes must be safe for a second copy by a key of its own.
type Tool func(ctx context.Context, tenantID int64, call ToolCall) (map[string]any, error)

// ToolPattern is the pattern of the public tool route.
const ToolPattern = "POST /api/voice/tools/{name}"

// ToolMaxBody is the body limit of the tool route: 1 MiB.
const ToolMaxBody = 1 << 20

// DefaultToolTimeout is the time limit of one tool with no WithToolTimeout, and
// the vendor wait of a ToolSpec with no Timeout.
const DefaultToolTimeout = 10 * time.Second

// toolPath is the path of the tool route with no name.
const toolPath = "/api/voice/tools/"

var toolName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// checkToolName returns an error with a Try: line for a name outside the pattern.
func checkToolName(name string) error {
	if toolName.MatchString(name) {
		return nil
	}
	return fmt.Errorf("voice: the tool name %q does not match ^[a-z][a-z0-9_]{0,63}$\nTry: use a name with a lowercase letter first, then lowercase letters, digits, or underscores, for example lookup_order", name)
}

// ToolURL returns <origin>/api/voice/tools/<name>. origin is the external
// origin of ADR 0044 section 8: a scheme and a host, with an optional port,
// and with no path and no trailing slash. webhooks.Origin returns it.
func ToolURL(origin, name string) (string, error) {
	if err := checkToolName(name); err != nil {
		return "", err
	}
	fail := func(why string) (string, error) {
		return "", fmt.Errorf("voice: the origin %q is not a valid external origin: %s\nTry: pass the value of webhooks.Origin, for example https://app.example.com", origin, why)
	}
	if origin == "" {
		return fail("it is empty")
	}
	u, err := url.Parse(origin)
	switch {
	case err != nil:
		return fail("it is not a URL")
	case u.Scheme != "http" && u.Scheme != "https":
		return fail("the scheme is not http or https")
	case u.Host == "" || u.Hostname() == "" || u.Opaque != "" || u.User != nil:
		return fail("it has no host")
	case u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(origin, "?#"):
		return fail("it has a path, a trailing slash, a query, or a fragment")
	}
	return origin + toolPath + name, nil
}

// ToolOption changes the handler of ToolHandler.
type ToolOption func(*toolHandler)

// WithToolTimeout sets the time limit of one tool. The default is 10 seconds.
// A value below 1 keeps the default.
func WithToolTimeout(d time.Duration) ToolOption {
	return func(h *toolHandler) {
		if d > 0 {
			h.timeout = d
		}
	}
}

// WithToolLogger sets the logger of the handler. The default is slog.Default().
func WithToolLogger(l *slog.Logger) ToolOption {
	return func(h *toolHandler) {
		if l != nil {
			h.logger = l
		}
	}
}

// WithToolClock sets the clock of the signature check.
func WithToolClock(now func() time.Time) ToolOption {
	return func(h *toolHandler) {
		if now != nil {
			h.now = now
		}
	}
}

// The codes of a failed tool request in the log (ADR 0049 section T2.6).
const (
	codeToolError     = "tool_error"
	codePanic         = "panic"
	codeTimeout       = "timeout"
	codeResolverError = "resolver_error"
	codeResultError   = "result_error"
)

type toolHandler struct {
	caller  ToolCaller
	pool    *pgxpool.Pool
	resolve ResolveAgent
	tools   map[string]Tool
	timeout time.Duration
	logger  *slog.Logger
	now     func() time.Time
}

// ToolHandler returns the handler of the tool route. It fails for a tool name
// outside the pattern, for a nil tool, and for a nil caller, pool, or resolver.
//
// Mount it with app.WithPublicRoute(voice.ToolPattern, handler,
// app.PublicMaxBody(voice.ToolMaxBody), app.PublicRateLimit("webhook")). The handler uses no session guard. It
// verifies the signature before any database call, finds the tenant from the
// agent ID of the signed body, and runs the tool with that tenant under the
// time limit (ADR 0049 section T2.2). It stores no request and gives no
// deduplication. No answer and no log line holds the text of an error of a
// tool, a panic value, or a part of the body.
func ToolHandler(p ToolCaller, pool *pgxpool.Pool, resolve ResolveAgent, tools map[string]Tool, opts ...ToolOption) (http.Handler, error) {
	names := make([]string, 0, len(tools))
	for name := range tools {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if err := checkToolName(name); err != nil {
			return nil, err
		}
		if tools[name] == nil {
			return nil, fmt.Errorf("voice: the tool %q is nil\nTry: give each name of the tool map a function", name)
		}
	}
	switch {
	case p == nil:
		return nil, errors.New("voice: the tool handler has no adapter\nTry: pass the adapter of the vendor, for example the value of retell.New")
	case pool == nil:
		return nil, errors.New("voice: the tool handler has no database pool\nTry: pass the pool of the app")
	case resolve == nil:
		return nil, errors.New("voice: the tool handler has no resolver\nTry: pass a ResolveAgent that finds the tenant of an agent ID")
	}
	h := &toolHandler{caller: p, pool: pool, resolve: resolve, tools: make(map[string]Tool, len(tools)),
		timeout: DefaultToolTimeout, logger: slog.Default(), now: time.Now}
	for name, tool := range tools {
		h.tools[name] = tool
	}
	for _, opt := range opts {
		opt(h)
	}
	return h, nil
}

// toolProblem writes a problem answer with Cache-Control: no-store. detail ends with a Try: line.
func toolProblem(w http.ResponseWriter, r *http.Request, status int, detail string) {
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteProblem(w, r, httpx.Problem{Status: status, Detail: detail})
}

// fail logs a failed tool request with its code, the tool name, the request ID,
// and the Go type of the cause, and answers 500.
func (h *toolHandler) fail(w http.ResponseWriter, r *http.Request, code, name, causeType string) {
	h.logger.ErrorContext(r.Context(), "voice: a tool request failed", "code", code, "tool", name,
		"request_id", httpx.RequestIDFrom(r.Context()), "cause_type", causeType)
	toolProblem(w, r, http.StatusInternalServerError, "The tool could not give a result.\nTry: check the server logs with the request ID of this answer.")
}

func (h *toolHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// Step 1: read the body.
	r.Body = http.MaxBytesReader(w, r.Body, ToolMaxBody)
	body, err := webhooks.ReadBody(r)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			toolProblem(w, r, http.StatusRequestEntityTooLarge, fmt.Sprintf("The body is over the limit of %d bytes of the tool route.\nTry: send a smaller body.", ToolMaxBody))
			return
		}
		toolProblem(w, r, http.StatusBadRequest, "The body could not be read.\nTry: send the request again.")
		return
	}
	// Step 2: verify the signature before any database call.
	if err := h.caller.VerifyTool(webhooks.Request{Header: r.Header.Clone(), Body: body, Now: h.now()}); err != nil {
		h.logger.WarnContext(ctx, "voice: refused a tool request with a signature that is not valid",
			"request_id", httpx.RequestIDFrom(ctx))
		if app.CountPublicFailure(r) {
			app.WritePublicRateLimited(w, r)
			return
		}
		toolProblem(w, r, http.StatusBadRequest, "The signature of the request is not valid.\nTry: check the API key of the voice adapter.")
		return
	}
	// Step 3: read the body, and find the tool.
	call, err := h.caller.ParseTool(body)
	if err != nil {
		toolProblem(w, r, http.StatusBadRequest, "The body is not a tool call.\nTry: check that the vendor sends tool calls to this route with the arguments in args.")
		return
	}
	name := r.PathValue("name")
	if call.Name != name {
		toolProblem(w, r, http.StatusBadRequest, "The tool name of the body is not the tool name of the path.\nTry: build the URL of each tool with voice.ToolURL and the name of the tool.")
		return
	}
	tool := h.tools[name]
	if tool == nil {
		toolProblem(w, r, http.StatusNotFound, "No tool has this name.\nTry: add the tool to the tool map of voice.ToolHandler, or remove it from the agent.")
		return
	}
	// Step 4: find the tenant of the agent in a read transaction.
	tenantID, err := h.tenant(ctx, call.Call.AgentID)
	if err != nil {
		if errors.Is(err, webhooks.ErrUnresolved) {
			toolProblem(w, r, http.StatusNotFound, "The agent of the call is not known.\nTry: store the agent ID of the tenant, so that the resolver finds it.")
			return
		}
		var p *panicked
		if errors.As(err, &p) {
			h.fail(w, r, codePanic, name, p.valueType)
			return
		}
		h.fail(w, r, codeResolverError, name, fmt.Sprintf("%T", err))
		return
	}
	// Step 5: run the tool with the tenant of step 4, and encode its result,
	// under the time limit and the recover of one worker.
	out, code, causeType := h.run(ctx, tool, tenantID, call)
	if code != "" {
		h.fail(w, r, code, name, causeType)
		return
	}
	// Step 6: answer.
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}

// panicked is a panic of the resolver or of a tool. It holds only the Go type of the value.
type panicked struct{ valueType string }

func (p *panicked) Error() string { return "voice: a panic of type " + p.valueType }

// tenant runs the resolver in a read transaction.
func (h *toolHandler) tenant(ctx context.Context, agentID string) (tenantID int64, err error) {
	if agentID == "" {
		return 0, webhooks.ErrUnresolved
	}
	err = pgx.BeginTxFunc(ctx, h.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) (err error) {
		defer func() {
			if v := recover(); v != nil {
				err = &panicked{valueType: fmt.Sprintf("%T", v)}
			}
		}()
		tenantID, err = h.resolve(ctx, tx, agentID)
		return err
	})
	return tenantID, err
}

type toolOutcome struct {
	body      []byte
	code      string
	causeType string
}

// run calls the tool and encodes its result in one goroutine under the time
// limit. A panic of the tool or of the encoding gives the code panic with only
// the Go type of the value. When the time limit has passed, every outcome is a
// timeout, a success too. It returns the body of the answer, or a code of ADR
// 0049 section T2.6 and the Go type of the cause.
func (h *toolHandler) run(ctx context.Context, tool Tool, tenantID int64, call ToolCall) ([]byte, string, string) {
	ctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	done := make(chan toolOutcome, 1)
	go func() {
		defer func() {
			if v := recover(); v != nil {
				done <- toolOutcome{code: codePanic, causeType: fmt.Sprintf("%T", v)}
			}
		}()
		result, err := tool(ctx, tenantID, call)
		if err != nil {
			done <- toolOutcome{code: codeToolError, causeType: fmt.Sprintf("%T", err)}
			return
		}
		out, err := h.caller.EncodeToolResult(result)
		if err != nil {
			done <- toolOutcome{code: codeResultError, causeType: fmt.Sprintf("%T", err)}
			return
		}
		done <- toolOutcome{body: out}
	}()
	select {
	case o := <-done:
		if ctx.Err() != nil {
			return nil, codeTimeout, fmt.Sprintf("%T", context.Cause(ctx))
		}
		return o.body, o.code, o.causeType
	case <-ctx.Done():
		return nil, codeTimeout, fmt.Sprintf("%T", context.Cause(ctx))
	}
}
