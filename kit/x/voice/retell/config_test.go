package retell_test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/x/voice"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell"
)

// stub records each request and answers 200 with an empty object.
type stub struct{ got []*http.Request }

func (s *stub) RoundTrip(r *http.Request) (*http.Response, error) {
	s.got = append(s.got, r)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
}

func TestNewConfig(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		env      string
		vars     retell.Env
		wantBase string
		wantKey  string
	}{
		{"a fake base and no key in dev", "dev", retell.Env{APIBase: "http://127.0.0.1:9999"}, "http://127.0.0.1:9999", retell.DevKey},
		{"a fake base and a key in dev", "dev", retell.Env{APIBase: "http://127.0.0.1:9999", APIKey: "k1"}, "http://127.0.0.1:9999", "k1"},
		{"a fake base, a key, and dev fakes", "dev", retell.Env{APIBase: "https://fake.example.test", APIKey: "k1", DevFakes: "http://127.0.0.1:8089"}, "https://fake.example.test", "k1"},
		{"a key in dev", "dev", retell.Env{APIKey: "k2"}, retell.DefaultBaseURL, "k2"},
		{"a key and dev fakes in dev", "dev", retell.Env{APIKey: "k2", DevFakes: "http://127.0.0.1:8089"}, retell.DefaultBaseURL, "k2"},
		{"a key in production", "production", retell.Env{APIKey: "k3"}, retell.DefaultBaseURL, "k3"},
		{"a key and dev fakes in production", "production", retell.Env{APIKey: "k3", DevFakes: "http://127.0.0.1:8089"}, retell.DefaultBaseURL, "k3"},
		{"dev fakes in dev", "dev", retell.Env{DevFakes: "http://127.0.0.1:8089"}, "http://127.0.0.1:8089/retell", retell.DevKey},
		{"dev fakes with a slash in dev", "dev", retell.Env{DevFakes: "http://127.0.0.1:8089/"}, "http://127.0.0.1:8089/retell", retell.DevKey},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rt := &stub{}
			p, err := retell.New(config.Base{Env: c.env}, c.vars, retell.WithTransport(rt))
			if err != nil {
				t.Fatal(err)
			}
			if p.Name() != "retell" {
				t.Fatalf("Name = %q", p.Name())
			}
			if err := p.BindNumber(t.Context(), testNumber, voice.AgentRef{ID: "agent_1"}); err != nil {
				t.Fatal(err)
			}
			if len(rt.got) != 1 {
				t.Fatalf("requests = %d, want 1", len(rt.got))
			}
			r := rt.got[0]
			wantURL := c.wantBase + "/update-phone-number/" + testNumber
			if got := r.URL.Scheme + "://" + r.URL.Host + r.URL.Path; got != wantURL {
				t.Errorf("URL = %s, want %s", got, wantURL)
			}
			if got := r.Header.Get("Authorization"); got != "Bearer "+c.wantKey {
				t.Errorf("Authorization = %q, want the key %q", got, c.wantKey)
			}
		})
	}
}

func TestNewBaseInProduction(t *testing.T) {
	t.Parallel()
	for _, vars := range []retell.Env{{APIBase: "http://127.0.0.1:9999"}, {APIBase: "https://fake.example.test", APIKey: "k1"}} {
		p, err := retell.New(config.Base{Env: "production"}, vars)
		wantTry(t, err)
		if p != nil || !strings.Contains(err.Error(), "RETELL_API_BASE") {
			t.Fatalf("New = %v, %v, want an error that names RETELL_API_BASE", p, err)
		}
		if errors.Is(err, voice.ErrNotConfigured) {
			t.Fatalf("New = %v, want a start failure, not ErrNotConfigured", err)
		}
	}
}

func TestNewNotConfigured(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		env  string
		vars retell.Env
	}{
		{"dev", retell.Env{}},
		{"dev", retell.Env{VoiceID: "v1"}},
		{"production", retell.Env{}},
		{"production", retell.Env{DevFakes: "http://127.0.0.1:8089"}},
		{"staging", retell.Env{DevFakes: "http://127.0.0.1:8089"}},
	} {
		p, err := retell.New(config.Base{Env: c.env}, c.vars)
		if p != nil || !errors.Is(err, voice.ErrNotConfigured) {
			t.Fatalf("New(%s, %+v) = %v, %v, want ErrNotConfigured", c.env, c.vars, p, err)
		}
		wantTry(t, err)
	}
}

func TestNewBadBase(t *testing.T) {
	t.Parallel()
	for _, vars := range []retell.Env{{APIBase: "http://fake.example.test"}, {DevFakes: "http://192.0.2.1:8089"}} {
		_, err := retell.New(config.Base{Env: "dev"}, vars)
		wantTry(t, err)
	}
}

func TestEnvLoads(t *testing.T) {
	t.Parallel()
	vars := map[string]string{"RETELL_API_KEY": "k", "RETELL_API_BASE": "http://127.0.0.1:1", "RETELL_VOICE_ID": "v", "SPINUP_DEV_FAKES": "http://127.0.0.1:2"}
	var env retell.Env
	err := config.LoadFrom(&env, func(k string) (string, bool) { v, ok := vars[k]; return v, ok }, func(string) ([]byte, error) { return nil, errors.New("no file") })
	if err != nil {
		t.Fatal(err)
	}
	if env != (retell.Env{APIKey: "k", APIBase: "http://127.0.0.1:1", VoiceID: "v", DevFakes: "http://127.0.0.1:2"}) {
		t.Fatalf("Env = %+v", env)
	}
}

func TestNewDevCredential(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, environment, credential string
		wantError                     bool
	}{
		{"production rejects the dev value", "production", retell.DevKey, true},
		{"production accepts another value", "production", "test-credential", false},
		{"dev accepts the dev value", "dev", retell.DevKey, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, err := retell.New(config.Base{Env: tc.environment}, retell.Env{APIKey: tc.credential})
			if !tc.wantError {
				if err != nil || p == nil {
					t.Fatalf("New = %v, %v", p, err)
				}
				return
			}
			if err == nil || p != nil {
				t.Fatal("New accepted the published dev credential in production")
			}
			lines := strings.Split(err.Error(), "\n")
			if !strings.Contains(err.Error(), "RETELL_API_KEY") || !strings.Contains(err.Error(), "production") || !strings.HasPrefix(lines[len(lines)-1], "Try: ") {
				t.Fatalf("New returned an incomplete error: %v", err)
			}
			if strings.Contains(err.Error(), tc.credential) {
				t.Fatal("the error contains the credential")
			}
		})
	}
}
