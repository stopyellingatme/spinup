package twilio_test

import (
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio"
)

// TestConfig covers each row of ADR 0050 section 9.2.
func TestConfig(t *testing.T) {
	t.Parallel()
	const fakes = "http://127.0.0.1:8089"
	const base = "http://127.0.0.1:9000/vendor"
	devCreds := twilio.DevAccountSID + ":" + twilio.DevAuthToken
	testCreds := testSID + ":" + testToken
	for _, c := range []struct {
		name      string
		env       string
		in        twilio.Env
		wantURL   string // the URL of a send, empty for an error
		wantCreds string
		notConf   bool // the error is sms.ErrNotConfigured
	}{
		{"a base with both credentials", "dev", twilio.Env{APIBase: base, AccountSID: testSID, AuthToken: testToken}, base + sendPath, testCreds, false},
		{"a base with no credential", "dev", twilio.Env{APIBase: base}, base + "/2010-04-01/Accounts/" + twilio.DevAccountSID + "/Messages.json", devCreds, false},
		{"a base wins over the fakes", "dev", twilio.Env{APIBase: base, DevFakes: fakes}, base + "/2010-04-01/Accounts/" + twilio.DevAccountSID + "/Messages.json", devCreds, false},
		{"both credentials in production", "production", twilio.Env{AccountSID: testSID, AuthToken: testToken}, "https://api.twilio.com" + sendPath, testCreds, false},
		{"both credentials in dev with the fakes", "dev", twilio.Env{AccountSID: testSID, AuthToken: testToken, DevFakes: fakes}, "https://api.twilio.com" + sendPath, testCreds, false},
		{"dev with the fakes", "dev", twilio.Env{DevFakes: fakes + "/"}, fakes + "/twilio/2010-04-01/Accounts/" + twilio.DevAccountSID + "/Messages.json", devCreds, false},
		{"dev with nothing", "dev", twilio.Env{}, "", "", true},
		{"production with nothing", "production", twilio.Env{}, "", "", true},
		{"production with the fakes", "production", twilio.Env{DevFakes: fakes}, "", "", true},
		{"staging with the fakes", "staging", twilio.Env{DevFakes: fakes}, "", "", true},
		{"a base in production", "production", twilio.Env{APIBase: base, AccountSID: testSID, AuthToken: testToken}, "", "", false},
		{"a base that is not HTTPS", "dev", twilio.Env{APIBase: "http://vendor.example.test"}, "", "", false},
		{"an account SID with no token", "dev", twilio.Env{AccountSID: testSID, DevFakes: fakes}, "", "", false},
		{"a token with no account SID", "production", twilio.Env{AuthToken: testToken}, "", "", false},
		{"a token with no account SID and a base", "dev", twilio.Env{AuthToken: testToken, APIBase: base}, "", "", false},
		{"an account SID with a slash", "production", twilio.Env{AccountSID: "AC1/../x", AuthToken: testToken}, "", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var gotURL, gotAuth string
			rt := roundTrip(func(r *http.Request) (*http.Response, error) {
				gotURL, gotAuth = r.URL.String(), r.Header.Get("Authorization")
				return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"sid":"SM1","status":"queued"}`)), Request: r}, nil
			})
			p, err := twilio.New(config.Base{Env: c.env}, c.in, twilio.WithTransport(rt))
			if c.wantURL == "" {
				wantTry(t, err)
				if got := errors.Is(err, sms.ErrNotConfigured); got != c.notConf {
					t.Fatalf("errors.Is(err, sms.ErrNotConfigured) = %v, want %v: %v", got, c.notConf, err)
				}
				if strings.Contains(err.Error(), testToken) {
					t.Fatalf("the error holds the token: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Send(t.Context(), sms.Outbound{To: person, From: numA, Body: testBody}); err != nil {
				t.Fatal(err)
			}
			if gotURL != c.wantURL {
				t.Fatalf("the send went to %s, want %s", gotURL, c.wantURL)
			}
			if want := "Basic " + base64.StdEncoding.EncodeToString([]byte(c.wantCreds)); gotAuth != want {
				t.Fatalf("Authorization = %q, want %q", gotAuth, want)
			}
		})
	}
}

func TestNames(t *testing.T) {
	t.Parallel()
	_, p := newPair(t)
	if p.Name() != "twilio" || p.Source().Name() != "twilio_sms" || p.EventType() != "message" {
		t.Fatalf("names = %s, %s, %s", p.Name(), p.Source().Name(), p.EventType())
	}
	if twilio.SendTimeout.Seconds() != 30 {
		t.Fatalf("the time limit of a send is %s, want 30s", twilio.SendTimeout)
	}
}

func TestNewDevCredential(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, environment, credential string
		wantError                     bool
	}{
		{"production rejects the dev value", "production", twilio.DevAuthToken, true},
		{"production accepts another value", "production", "test-credential", false},
		{"dev accepts the dev value", "dev", twilio.DevAuthToken, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, err := twilio.New(config.Base{Env: tc.environment}, twilio.Env{AccountSID: testSID, AuthToken: tc.credential})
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
			if !strings.Contains(err.Error(), "TWILIO_AUTH_TOKEN") || !strings.Contains(err.Error(), "production") || !strings.HasPrefix(lines[len(lines)-1], "Try: ") {
				t.Fatalf("New returned an incomplete error: %v", err)
			}
			if strings.Contains(err.Error(), tc.credential) {
				t.Fatal("the error contains the credential")
			}
		})
	}
}
