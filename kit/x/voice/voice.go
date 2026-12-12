// Package voice is the neutral interface of a voice vendor (ADR 0046).
//
// A [Provider] puts an agent at the vendor, binds a phone number to the agent,
// and reads the call events that the vendor sends. It also imports a number
// that the account bought at another vendor, and forgets it again (ADR 0054
// section 11). An adapter package of a
// vendor implements it. The package voice imports no adapter.
//
// [Binding] joins a provider with the webhooks module (ADR 0044): the module
// verifies and stores each event, the resolver finds the tenant of the agent,
// and the handler gets each call event in the neutral form.
//
// An agent can call a function of the app during a call ([ToolSpec]). An
// adapter that implements [ToolCaller] verifies and reads each tool request, and
// [ToolHandler] serves the public tool route. The tenant of a tool comes from
// the signed agent ID, never from the arguments (ADR 0049 Part 2).
//
// Each agent has a storage policy ([Storage]): what the vendor keeps of a call,
// and for how many days. The policy is required, and no value means "for ever".
package voice

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// Provider is one voice vendor.
type Provider interface {
	// Name is the stable name of the adapter. It is also the name of the webhook source.
	Name() string
	// PutAgent makes the agent of spec when ref is the zero value. With a ref it changes that agent to spec.
	// It returns the ref to store. After an error it returns the ref of the parts that exist.
	PutAgent(ctx context.Context, ref AgentRef, spec AgentSpec) (AgentRef, error)
	// DeleteAgent removes the agent and its parts. An absent object is a success.
	DeleteAgent(ctx context.Context, ref AgentRef) error
	// BindNumber sends each inbound call of number to the agent of ref. number is in E.164 form.
	BindNumber(ctx context.Context, number string, ref AgentRef) error
	// ImportNumber makes number known at the vendor, so that BindNumber can use it. number is in E.164 form.
	// A number that the vendor has from an earlier import is a success.
	ImportNumber(ctx context.Context, number string) error
	// ForgetNumber removes an imported number at the vendor. A number that the vendor does not have is a success.
	ForgetNumber(ctx context.Context, number string) error
	// Source returns the webhook source that verifies the events of the vendor (ADR 0044 section 3).
	Source() webhooks.Source
	// EventTypes returns the event names of the vendor that ParseEvent maps to a neutral type.
	EventTypes() []string
	// ParseEvent reads a verified payload into the neutral form.
	ParseEvent(payload []byte) (Event, error)
}

// AgentSpec describes one agent in neutral terms.
type AgentSpec struct {
	// Name is a label for the dashboard of the vendor. It can be empty.
	Name string
	// Instructions is the prompt of the agent. Required.
	Instructions string
	// Greeting is the first sentence that the agent speaks. Required.
	Greeting string
	// Voice is the voice name of the vendor. Empty means the default voice of the adapter.
	Voice string
	// EventsURL is the address that gets the events of the agent. Required.
	EventsURL string
	// Storage states what the vendor keeps of each call, and for how long. Required.
	Storage Storage
	// Tools lists the functions that the agent can call during a call (ADR 0049 section T1).
	// An empty list means an agent with no tool. PutAgent sends the list with each call,
	// so a tool that leaves the spec leaves the agent.
	Tools []ToolSpec
}

// StorageMode states what a vendor keeps of a call.
type StorageMode string

const (
	// StoreMetadata: the vendor keeps only the basic facts of a call. It keeps no transcript, no recording, and no log.
	StoreMetadata StorageMode = "metadata"
	// StoreContent: the vendor keeps the transcript, the recording, and the logs of a call.
	StoreContent StorageMode = "content"
)

// Storage is the storage policy of an agent at the vendor.
type Storage struct {
	// Mode is required. The zero value is refused.
	Mode StorageMode
	// Days is the number of days after which the vendor deletes what it kept of a call. Required: 1 or more.
	// Zero is refused. The field has no value that means "for ever".
	Days int
}

// AgentRef names one agent at the vendor. The app stores it and passes it back.
type AgentRef struct {
	// ID is the agent ID that the events of the vendor carry.
	ID string `json:"id"`
	// Parts holds the IDs of the other vendor objects of the agent. The adapter owns the names.
	Parts map[string]string `json:"parts,omitempty"`
}

// EventType is a neutral event name.
type EventType string

const (
	// CallStarted: a call began.
	CallStarted EventType = "call.started"
	// CallEnded: a call ended. The transcript is present when the vendor sends it with this event.
	CallEnded EventType = "call.ended"
	// CallSummarized: the vendor finished its work after the call. The summary is present.
	CallSummarized EventType = "call.summarized"
	// Other: an event that has no neutral type.
	Other EventType = ""
)

// Event is one call event.
type Event struct {
	Type EventType
	Call Call
}

// Call holds what an event says about one call. A field that the event does not hold has its zero value.
type Call struct {
	// ID is the call ID of the vendor.
	ID string
	// AgentID is AgentRef.ID of the agent of the call.
	AgentID string
	// Inbound is true for a call that the agent received.
	Inbound bool
	// From and To are phone numbers in E.164 form, or empty for a call with no phone number.
	From      string
	To        string
	StartedAt time.Time
	EndedAt   time.Time
	Duration  time.Duration
	// Transcript is the text of the call.
	Transcript string
	// Summary is the summary that the vendor wrote.
	Summary string
}

// ErrNotFound marks an agent or a number that the vendor does not know.
var ErrNotFound = errors.New("voice: the vendor does not know this object")

// ErrNotConfigured marks an adapter with no credential.
var ErrNotConfigured = errors.New("voice: the adapter has no API key")

// ErrTrunkNotConfigured marks an adapter that has no phone trunk for an import.
var ErrTrunkNotConfigured = errors.New("voice: no phone trunk is configured")

// ResolveAgent finds the tenant of an agent ID. It returns webhooks.ErrUnresolved for an unknown agent.
type ResolveAgent func(ctx context.Context, tx pgx.Tx, agentID string) (tenantID int64, err error)

// HandleCall works one call event of a tenant.
type HandleCall func(ctx context.Context, tx pgx.Tx, tenantID int64, ev Event) error

// Binding returns the webhook binding of p: its source, a resolver that reads the agent ID of the payload,
// and one handler for each name of p.EventTypes.
//
// An event with another name gets the status ignored (ADR 0044 section 4.5).
// An event with no agent ID is unresolved. A payload that ParseEvent refuses
// fails the try with the code voice_parse.
func Binding(p Provider, resolve ResolveAgent, handle HandleCall) webhooks.Binding {
	handlers := make(map[string]webhooks.Handler, len(p.EventTypes()))
	for _, name := range p.EventTypes() {
		handlers[name] = func(ctx context.Context, tx pgx.Tx, ev webhooks.Event) error {
			e, err := parse(p, ev.Payload)
			if err != nil {
				return err
			}
			return handle(ctx, tx, ev.TenantID, e)
		}
	}
	return webhooks.Binding{
		Source: p.Source(),
		Resolver: func(ctx context.Context, tx pgx.Tx, ev webhooks.Event) (int64, error) {
			e, err := parse(p, ev.Payload)
			if err != nil {
				return 0, err
			}
			if e.Call.AgentID == "" {
				return 0, webhooks.ErrUnresolved
			}
			return resolve(ctx, tx, e.Call.AgentID)
		},
		Handlers: handlers,
	}
}

func parse(p Provider, payload []byte) (Event, error) {
	e, err := p.ParseEvent(payload)
	if err != nil {
		return Event{}, webhooks.Fail("voice_parse", "the adapter could not read the call event", err)
	}
	return e, nil
}
