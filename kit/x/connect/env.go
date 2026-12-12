package connect

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strings"

	"github.com/stopyellingatme/spinup/kit/config"
)

// DevClientID and DevClientSecret are the credentials that the generic provider and the fake use in dev.
const (
	DevClientID     = "dev-fake-client"
	DevClientSecret = "dev-fake-secret"
)

// namePattern is the form of a provider name (ADR 0049 section 3).
var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// ProviderEnv holds the variables of one provider. Each print form hides the client secret.
type ProviderEnv struct {
	ClientID     string
	ClientSecret string
	APIBase      string
	DevFakes     string
}

// String prints the variables with the client secret hidden.
func (e ProviderEnv) String() string {
	secret := "empty"
	if e.ClientSecret != "" {
		secret = "set"
	}
	return fmt.Sprintf("connect.ProviderEnv(client_id=%q, client_secret=%s, api_base=%q, dev_fakes=%q)", e.ClientID, secret, e.APIBase, e.DevFakes)
}

// GoString prints the same text as String.
func (e ProviderEnv) GoString() string { return e.String() }

// LogValue prints the same text as String.
func (e ProviderEnv) LogValue() slog.Value { return slog.StringValue(e.String()) }

// Format prints the same text as String for each verb.
func (e ProviderEnv) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(e.String())) }

// MarshalJSON writes the text of String, so a JSON log holds no secret.
func (e ProviderEnv) MarshalJSON() ([]byte, error) { return json.Marshal(e.String()) }

// envName returns CONNECT_<NAME>_<suffix>.
func envName(name, suffix string) string {
	return "CONNECT_" + strings.ToUpper(name) + "_" + suffix
}

// LoadEnv reads CONNECT_<NAME>_CLIENT_ID, CONNECT_<NAME>_CLIENT_SECRET, CONNECT_<NAME>_API_BASE, and SPINUP_DEV_FAKES.
// Each CONNECT_ value can also come from NAME_FILE or SECRETS_DIR/NAME, as in kit/config.
// <NAME> is the provider name in upper case.
func LoadEnv(name string) (ProviderEnv, error) {
	if !namePattern.MatchString(name) {
		return ProviderEnv{}, fmt.Errorf("connect: the provider name %q is not valid, because a name is one path segment\nTry: use a name that matches %s, for example calendar", name, namePattern)
	}
	// The config loader also reads NAME_FILE and SECRETS_DIR/NAME, so a client secret
	// that the deploy mounts as a file works like the other secrets (ADR 0009).
	var v struct {
		ClientID     string `env:"CLIENT_ID"`
		ClientSecret string `env:"CLIENT_SECRET"`
		APIBase      string `env:"API_BASE"`
	}
	if err := config.LoadFromPrefix(&v, envName(name, ""), os.LookupEnv, os.ReadFile); err != nil {
		return ProviderEnv{}, fmt.Errorf("connect: cannot read the settings of the provider %s: %w\nTry: set %s, or %s_FILE, or put the file %s in SECRETS_DIR", name, err, envName(name, "CLIENT_SECRET"), envName(name, "CLIENT_SECRET"), envName(name, "CLIENT_SECRET"))
	}
	return ProviderEnv{
		ClientID:     strings.TrimSpace(v.ClientID),
		ClientSecret: strings.TrimSpace(v.ClientSecret),
		APIBase:      strings.TrimSpace(v.APIBase),
		DevFakes:     strings.TrimSpace(os.Getenv("SPINUP_DEV_FAKES")),
	}, nil
}
