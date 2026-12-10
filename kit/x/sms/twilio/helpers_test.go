package twilio_test

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio/twiliofake"
)

// The numbers of the tests are from the range that is reserved for fiction.
// Each credential is a test value.
const (
	testSID    = "ACtest0000000000000000000000000001"
	testToken  = "test-auth-token-one"
	person     = "+15555550100"
	person2    = "+15555550101"
	person3    = "+15555550102"
	numA       = "+15555550111"
	numA2      = "+15555550112"
	numFree    = "+15555550131"
	hookOrigin = "https://hooks.example.test"
	hookURL    = hookOrigin + "/api/webhooks/twilio_sms"
	testBody   = "Synthetic reminder text"
)

// sendPath is the path of a send of the test account.
const sendPath = "/2010-04-01/Accounts/" + testSID + "/Messages.json"

var codePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_]{0,63}$`)

// newPair returns a fake and an adapter that talks to it with no socket. The fake has the number numA.
func newPair(t *testing.T) (*twiliofake.Fake, *twilio.Provider) {
	t.Helper()
	f := twiliofake.New(twiliofake.Options{AccountSID: testSID, AuthToken: testToken})
	f.AddNumber(numA, "")
	return f, newProvider(t, f.Transport())
}

// newProvider returns an adapter with the test credentials over rt.
func newProvider(t *testing.T, rt http.RoundTripper) *twilio.Provider {
	t.Helper()
	p, err := twilio.New(config.Base{Env: "production"}, twilio.Env{AccountSID: testSID, AuthToken: testToken}, twilio.WithTransport(rt))
	if err != nil {
		t.Fatal(err)
	}
	return p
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

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func configDev() config.Base { return config.Base{Env: "dev"} }
