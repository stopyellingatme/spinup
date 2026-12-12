package voice_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/x/voice"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/webhookstest"
)

// fakeProvider is a small provider of the test. Its payload is JSON with the
// fields "event" and "agent".
type fakeProvider struct{}

func (fakeProvider) Name() string { return "testvoice" }

func (fakeProvider) PutAgent(context.Context, voice.AgentRef, voice.AgentSpec) (voice.AgentRef, error) {
	return voice.AgentRef{}, errors.New("not used")
}

var _ voice.Provider = fakeProvider{}

func (fakeProvider) DeleteAgent(context.Context, voice.AgentRef) error { return nil }

func (fakeProvider) BindNumber(context.Context, string, voice.AgentRef) error {
	return errors.New("not used")
}

func (fakeProvider) ImportNumber(context.Context, string) error { return errors.New("not used") }

func (fakeProvider) ForgetNumber(context.Context, string) error { return errors.New("not used") }

func (fakeProvider) Source() webhooks.Source { return webhookstest.Source("testvoice", "secret") }

func (fakeProvider) EventTypes() []string { return []string{"began", "finished"} }

func (fakeProvider) ParseEvent(payload []byte) (voice.Event, error) {
	var in struct {
		Event string `json:"event"`
		Agent string `json:"agent"`
		Call  string `json:"call"`
	}
	if err := json.Unmarshal(payload, &in); err != nil {
		return voice.Event{}, err
	}
	ev := voice.Event{Call: voice.Call{ID: in.Call, AgentID: in.Agent}}
	switch in.Event {
	case "began":
		ev.Type = voice.CallStarted
	case "finished":
		ev.Type = voice.CallEnded
	}
	return ev, nil
}

func TestBinding(t *testing.T) {
	t.Parallel()
	var resolved []string
	resolve := func(_ context.Context, _ pgx.Tx, agentID string) (int64, error) {
		resolved = append(resolved, agentID)
		if agentID == "agent_known" {
			return 42, nil
		}
		return 0, webhooks.ErrUnresolved
	}
	var handled []voice.Event
	var tenants []int64
	handle := func(_ context.Context, _ pgx.Tx, tenantID int64, ev voice.Event) error {
		tenants = append(tenants, tenantID)
		handled = append(handled, ev)
		return nil
	}
	b := voice.Binding(fakeProvider{}, resolve, handle)
	if b.Source == nil || b.Source.Name() != "testvoice" {
		t.Fatalf("Source = %v, want the source of the provider", b.Source)
	}
	if b.Default != nil {
		t.Fatal("Default is set, want nil")
	}
	var names []string
	for name, h := range b.Handlers {
		if h == nil {
			t.Errorf("the handler of %q is nil", name)
		}
		names = append(names, name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"began", "finished"}) {
		t.Fatalf("handlers = %v, want one for each name of EventTypes", names)
	}

	ctx := t.Context()
	tenant, err := b.Resolver(ctx, nil, webhooks.Event{Payload: []byte(`{"event":"began","agent":"agent_known","call":"c1"}`)})
	if err != nil || tenant != 42 {
		t.Fatalf("Resolver = %d, %v, want 42", tenant, err)
	}
	if _, err := b.Resolver(ctx, nil, webhooks.Event{Payload: []byte(`{"event":"began","agent":"agent_other","call":"c1"}`)}); !errors.Is(err, webhooks.ErrUnresolved) {
		t.Fatalf("Resolver of an unknown agent = %v, want ErrUnresolved", err)
	}
	if !slices.Equal(resolved, []string{"agent_known", "agent_other"}) {
		t.Fatalf("ResolveAgent got %v", resolved)
	}
	if _, err := b.Resolver(ctx, nil, webhooks.Event{Payload: []byte(`{"event":"began","call":"c1"}`)}); !errors.Is(err, webhooks.ErrUnresolved) {
		t.Fatalf("Resolver with no agent ID = %v, want ErrUnresolved", err)
	}
	if len(resolved) != 2 {
		t.Fatalf("ResolveAgent ran for a payload with no agent ID: %v", resolved)
	}
	if _, err := b.Resolver(ctx, nil, webhooks.Event{Payload: []byte(`not json`)}); err == nil || errors.Is(err, webhooks.ErrUnresolved) {
		t.Fatalf("Resolver of a bad payload = %v, want a failure", err)
	}

	err = b.Handlers["finished"](ctx, nil, webhooks.Event{TenantID: 7, Payload: []byte(`{"event":"finished","agent":"agent_known","call":"c2"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if len(handled) != 1 || tenants[0] != 7 || handled[0].Type != voice.CallEnded || handled[0].Call.ID != "c2" || handled[0].Call.AgentID != "agent_known" {
		t.Fatalf("HandleCall got %v %+v", tenants, handled)
	}
	if err := b.Handlers["began"](ctx, nil, webhooks.Event{TenantID: 7, Payload: []byte(`{`)}); err == nil {
		t.Fatal("the handler of a bad payload returned nil")
	}
	if len(handled) != 1 {
		t.Fatal("HandleCall ran for a bad payload")
	}
}
