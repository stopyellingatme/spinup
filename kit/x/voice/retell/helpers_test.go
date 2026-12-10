package retell_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/x/voice"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell/retellfake"
)

const (
	testKey    = "test-key-one"
	testNumber = "+15555550100"
	testCaller = "+15555550123"
	eventsURL  = "https://hooks.example.test/api/webhooks/retell"
)

// newPair returns a fake and an adapter that talks to it with no socket.
func newPair(t *testing.T, env retell.Env, opts ...retell.Option) (*retellfake.Fake, *retell.Provider) {
	t.Helper()
	f := retellfake.New(retellfake.Options{Key: testKey})
	if env.APIKey == "" {
		env.APIKey = testKey
	}
	p, err := retell.New(config.Base{Env: "dev"}, env, append([]retell.Option{retell.WithTransport(f.Transport())}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return f, p
}

// spec returns a valid synthetic agent spec.
func spec(mode voice.StorageMode, days int) voice.AgentSpec {
	return voice.AgentSpec{
		Name:         "Test agent",
		Instructions: "Answer the questions of the caller in short sentences.",
		Greeting:     "Hello. This call is recorded.",
		Voice:        "test-voice-a",
		EventsURL:    eventsURL,
		Storage:      voice.Storage{Mode: mode, Days: days},
	}
}

// decode reads a JSON request body into a map.
func decode(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return m
}

func wantTry(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("got no error, want an error with a Try: line")
	}
	lines := strings.Split(strings.TrimRight(err.Error(), "\n"), "\n")
	if !strings.HasPrefix(lines[len(lines)-1], "Try: ") {
		t.Fatalf("error %q does not end with a Try: line", err)
	}
}

// paths returns "METHOD path" for each request of the fake.
func paths(f *retellfake.Fake) []string {
	var out []string
	for _, r := range f.Requests() {
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}
