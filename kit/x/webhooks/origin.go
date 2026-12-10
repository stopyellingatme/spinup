package webhooks

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/stopyellingatme/spinup/kit/config"
)

// Origin returns the external origin. value is WEBHOOK_ORIGIN, and publicOrigin is PUBLIC_ORIGIN.
//
// A set value wins. With no value, dev uses http://localhost:<cfg.Port>, and
// each other environment uses publicOrigin. The origin is a scheme and a host,
// with an optional port, and with no path, no query, and no trailing slash.
// Outside dev the scheme is https (ADR 0044 section 8).
func Origin(cfg config.Base, value, publicOrigin string) (string, error) {
	dev := cfg.Env == "dev"
	if value != "" {
		return checkOrigin("WEBHOOK_ORIGIN", value, dev)
	}
	if dev {
		port := cfg.Port
		if port <= 0 {
			port = 8080
		}
		return fmt.Sprintf("http://localhost:%d", port), nil
	}
	if publicOrigin == "" {
		return "", errors.New("webhooks: the external origin is not set: WEBHOOK_ORIGIN and PUBLIC_ORIGIN are empty.\nTry: set PUBLIC_ORIGIN to the https origin of the app, or set WEBHOOK_ORIGIN")
	}
	return checkOrigin("PUBLIC_ORIGIN", publicOrigin, dev)
}

// checkOrigin checks the value of the variable name (ADR 0044 section 8.2).
func checkOrigin(name, value string, dev bool) (string, error) {
	fail := func(why string) (string, error) {
		return "", fmt.Errorf("webhooks: %s %q is not a valid external origin: %s.\nTry: set %s to a scheme and a host with an optional port, for example https://app.example.com", name, value, why, name)
	}
	u, err := url.Parse(value)
	switch {
	case err != nil:
		return fail("it is not a URL")
	case u.Scheme != "http" && u.Scheme != "https":
		return fail("the scheme is not http or https")
	case u.Scheme != "https" && !dev:
		return fail("the scheme is not https outside dev")
	case u.Host == "" || u.Hostname() == "" || u.Opaque != "":
		return fail("it has no host")
	case u.User != nil:
		return fail("it has a user")
	case u.Path != "" || u.RawPath != "":
		return fail("it has a path or a trailing slash")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(value, "?#"):
		return fail("it has a query or a fragment")
	}
	return value, nil
}

// URL returns the address that the vendor of source calls: <origin>/api/webhooks/<source>.
func (m *Module) URL(source string) (string, error) {
	if m.bindings[source] == nil {
		return "", fmt.Errorf("webhooks: no binding has the source %q.\nTry: use one of the sources: %s", source, strings.Join(m.names, ", "))
	}
	if m.origin == "" {
		return "", errors.New("webhooks: the module has no external origin.\nTry: pass webhooks.WithOrigin to webhooks.New, with the value of webhooks.Origin (WEBHOOK_ORIGIN)")
	}
	return m.origin + "/api/webhooks/" + source, nil
}

// Env holds the variables of the module. Load it with config.Load.
type Env struct {
	Origin        string `env:"WEBHOOK_ORIGIN"`
	MaxBody       int    `env:"WEBHOOKS_MAX_BODY" default:"1048576"`
	RetentionDays int    `env:"WEBHOOKS_RETENTION_DAYS" default:"30"`
}

// Options checks the values and returns WithOrigin, WithMaxBody, and WithRetention for them.
func (e Env) Options(cfg config.Base, publicOrigin string) ([]Option, error) {
	if e.MaxBody < minMaxBody || e.MaxBody > maxMaxBody {
		return nil, fmt.Errorf("webhooks: WEBHOOKS_MAX_BODY %d is outside the range %d to %d.\nTry: set WEBHOOKS_MAX_BODY to a number of bytes from %d to %d, or remove it for the default 1048576",
			e.MaxBody, minMaxBody, maxMaxBody, minMaxBody, maxMaxBody)
	}
	if e.RetentionDays < 0 || e.RetentionDays > 3650 {
		return nil, fmt.Errorf("webhooks: WEBHOOKS_RETENTION_DAYS %d is outside the range 0 to 3650.\nTry: set WEBHOOKS_RETENTION_DAYS to a number of days from 0 to 3650, or remove it for the default 30", e.RetentionDays)
	}
	origin, err := Origin(cfg, e.Origin, publicOrigin)
	if err != nil {
		return nil, err
	}
	return []Option{
		WithOrigin(origin),
		WithMaxBody(int64(e.MaxBody)),
		WithRetention(time.Duration(e.RetentionDays) * 24 * time.Hour),
	}, nil
}
