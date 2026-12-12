package retell_test

import (
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/voice"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell"
)

// TestPutAgentClearsTheName follows ADR 0046 sections 2 and 3.4. An update
// always sends agent_name, so an empty Name removes the label. A create leaves
// an empty name out.
func TestPutAgentClearsTheName(t *testing.T) {
	t.Parallel()
	f, p := newPair(t, retell.Env{})
	s := spec(voice.StoreContent, 30)
	s.Name = ""
	ref, err := p.PutAgent(t.Context(), voice.AgentRef{}, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := decode(t, f.Requests()[1].Body)["agent_name"]; ok {
		t.Fatalf("a create with no name sent agent_name: %s", f.Requests()[1].Body)
	}
	s.Name = "Test agent"
	if ref, err = p.PutAgent(t.Context(), ref, s); err != nil {
		t.Fatal(err)
	}
	if a, _ := f.Agent(ref.ID); a.Name != "Test agent" {
		t.Fatalf("label after the first update = %q, want %q", a.Name, "Test agent")
	}
	s.Name = ""
	if _, err := p.PutAgent(t.Context(), ref, s); err != nil {
		t.Fatal(err)
	}
	reqs := f.Requests()
	last := reqs[len(reqs)-1]
	if last.Path != "/update-agent/"+ref.ID {
		t.Fatalf("the last request is %s %s, want the update of the agent", last.Method, last.Path)
	}
	if name, ok := decode(t, last.Body)["agent_name"]; !ok || name != "" {
		t.Fatalf("the update sent agent_name = %v (present %v), want an empty agent_name", name, ok)
	}
	if a, _ := f.Agent(ref.ID); a.Name != "" {
		t.Fatalf("label after the update with no name = %q, want no label", a.Name)
	}
}
