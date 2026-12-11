// Package anthropic implements one text completion through the Messages API.
// Each call makes one request. The caller owns admission and each new try.
package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/httpc"
	"github.com/stopyellingatme/spinup/kit/x/llm"
)

// DefaultBaseURL is the address of the vendor.
const DefaultBaseURL = "https://api.anthropic.com"

// APIVersion is the value of the anthropic-version header.
const APIVersion = "2026-10-21"

// DevKey and DevModel are the credentials of the fake. The key is not a secret.
const (
	DevKey   = "dev-key-not-a-secret"
	DevModel = "dev-model"
)

// Env holds the adapter variables. Load it with config.Load.
type Env struct {
	APIKey   string        `env:"LLM_API_KEY"`
	Model    string        `env:"LLM_MODEL"`
	APIBase  string        `env:"LLM_API_BASE"`
	Timeout  time.Duration `env:"LLM_TIMEOUT" default:"60s"`
	DevFakes string        `env:"SPINUP_DEV_FAKES"`
}

// Option configures the adapter.
type Option func(*options)
type options struct{ transport http.RoundTripper }

// WithTransport replaces the network. A test passes the transport of the fake.
func WithTransport(rt http.RoundTripper) Option { return func(o *options) { o.transport = rt } }

// Provider is one configured Messages client. It is safe for concurrent use.
type Provider struct {
	client  *httpc.Client
	model   string
	timeout time.Duration
}

var _ llm.Provider = (*Provider)(nil)

// New returns the adapter. It returns llm.ErrNotConfigured when no rule gives a key.
// Timeout must be within 1 second to 10 minutes. Env gets its default from config.Load.
func New(cfg config.Base, env Env, opts ...Option) (*Provider, error) {
	base, err := httpc.APIBase(cfg.Env, "LLM_API_BASE", env.APIBase, DefaultBaseURL)
	if err != nil {
		return nil, err
	}
	if env.Timeout < time.Second || env.Timeout > 10*time.Minute {
		return nil, errors.New("anthropic: configuration failed because LLM_TIMEOUT is outside 1 second to 10 minutes.\nTry: set LLM_TIMEOUT within that range")
	}
	key, model := env.APIKey, env.Model
	if key != "" && model == "" {
		return nil, fmt.Errorf("anthropic: configuration failed because LLM_API_KEY has no LLM_MODEL.\nTry: %s", "set LLM_MODEL to a model name from the models page of the vendor.")
	}
	if model != "" && key == "" {
		return nil, errors.New("anthropic: configuration failed because LLM_MODEL has no LLM_API_KEY.\nTry: set LLM_API_KEY or remove LLM_MODEL")
	}
	if key == "" {
		switch {
		case env.APIBase != "":
			key, model = DevKey, DevModel
		case cfg.Env == "dev" && env.DevFakes != "":
			base, err = httpc.APIBase(cfg.Env, "SPINUP_DEV_FAKES", strings.TrimRight(env.DevFakes, "/")+"/anthropic", DefaultBaseURL)
			if err != nil {
				return nil, err
			}
			key, model = DevKey, DevModel
		default:
			return nil, llm.ErrNotConfigured
		}
	}
	if cfg.Env == "production" && key == DevKey {
		return nil, errors.New("anthropic: configuration failed because LLM_API_KEY contains the public dev key in production.\nTry: set LLM_API_KEY to the key of the account")
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	client, err := httpc.New(httpc.Options{
		Name: "anthropic", BaseURL: base, Timeout: env.Timeout,
		Header:    http.Header{"X-Api-Key": {key}, "Anthropic-Version": {APIVersion}, "Content-Type": {"application/json"}},
		Transport: o.transport,
	})
	if err != nil {
		return nil, fmt.Errorf("anthropic: %w", err)
	}
	return &Provider{client: client, model: model, timeout: env.Timeout}, nil
}

// Name returns the stable name anthropic.
func (*Provider) Name() string { return "anthropic" }

// Model returns the configured model name.
func (p *Provider) Model() string { return p.model }

type textBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}
type wireMessage struct {
	Role    llm.Role    `json:"role"`
	Content []textBlock `json:"content"`
}
type wireRequest struct {
	Model     string        `json:"model"`
	MaxTokens int           `json:"max_tokens"`
	System    []textBlock   `json:"system,omitempty"`
	Messages  []wireMessage `json:"messages"`
}

func (p *Provider) request(req llm.Request) wireRequest {
	in := wireRequest{Model: p.model, MaxTokens: req.MaxOutputTokens, Messages: make([]wireMessage, 0, len(req.Messages))}
	if req.System != "" {
		in.System = append(in.System, textBlock{Type: "text", Text: req.System})
	}
	hasData := false
	for _, message := range req.Messages {
		m := wireMessage{Role: message.Role, Content: make([]textBlock, 0, len(message.Parts))}
		for _, part := range message.Parts {
			text := part.Text
			if part.Data {
				text = llm.RenderData(part.Label, text)
				hasData = true
			}
			m.Content = append(m.Content, textBlock{Type: "text", Text: text})
		}
		in.Messages = append(in.Messages, m)
	}
	if hasData {
		in.System = append(in.System, textBlock{Type: "text", Text: llm.DataRule})
	}
	return in
}

// Complete runs one try. The service validates the request before it reserves tokens.
// This method writes no log and retains no prompt, answer, key, or error message in an error.
func (p *Provider) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	// Keep the deadline visible when a transport hides cancellation in a dial error.
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	body, _ := json.Marshal(p.request(req))
	res, err := p.client.Do(ctx, httpc.Request{Method: http.MethodPost, Path: "/v1/messages", Body: body})
	if err != nil {
		uncertain := true
		var op *net.OpError
		if ctx.Err() == nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && errors.As(err, &op) && op.Op == "dial" {
			uncertain = false
		}
		return llm.Response{}, &llm.Error{Provider: p.Name(), Kind: llm.KindNetwork, Uncertain: uncertain}
	}
	if res.Status != http.StatusOK {
		return llm.Response{}, statusError(res)
	}
	out, ok := decodeResponse(res)
	if !ok {
		return llm.Response{}, &llm.Error{Provider: p.Name(), Kind: llm.KindNetwork, Uncertain: true}
	}
	return out, nil
}

func statusError(res *httpc.Response) *llm.Error {
	kind := llm.KindRequest
	switch {
	case res.Status == 401 || res.Status == 403:
		kind = llm.KindAuth
	case res.Status == 402:
		kind = llm.KindCredit
	case res.Status == 429:
		kind = llm.KindRateLimit
	case res.Status >= 500 && res.Status < 600:
		kind = llm.KindOverloaded
	}
	var vendor struct {
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	_ = json.Unmarshal(res.Body, &vendor)
	e := &llm.Error{Provider: "anthropic", Kind: kind, Status: res.Status, VendorType: vendor.Error.Type, RequestID: res.Header.Get("Request-Id")}
	if res.Status == http.StatusTooManyRequests {
		seconds, err := strconv.ParseInt(strings.TrimSpace(res.Header.Get("Retry-After")), 10, 64)
		if err == nil && seconds > 0 && seconds <= math.MaxInt64/int64(time.Second) {
			e.RetryAfter = time.Duration(seconds) * time.Second
		}
	}
	return e
}

type wireResponse struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Role    string `json:"role"`
	Model   string `json:"model"`
	Stop    string `json:"stop_reason"`
	Content []struct {
		Type string  `json:"type"`
		Text *string `json:"text"`
	} `json:"content"`
	Usage *struct {
		Input         *int64 `json:"input_tokens"`
		Output        *int64 `json:"output_tokens"`
		CacheCreation int64  `json:"cache_creation_input_tokens"`
		CacheRead     int64  `json:"cache_read_input_tokens"`
	} `json:"usage"`
}

func decodeResponse(res *httpc.Response) (llm.Response, bool) {
	var in wireResponse
	if json.Unmarshal(res.Body, &in) != nil || in.ID == "" || in.Type != "message" || in.Role != "assistant" || in.Model == "" || in.Stop == "" || in.Content == nil || in.Usage == nil || in.Usage.Input == nil || in.Usage.Output == nil {
		return llm.Response{}, false
	}
	usage := in.Usage
	if *usage.Input < 0 || *usage.Output < 0 || usage.CacheCreation < 0 || usage.CacheRead < 0 || *usage.Input > math.MaxInt64-usage.CacheCreation {
		return llm.Response{}, false
	}
	input := *usage.Input + usage.CacheCreation
	if input > math.MaxInt64-usage.CacheRead {
		return llm.Response{}, false
	}
	input += usage.CacheRead
	var text strings.Builder
	for _, block := range in.Content {
		if block.Type == "" {
			return llm.Response{}, false
		}
		if block.Type == "text" {
			if block.Text == nil {
				return llm.Response{}, false
			}
			text.WriteString(*block.Text)
		}
	}
	stop := llm.StopOther
	switch in.Stop {
	case "end_turn", "stop_sequence":
		stop = llm.StopEnd
	case "max_tokens", "model_context_window_exceeded":
		stop = llm.StopMaxTokens
	case "refusal":
		stop = llm.StopRefusal
	}
	return llm.Response{Text: text.String(), Stop: stop, Model: in.Model, InputTokens: input, OutputTokens: *usage.Output, RequestID: res.Header.Get("Request-Id")}, true
}
