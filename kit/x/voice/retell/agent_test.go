package retell_test

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/voice"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell/retellfake"
)

var threeEvents = []string{"call_started", "call_ended", "call_analyzed"}

func TestPutAgentCreate(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		mode voice.StorageMode
		days int
		want string
	}{
		{voice.StoreMetadata, 30, "basic_attributes_only"},
		{voice.StoreContent, 730, "everything"},
	} {
		t.Run(string(c.mode), func(t *testing.T) {
			t.Parallel()
			f, p := newPair(t, retell.Env{})
			s := spec(c.mode, c.days)
			ref, err := p.PutAgent(t.Context(), voice.AgentRef{}, s)
			if err != nil {
				t.Fatal(err)
			}
			if got := paths(f); !slices.Equal(got, []string{"POST /create-retell-llm", "POST /create-agent"}) {
				t.Fatalf("requests = %v", got)
			}
			reqs := f.Requests()
			for _, r := range reqs {
				if got := r.Header.Get("Authorization"); got != "Bearer "+testKey {
					t.Errorf("%s: Authorization = %q", r.Path, got)
				}
				if got := r.Header.Get("Idempotency-Key") + r.Header.Get("X-Idempotency-Key"); got != "" {
					t.Errorf("%s: an idempotency header is set", r.Path)
				}
			}
			first := decode(t, reqs[0].Body)
			if first["general_prompt"] != s.Instructions || first["begin_message"] != s.Greeting {
				t.Fatalf("create-retell-llm body = %v", first)
			}
			body := decode(t, reqs[1].Body)
			engine, _ := body["response_engine"].(map[string]any)
			if ref.ID == "" || ref.Parts["llm"] == "" || engine["type"] != "retell-llm" || engine["llm_id"] != ref.Parts["llm"] {
				t.Fatalf("ref = %+v, response_engine = %v", ref, engine)
			}
			if body["voice_id"] != s.Voice || body["agent_name"] != s.Name || body["webhook_url"] != eventsURL ||
				body["data_storage_setting"] != c.want || body["data_storage_retention_days"] != float64(c.days) {
				t.Fatalf("create-agent body = %v", body)
			}
			a, ok := f.Agent(ref.ID)
			if !ok {
				t.Fatalf("the fake has no agent %q", ref.ID)
			}
			want := retellfake.Agent{
				ID: ref.ID, LLMID: ref.Parts["llm"], Name: s.Name, GeneralPrompt: s.Instructions, BeginMessage: s.Greeting,
				VoiceID: s.Voice, WebhookURL: eventsURL, WebhookEvents: threeEvents,
				DataStorageSetting: c.want, DataStorageRetentionDays: c.days,
			}
			if !agentEqual(a, want) {
				t.Fatalf("agent = %+v\nwant    %+v", a, want)
			}
			if err := f.CheckStorage(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func agentEqual(a, b retellfake.Agent) bool {
	return a.ID == b.ID && a.LLMID == b.LLMID && a.Name == b.Name && a.GeneralPrompt == b.GeneralPrompt &&
		a.BeginMessage == b.BeginMessage && a.VoiceID == b.VoiceID && a.WebhookURL == b.WebhookURL &&
		slices.Equal(a.WebhookEvents, b.WebhookEvents) && a.DataStorageSetting == b.DataStorageSetting &&
		a.DataStorageRetentionDays == b.DataStorageRetentionDays
}

func TestPutAgentUpdate(t *testing.T) {
	t.Parallel()
	f, p := newPair(t, retell.Env{})
	ref, err := p.PutAgent(t.Context(), voice.AgentRef{}, spec(voice.StoreMetadata, 30))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.CheckStorage(); err != nil {
		t.Fatal(err)
	}
	s := spec(voice.StoreContent, 365)
	s.Instructions, s.Greeting, s.Voice, s.Name = "Read the order back.", "Hello again.", "test-voice-b", "Test agent two"
	s.EventsURL = "https://hooks.example.test/api/webhooks/retell?v=2"
	got, err := p.PutAgent(t.Context(), ref, s)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != ref.ID || got.Parts["llm"] != ref.Parts["llm"] {
		t.Fatalf("ref = %+v, want %+v", got, ref)
	}
	want := []string{"POST /create-retell-llm", "POST /create-agent", "PATCH /update-retell-llm/" + ref.Parts["llm"], "PATCH /update-agent/" + ref.ID}
	if p := paths(f); !slices.Equal(p, want) {
		t.Fatalf("requests = %v, want %v", p, want)
	}
	body := decode(t, f.Requests()[3].Body)
	if body["data_storage_setting"] != "everything" || body["data_storage_retention_days"] != float64(365) {
		t.Fatalf("update-agent body = %v", body)
	}
	a, _ := f.Agent(ref.ID)
	if a.GeneralPrompt != s.Instructions || a.BeginMessage != s.Greeting || a.VoiceID != s.Voice || a.Name != s.Name ||
		a.WebhookURL != s.EventsURL || !slices.Equal(a.WebhookEvents, threeEvents) ||
		a.DataStorageSetting != "everything" || a.DataStorageRetentionDays != 365 {
		t.Fatalf("agent = %+v", a)
	}
	if err := f.CheckStorage(); err != nil {
		t.Fatal(err)
	}
}

func TestPutAgentCreateFails(t *testing.T) {
	t.Parallel()
	f, p := newPair(t, retell.Env{})
	f.FailNext("/create-agent", http.StatusInternalServerError)
	ref, err := p.PutAgent(t.Context(), voice.AgentRef{}, spec(voice.StoreContent, 90))
	wantTry(t, err)
	if ref.ID != "" || ref.Parts["llm"] == "" {
		t.Fatalf("ref = %+v, want the part llm and no ID", ref)
	}
	if got := paths(f); !slices.Equal(got, []string{"POST /create-retell-llm", "POST /create-agent"}) {
		t.Fatalf("requests = %v, want each call one time", got)
	}
	again, err := p.PutAgent(t.Context(), ref, spec(voice.StoreContent, 90))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"POST /create-retell-llm", "POST /create-agent", "PATCH /update-retell-llm/" + ref.Parts["llm"], "POST /create-agent"}
	if got := paths(f); !slices.Equal(got, want) {
		t.Fatalf("requests = %v, want %v", got, want)
	}
	if again.ID == "" || again.Parts["llm"] != ref.Parts["llm"] {
		t.Fatalf("ref = %+v", again)
	}
	if _, ok := f.Agent(again.ID); !ok {
		t.Fatal("the fake has no agent")
	}
}

func TestPutAgentFirstCallFails(t *testing.T) {
	t.Parallel()
	f, p := newPair(t, retell.Env{})
	f.FailNext("/create-retell-llm", http.StatusBadGateway)
	ref, err := p.PutAgent(t.Context(), voice.AgentRef{}, spec(voice.StoreContent, 90))
	wantTry(t, err)
	if ref.ID != "" || len(ref.Parts) != 0 {
		t.Fatalf("ref = %+v, want the zero ref", ref)
	}
	if got := paths(f); !slices.Equal(got, []string{"POST /create-retell-llm"}) {
		t.Fatalf("requests = %v", got)
	}
}

func TestPutAgentRefuses(t *testing.T) {
	t.Parallel()
	valid := spec(voice.StoreContent, 30)
	for _, c := range []struct {
		name string
		edit func(*voice.AgentSpec)
		want string
	}{
		{"empty instructions", func(s *voice.AgentSpec) { s.Instructions = " " }, "Instructions"},
		{"an empty greeting", func(s *voice.AgentSpec) { s.Greeting = "" }, "Greeting"},
		{"an empty events URL", func(s *voice.AgentSpec) { s.EventsURL = "" }, "EventsURL"},
		{"no storage mode", func(s *voice.AgentSpec) { s.Storage.Mode = "" }, "Storage.Mode"},
		{"an unknown storage mode", func(s *voice.AgentSpec) { s.Storage.Mode = "everything" }, "Storage.Mode"},
		{"zero days", func(s *voice.AgentSpec) { s.Storage.Days = 0 }, "Storage.Days"},
		{"negative days", func(s *voice.AgentSpec) { s.Storage.Days = -1 }, "Storage.Days"},
		{"731 days", func(s *voice.AgentSpec) { s.Storage.Days = 731 }, "Storage.Days"},
		{"an empty voice and no RETELL_VOICE_ID", func(s *voice.AgentSpec) { s.Voice = "" }, "RETELL_VOICE_ID"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, p := newPair(t, retell.Env{})
			s := valid
			c.edit(&s)
			for _, ref := range []voice.AgentRef{{}, {ID: "agent_1", Parts: map[string]string{"llm": "llm_1"}}} {
				got, err := p.PutAgent(t.Context(), ref, s)
				wantTry(t, err)
				if !strings.Contains(err.Error(), c.want) {
					t.Fatalf("error %q does not name %s", err, c.want)
				}
				if got.ID != ref.ID || len(got.Parts) != len(ref.Parts) {
					t.Fatalf("ref = %+v, want %+v", got, ref)
				}
			}
			if n := len(f.Requests()); n != 0 {
				t.Fatalf("the fake got %d requests, want 0", n)
			}
		})
	}
}

func TestPutAgentDefaultVoice(t *testing.T) {
	t.Parallel()
	f, p := newPair(t, retell.Env{VoiceID: "test-voice-default"})
	s := spec(voice.StoreMetadata, 7)
	s.Voice = ""
	ref, err := p.PutAgent(t.Context(), voice.AgentRef{}, s)
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := f.Agent(ref.ID); a.VoiceID != "test-voice-default" {
		t.Fatalf("voice = %q, want the voice of RETELL_VOICE_ID", a.VoiceID)
	}
}

func TestPutAgentRefWithNoPart(t *testing.T) {
	t.Parallel()
	f, p := newPair(t, retell.Env{})
	_, err := p.PutAgent(t.Context(), voice.AgentRef{ID: "agent_1"}, spec(voice.StoreContent, 30))
	wantTry(t, err)
	if n := len(f.Requests()); n != 0 {
		t.Fatalf("the fake got %d requests, want 0", n)
	}
}

func TestNotFound(t *testing.T) {
	t.Parallel()
	f, p := newPair(t, retell.Env{})
	_, err := p.PutAgent(t.Context(), voice.AgentRef{ID: "agent_gone", Parts: map[string]string{"llm": "llm_gone"}}, spec(voice.StoreContent, 30))
	wantTry(t, err)
	if !errors.Is(err, voice.ErrNotFound) {
		t.Fatalf("PutAgent = %v, want ErrNotFound", err)
	}
	ref, err := p.PutAgent(t.Context(), voice.AgentRef{}, spec(voice.StoreContent, 30))
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.PutAgent(t.Context(), voice.AgentRef{ID: "agent_gone", Parts: ref.Parts}, spec(voice.StoreContent, 30))
	wantTry(t, err)
	if !errors.Is(err, voice.ErrNotFound) {
		t.Fatalf("PutAgent of an unknown agent = %v, want ErrNotFound", err)
	}
	err = p.BindNumber(t.Context(), testNumber, ref)
	wantTry(t, err)
	if !errors.Is(err, voice.ErrNotFound) {
		t.Fatalf("BindNumber of an unknown number = %v, want ErrNotFound", err)
	}
	// A failure of another kind is not ErrNotFound.
	f.FailNext("/update-agent/"+ref.ID, http.StatusInternalServerError)
	if _, err := p.PutAgent(t.Context(), ref, spec(voice.StoreContent, 30)); err == nil || errors.Is(err, voice.ErrNotFound) {
		t.Fatalf("PutAgent after a 500 = %v, want an error that is not ErrNotFound", err)
	}
}

func TestBindNumber(t *testing.T) {
	t.Parallel()
	f, p := newPair(t, retell.Env{})
	ref, err := p.PutAgent(t.Context(), voice.AgentRef{}, spec(voice.StoreContent, 30))
	if err != nil {
		t.Fatal(err)
	}
	f.AddNumber(testNumber)
	if err := p.BindNumber(t.Context(), testNumber, ref); err != nil {
		t.Fatal(err)
	}
	reqs := f.Requests()
	last := reqs[len(reqs)-1]
	if last.Method != http.MethodPatch || last.Path != "/update-phone-number/"+testNumber {
		t.Fatalf("request = %s %s", last.Method, last.Path)
	}
	body := decode(t, last.Body)
	agents, _ := body["inbound_agents"].([]any)
	if len(agents) != 1 {
		t.Fatalf("inbound_agents = %v, want one entry", body["inbound_agents"])
	}
	entry, _ := agents[0].(map[string]any)
	if entry["agent_id"] != ref.ID || entry["weight"] != float64(1) {
		t.Fatalf("entry = %v", entry)
	}
	if id, ok := f.Number(testNumber); !ok || id != ref.ID {
		t.Fatalf("Number = %q, %v, want %q", id, ok, ref.ID)
	}
	for _, c := range []struct {
		number string
		ref    voice.AgentRef
	}{{"", ref}, {"5555550100", ref}, {testNumber, voice.AgentRef{}}} {
		wantTry(t, p.BindNumber(t.Context(), c.number, c.ref))
	}
	if n := len(f.Requests()); n != len(reqs) {
		t.Fatalf("a refused BindNumber sent a request")
	}
}
