package twilio_test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio"
)

// tryNotAllowed is the Try: line of ADR 0054 section 5.2.
const tryNotAllowed = "Try: use the fake in dev (SPINUP_DEV_FAKES with a loopback address), or run the purchase in production."

// TestPurchaseRule checks each row of the table of ADR 0054 section 5.2 as one function.
func TestPurchaseRule(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		base, env string
		transport bool
		allowed   bool
	}{
		// A transport of WithTransport: each environment.
		{twilio.DefaultBaseURL, "dev", true, true},
		{twilio.DefaultBaseURL, "test", true, true},
		{twilio.DefaultBaseURL, "production", true, true},
		{twilio.DefaultBaseURL, "", true, true},
		{"https://vendor.example.test", "staging", true, true},
		// A loopback host outside production.
		{"http://127.0.0.1:8089", "dev", false, true},
		{"http://127.0.0.1:8089", "test", false, true},
		{"http://localhost:8089", "dev", false, true},
		{"http://localhost:8089", "test", false, true},
		{"http://[::1]:8089", "dev", false, true},
		{"http://[::1]:8089", "test", false, true},
		{"http://127.0.0.1:8089/twilio", "dev", false, true},
		{"http://127.9.8.7:8089", "dev", false, true},
		{"http://LOCALHOST.:8089", "dev", false, true},
		{"http://localhost:8089", "", false, true},
		{"http://127.0.0.1:8089", "production", false, false},
		// The address of the vendor with no base value, in production only.
		{twilio.DefaultBaseURL, "production", false, true},
		{twilio.DefaultBaseURL, "dev", false, false},
		{twilio.DefaultBaseURL, "test", false, false},
		{twilio.DefaultBaseURL, "", false, false},
		{twilio.DefaultBaseURL, "staging", false, false},
		// A value of TWILIO_API_BASE that names the host of the vendor.
		{"https://API.TWILIO.COM.", "dev", false, false},
		{"https://api.twilio.com:443", "dev", false, false},
		{"https://api.twilio.com/", "dev", false, false},
		// Another host that is not a loopback host, from TWILIO_API_BASE or SPINUP_DEV_FAKES.
		{"https://vendor.example.test", "dev", false, false},
		{"https://fakes.example.test/twilio", "dev", false, false},
		{"http://10.0.0.5:8089/twilio", "dev", false, false},
		{"http://0.0.0.0:8089", "dev", false, false},
		// A host name that only a name server maps to a loopback address.
		{"https://localhost.example.test", "dev", false, false},
		{"http://127.0.0.1.example.test:8089", "dev", false, false},
		{"://bad", "dev", false, false},
	} {
		err := twilio.PurchaseRule(c.base, c.env, c.transport)
		if (err == nil) != c.allowed {
			t.Errorf("PurchaseRule(%q, %q, %v) = %v, want allowed %v", c.base, c.env, c.transport, err, c.allowed)
			continue
		}
		if err != nil && !strings.HasSuffix(err.Error(), "\n"+tryNotAllowed) {
			t.Errorf("PurchaseRule(%q, %q) = %q, want the Try: line of ADR 0054 section 5.2", c.base, c.env, err)
		}
	}
}

// counter is a transport of a test that counts each request and answers a purchase with 201.
type counter struct{ n atomic.Int32 }

func (c *counter) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	_, _ = io.ReadAll(r.Body)
	body := `{"sid":"PN00000000000000000000000000000001","phone_number":"` + numFree + `","friendly_name":"t","sms_url":"` + hookURL + `"}`
	return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// TestPurchaseGuard checks the rule of ADR 0054 section 5.2 at the adapter. The
// refused rows replace the network with an option that the guard does not read,
// so the guard is the guard of the base URL, and a request would reach the counter.
func TestPurchaseGuard(t *testing.T) {
	t.Parallel()
	creds := twilio.Env{AccountSID: testSID, AuthToken: testToken}
	withBase := func(base string) twilio.Env { e := creds; e.APIBase = base; return e }
	refused := []struct {
		name string
		env  string
		in   twilio.Env
	}{
		{"the vendor in dev", "dev", creds},
		{"the vendor in test", "test", creds},
		{"the vendor with an empty environment", "", creds},
		{"TWILIO_API_BASE of the vendor", "dev", withBase("https://api.twilio.com")},
		{"TWILIO_API_BASE of the vendor in upper case with a dot", "dev", withBase("https://API.TWILIO.COM.")},
		{"TWILIO_API_BASE of the vendor with the port", "dev", withBase("https://api.twilio.com:443")},
		{"TWILIO_API_BASE with another host", "dev", withBase("https://vendor.example.test")},
		{"SPINUP_DEV_FAKES with another host", "dev", twilio.Env{DevFakes: "https://fakes.example.test"}},
		{"a host name that is not a loopback host", "dev", withBase("https://localhost.example.test")},
	}
	for _, c := range refused {
		t.Run("refused/"+c.name, func(t *testing.T) {
			t.Parallel()
			rt := &counter{}
			p, err := twilio.New(config.Base{Env: c.env}, c.in, twilio.WithNetwork(rt))
			if err != nil {
				t.Fatal(err)
			}
			err = p.CanBuy()
			if err == nil || !strings.HasSuffix(err.Error(), "\n"+tryNotAllowed) {
				t.Fatalf("CanBuy = %v, want an error that ends with %q", err, tryNotAllowed)
			}
			_, err = p.BuyNumber(t.Context(), numFree, hookURL, "order-1")
			var be *sms.BuyError
			if !errors.As(err, &be) || !be.Refused || be.Code != "not_allowed" {
				t.Fatalf("BuyNumber = %v, want a BuyError with Refused and the code not_allowed", err)
			}
			if n := rt.n.Load(); n != 0 {
				t.Fatalf("the network got %d requests, want none", n)
			}
		})
	}
	allowed := []struct {
		name string
		env  string
		in   twilio.Env
		opt  func(http.RoundTripper) twilio.Option
	}{
		{"WithTransport in dev", "dev", creds, twilio.WithTransport},
		{"WithTransport in test", "test", creds, twilio.WithTransport},
		{"WithTransport in production", "production", creds, twilio.WithTransport},
		{"WithTransport with an empty environment", "", creds, twilio.WithTransport},
		{"a loopback base in dev", "dev", withBase("http://127.0.0.1:8089"), twilio.WithNetwork},
		{"localhost in test", "test", withBase("http://localhost:8089"), twilio.WithNetwork},
		{"::1 in dev", "dev", withBase("http://[::1]:8089"), twilio.WithNetwork},
		{"the fakes on a loopback host in dev", "dev", twilio.Env{DevFakes: "http://127.0.0.1:8089"}, twilio.WithNetwork},
		{"the vendor in production", "production", creds, twilio.WithNetwork},
	}
	for _, c := range allowed {
		t.Run("allowed/"+c.name, func(t *testing.T) {
			t.Parallel()
			rt := &counter{}
			p, err := twilio.New(config.Base{Env: c.env}, c.in, c.opt(rt))
			if err != nil {
				t.Fatal(err)
			}
			if err := p.CanBuy(); err != nil {
				t.Fatalf("CanBuy = %v, want nil", err)
			}
			got, err := p.BuyNumber(t.Context(), numFree, hookURL, "order-1")
			if err != nil || got.ProviderID == "" {
				t.Fatalf("BuyNumber = %+v, %v, want a number", got, err)
			}
			if n := rt.n.Load(); n != 1 {
				t.Fatalf("the network got %d requests, want 1", n)
			}
		})
	}
}
