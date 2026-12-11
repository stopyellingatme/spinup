// Package retell is the voice adapter for Retell (ADR 0046 section 3). It is a
// thin client on kit/httpc with no vendor SDK.
//
// One agent is two vendor objects: a response engine with the prompt and the
// greeting, and the agent itself. [Provider.PutAgent] stores the ID of the
// first one in AgentRef.Parts["llm"], and the agent ID in AgentRef.ID.
//
// The adapter repeats no call, and it sends no idempotency header. After a
// failure the caller stores the ref that came back and calls PutAgent again.
// A create call whose answer was lost can leave one object with no owner at
// the vendor.
//
// The adapter never publishes a version of an agent. The vendor refuses an
// update of a published version.
//
// The adapter sends the tools of the spec as general_tools with each call that
// makes or changes the response engine, and an empty list with no tool. The
// [Provider] also implements voice.ToolCaller for the tool route.
//
// [Provider.ImportNumber] and [Provider.ForgetNumber] hand over a number that
// the account bought at the texts vendor (ADR 0054 section 11). Each one reads
// the number first, with up to 3 tries. The import and the delete are one call
// each, with no retry.
//
// The adapter sends the storage policy of the spec with each call that makes
// or changes an agent. With no storage field the vendor keeps each transcript,
// each recording, and each log for ever.
package retell

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/httpc"
	"github.com/stopyellingatme/spinup/kit/x/voice"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// DevKey is the API key that the adapter and the fake use in dev.
const DevKey = "dev-fake-key"

// DefaultBaseURL is the address of the real API.
const DefaultBaseURL = "https://api.retellai.com"

// Name is the name of the adapter and of its webhook source.
const Name = "retell"

// PartLLM is the name of the part of an AgentRef that holds the ID of the response engine.
const PartLLM = "llm"

// MaxRetentionDays is the largest number of days that the vendor accepts.
const MaxRetentionDays = 730

// Env holds the variables of the adapter. Load it with config.Load.
type Env struct {
	APIKey   string `env:"RETELL_API_KEY"`
	APIBase  string `env:"RETELL_API_BASE"`
	VoiceID  string `env:"RETELL_VOICE_ID"`
	DevFakes string `env:"SPINUP_DEV_FAKES"`
	// SIPTerminationURI is the termination address of the phone trunk at the texts
	// vendor, as a host name (ADR 0054 section 11.5). Empty means no trunk:
	// ImportNumber returns voice.ErrTrunkNotConfigured.
	SIPTerminationURI string `env:"RETELL_SIP_TERMINATION_URI"`
	// SIPUsername and SIPPassword are the credential of the trunk. Set both or
	// neither. Leave both empty for a trunk with an allowlist. The password is a secret.
	SIPUsername string `env:"RETELL_SIP_USERNAME"`
	SIPPassword string `env:"RETELL_SIP_PASSWORD"`
}

// Option configures the adapter.
type Option func(*options)

type options struct {
	transport http.RoundTripper
	now       func() time.Time
	// backoff is the wait between the tries of a read. Zero means the default of httpc.
	backoff httpc.Backoff
}

// WithTransport replaces the network. A test passes the transport of the fake.
func WithTransport(t http.RoundTripper) Option { return func(o *options) { o.transport = t } }

// WithClock sets the clock of the signature check. The check uses it when Request.Now is zero.
func WithClock(now func() time.Time) Option { return func(o *options) { o.now = now } }

// withBackoff sets the wait between the tries of a read. Only the tests of the package use it.
func withBackoff(b httpc.Backoff) Option { return func(o *options) { o.backoff = b } }

// Provider is the Retell adapter. It implements voice.Provider.
type Provider struct {
	key     string
	voiceID string
	client  *httpc.Client
	now     func() time.Time
	backoff httpc.Backoff
	// trunk holds the values of the import (ADR 0054 section 11.5).
	trunk trunk
}

var _ voice.Provider = (*Provider)(nil)

// New returns the adapter. It returns voice.ErrNotConfigured when no rule of
// ADR 0046 section 3.2 gives a key. The rules, in this order:
//
//   - RETELL_API_BASE is set: the value is the base URL, and the key is
//     RETELL_API_KEY, or DevKey when it is empty. In production this fails.
//   - RETELL_API_KEY is set: the real API with that key.
//   - cfg.Env is dev and SPINUP_DEV_FAKES is set: <SPINUP_DEV_FAKES>/retell with DevKey.
//   - Each other case: voice.ErrNotConfigured.
//
// Before these rules New checks the trunk values: a user name with no
// password, a password with no user name, and a termination address that is
// not a host name fail the start.
func New(cfg config.Base, env Env, opts ...Option) (*Provider, error) {
	o := options{now: time.Now}
	for _, opt := range opts {
		opt(&o)
	}
	tr, err := newTrunk(env)
	if err != nil {
		return nil, err
	}
	var base, key string
	switch {
	case env.APIBase != "":
		b, err := httpc.APIBase(cfg.Env, "RETELL_API_BASE", env.APIBase, DefaultBaseURL)
		if err != nil {
			return nil, fmt.Errorf("retell: %w", err)
		}
		base, key = b, env.APIKey
		if key == "" {
			key = DevKey
		}
	case env.APIKey != "":
		base, key = DefaultBaseURL, env.APIKey
	case cfg.Env == "dev" && env.DevFakes != "":
		b, err := httpc.APIBase(cfg.Env, "SPINUP_DEV_FAKES", strings.TrimRight(env.DevFakes, "/")+"/"+Name, DefaultBaseURL)
		if err != nil {
			return nil, fmt.Errorf("retell: %w", err)
		}
		base, key = b, DevKey
	default:
		return nil, fmt.Errorf("retell: %w: RETELL_API_KEY is empty\nTry: set RETELL_API_KEY, or in dev start the fakes and set SPINUP_DEV_FAKES", voice.ErrNotConfigured)
	}
	if cfg.Env == "production" && key == DevKey {
		return nil, fmt.Errorf("retell: configuration failed because RETELL_API_KEY contains the public dev key in production.\nTry: set RETELL_API_KEY to the key of the account")
	}
	client, err := httpc.New(httpc.Options{
		Name:      Name,
		BaseURL:   base,
		Header:    http.Header{"Authorization": {"Bearer " + key}},
		Transport: o.transport,
	})
	if err != nil {
		return nil, fmt.Errorf("retell: %w", err)
	}
	return &Provider{key: key, voiceID: env.VoiceID, client: client, now: o.now, backoff: o.backoff, trunk: tr}, nil
}

// Name returns "retell".
func (p *Provider) Name() string { return Name }

// EventTypes returns call_started, call_ended, and call_analyzed.
func (p *Provider) EventTypes() []string { return append([]string(nil), webhookEvents...) }

// webhookEvents is the event list of each agent (ADR 0046 section 3.5).
var webhookEvents = []string{"call_started", "call_ended", "call_analyzed"}

type llmBody struct {
	GeneralPrompt string `json:"general_prompt"`
	BeginMessage  string `json:"begin_message"`
	// GeneralTools is never nil: an empty list removes each old tool (ADR 0049 section T3.2).
	GeneralTools []customTool `json:"general_tools"`
}

type responseEngine struct {
	Type  string `json:"type"`
	LLMID string `json:"llm_id"`
}

type agentBody struct {
	ResponseEngine *responseEngine `json:"response_engine,omitempty"`
	VoiceID        string          `json:"voice_id"`
	// AgentName is nil in a create with no name. An update always sends it, so
	// an empty name removes the label of the agent.
	AgentName     *string  `json:"agent_name,omitempty"`
	WebhookURL    string   `json:"webhook_url"`
	WebhookEvents []string `json:"webhook_events"`
	// The two storage fields have no omitempty: the adapter never leaves one out.
	DataStorageSetting       string `json:"data_storage_setting"`
	DataStorageRetentionDays int    `json:"data_storage_retention_days"`
}

// PutAgent makes or changes the agent of ref (ADR 0046 section 3.4). It
// checks spec before any call. It makes no second call after a failure.
func (p *Provider) PutAgent(ctx context.Context, ref voice.AgentRef, spec voice.AgentSpec) (voice.AgentRef, error) {
	setting, voiceID, err := p.check(spec)
	if err != nil {
		return ref, err
	}
	general, err := tools(spec.Tools)
	if err != nil {
		return ref, err
	}
	llmID := ref.Parts[PartLLM]
	if llmID == "" && ref.ID != "" {
		return ref, fmt.Errorf("retell: put the agent %q: the ref has no part %q\nTry: put the agent with a zero ref, and store the ref that comes back", ref.ID, PartLLM)
	}
	engine := llmBody{GeneralPrompt: spec.Instructions, BeginMessage: spec.Greeting, GeneralTools: general}
	if llmID == "" {
		var out struct {
			LLMID string `json:"llm_id"`
		}
		if err := p.client.JSON(ctx, http.MethodPost, "/create-retell-llm", engine, &out); err != nil {
			return ref, callError("create the response engine", err, false)
		}
		if out.LLMID == "" {
			return ref, errors.New("retell: create the response engine: the answer has no llm_id\nTry: check RETELL_API_BASE and the status of the vendor")
		}
		llmID = out.LLMID
		ref = voice.AgentRef{Parts: map[string]string{PartLLM: llmID}}
	} else if err := p.client.JSON(ctx, http.MethodPatch, "/update-retell-llm/"+url.PathEscape(llmID), engine, nil); err != nil {
		return ref, callError("update the response engine "+llmID, err, true)
	}
	body := agentBody{
		ResponseEngine:           &responseEngine{Type: "retell-llm", LLMID: llmID},
		VoiceID:                  voiceID,
		WebhookURL:               spec.EventsURL,
		WebhookEvents:            webhookEvents,
		DataStorageSetting:       setting,
		DataStorageRetentionDays: spec.Storage.Days,
	}
	if ref.ID != "" || spec.Name != "" {
		name := spec.Name
		body.AgentName = &name
	}
	if ref.ID == "" {
		var out struct {
			AgentID string `json:"agent_id"`
		}
		if err := p.client.JSON(ctx, http.MethodPost, "/create-agent", body, &out); err != nil {
			return ref, callError("create the agent", err, false)
		}
		if out.AgentID == "" {
			return ref, errors.New("retell: create the agent: the answer has no agent_id\nTry: check RETELL_API_BASE and the status of the vendor")
		}
		ref.ID = out.AgentID
		return ref, nil
	}
	if err := p.client.JSON(ctx, http.MethodPatch, "/update-agent/"+url.PathEscape(ref.ID), body, nil); err != nil {
		return ref, callError("update the agent "+ref.ID, err, true)
	}
	return ref, nil
}

// DeleteAgent removes the agent and its response engine. An absent part is a success.
func (p *Provider) DeleteAgent(ctx context.Context, ref voice.AgentRef) error {
	for _, part := range []struct{ id, path, action string }{
		{ref.ID, "/delete-agent/", "delete the agent"},
		{ref.Parts[PartLLM], "/delete-retell-llm/", "delete the response engine"},
	} {
		if part.id == "" {
			continue
		}
		if err := p.client.JSON(ctx, http.MethodDelete, part.path+url.PathEscape(part.id), nil, nil); err != nil {
			err = callError(part.action, err, true)
			if !errors.Is(err, voice.ErrNotFound) {
				return err
			}
		}
	}
	return nil
}

// check refuses a spec that the vendor cannot hold (ADR 0046 sections 2.7 and 3.6).
// It returns the storage setting of the vendor and the voice.
func (p *Provider) check(spec voice.AgentSpec) (setting, voiceID string, err error) {
	refuse := func(why, try string) (string, string, error) {
		return "", "", fmt.Errorf("retell: put the agent: %s\nTry: %s", why, try)
	}
	switch {
	case strings.TrimSpace(spec.Instructions) == "":
		return refuse("AgentSpec.Instructions is empty", "write the prompt of the agent in AgentSpec.Instructions")
	case strings.TrimSpace(spec.Greeting) == "":
		return refuse("AgentSpec.Greeting is empty", "write the first sentence of the agent in AgentSpec.Greeting")
	case strings.TrimSpace(spec.EventsURL) == "":
		return refuse("AgentSpec.EventsURL is empty", "set AgentSpec.EventsURL to the webhook address of the app, from the command webhooks urls")
	}
	switch spec.Storage.Mode {
	case voice.StoreMetadata:
		setting = "basic_attributes_only"
	case voice.StoreContent:
		setting = "everything"
	case "":
		return refuse("AgentSpec.Storage.Mode is empty, and the vendor would then keep each transcript, recording, and log",
			"set AgentSpec.Storage.Mode to voice.StoreMetadata or voice.StoreContent")
	default:
		return refuse(fmt.Sprintf("AgentSpec.Storage.Mode %q is not a storage mode", spec.Storage.Mode),
			"set AgentSpec.Storage.Mode to voice.StoreMetadata or voice.StoreContent")
	}
	if spec.Storage.Days < 1 || spec.Storage.Days > MaxRetentionDays {
		return refuse(fmt.Sprintf("AgentSpec.Storage.Days is %d, outside 1 to %d", spec.Storage.Days, MaxRetentionDays),
			fmt.Sprintf("set AgentSpec.Storage.Days to a number of days from 1 to %d", MaxRetentionDays))
	}
	voiceID = spec.Voice
	if voiceID == "" {
		voiceID = p.voiceID
	}
	if voiceID == "" {
		return refuse("AgentSpec.Voice is empty, and RETELL_VOICE_ID is not set", "set AgentSpec.Voice, or set RETELL_VOICE_ID")
	}
	return setting, voiceID, nil
}

type inboundAgent struct {
	AgentID string  `json:"agent_id"`
	Weight  float64 `json:"weight"`
}

// BindNumber sends each inbound call of number to the agent of ref
// (PATCH /update-phone-number/{number} with one entry of the weight 1).
func (p *Provider) BindNumber(ctx context.Context, number string, ref voice.AgentRef) error {
	if !strings.HasPrefix(number, "+") || len(number) < 2 {
		return fmt.Errorf("retell: bind the number %q: the number is not in E.164 form\nTry: write the number with + and the country code, for example +15555550100", number)
	}
	if ref.ID == "" {
		return fmt.Errorf("retell: bind the number %s: the ref has no agent ID\nTry: put the agent first, and pass the ref that PutAgent returned", number)
	}
	body := struct {
		InboundAgents []inboundAgent `json:"inbound_agents"`
	}{[]inboundAgent{{AgentID: ref.ID, Weight: 1}}}
	if err := p.client.JSON(ctx, http.MethodPatch, "/update-phone-number/"+url.PathEscape(number), body, nil); err != nil {
		return callError("bind the number "+number, err, true)
	}
	return nil
}

// statusError is a call that the vendor answered with a status outside 2xx.
type statusError struct {
	action   string
	status   *httpc.StatusError
	notFound bool
}

func (e *statusError) Error() string {
	if e.notFound {
		return fmt.Sprintf("retell: %s: the vendor does not know the object (HTTP status 404)\nTry: put the agent with a zero ref, or check the number in the dashboard of the vendor", e.action)
	}
	return fmt.Sprintf("retell: %s: the vendor answered with HTTP status %d\nTry: check RETELL_API_KEY and the status of the vendor, then call again", e.action, e.status.Status)
}

func (e *statusError) Unwrap() []error {
	if e.notFound {
		return []error{voice.ErrNotFound, e.status}
	}
	return []error{e.status}
}

// callError names the failed call. A 404 of an update call or of the number
// call wraps voice.ErrNotFound (ADR 0046 section 3.8).
func callError(action string, err error, update bool) error {
	var status *httpc.StatusError
	if errors.As(err, &status) {
		return &statusError{action: action, status: status, notFound: update && status.Status == http.StatusNotFound}
	}
	return fmt.Errorf("retell: %s: %w", action, err)
}

// Source returns the webhook source of the adapter (ADR 0046 section 3.10).
func (p *Provider) Source() webhooks.Source { return source{key: p.key, now: p.now} }
