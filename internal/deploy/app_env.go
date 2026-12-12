package deploy

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// ComposeEnvNames lists the variables that the deploy pack controls (ADR 0058).
// The OTEL_ prefix and the _FILE suffix are also reserved.
var ComposeEnvNames = []string{
	"SPINUP_ENV", "SPINUP_BEHAVIOR_VERSION", "SPINUP_COLOR", "PUBLIC_ORIGIN",
	"DATABASE_URL", "SPINUP_API_REPLICAS", "TENANT_DELETE_LIST", "SECRETS_DIR",
	"DATABASE_URL_FILE", "STRIPE_SECRET_KEY_FILE", "STRIPE_WEBHOOK_SECRET_FILE",
	"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_SERVICE_NAME", "OTEL_RESOURCE_ATTRIBUTES",
}

// PlainEnvNames lists the plain kit variables that match the secret pattern.
var PlainEnvNames = []string{"LLM_MAX_TOKENS_PER_DAY"}

var plainNamePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,127}$`)
var plainValuePattern = regexp.MustCompile(`^[A-Za-z0-9._:/@+=,%?&~-]*$`)
var secretNamePattern = regexp.MustCompile(`PASSWORD|SECRET|TOKEN|API_KEY|PRIVATE_KEY|DATA_KEYS`)

func plainValue(value any) (string, bool) {
	switch v := value.(type) {
	case string:
		return v, true
	case int64:
		return strconv.FormatInt(v, 10), true
	case bool:
		return strconv.FormatBool(v), true
	default:
		return "", false
	}
}

// ValidateEnv checks plain values and their overlap with secret names.
// It reports each error without a value from the file or the secrets.
func ValidateEnv(env string, values map[string]any, secrets map[string]string) error {
	var failures []error
	for _, name := range sortedEnvNames(values) {
		value, scalar := plainValue(values[name])
		why, try := "", ""
		switch {
		case !plainNamePattern.MatchString(name):
			why, try = "the name must match ^[A-Z][A-Z0-9_]{0,127}$", "correct the variable name"
		case strings.HasSuffix(name, "_FILE"):
			why, try = "the name points at a file owned by the secrets path", "use spinup secrets set --env "+env+" "+strings.TrimSuffix(name, "_FILE")+" without the suffix"
		case slices.Contains(ComposeEnvNames, name) || strings.HasPrefix(name, "OTEL_"):
			why, try = "spinup deploy sets this variable", "remove the variable: spinup deploy sets it"
		case secretNamePattern.MatchString(name) && !slices.Contains(PlainEnvNames, name):
			why, try = "the name identifies a secret", "spinup secrets set --env "+env+" "+name
		case hasSecretName(secrets, name):
			why, try = "the name also exists in secrets/"+env+".enc.yaml", "remove the variable from [env] or from the secrets"
		case env == "production" && strings.HasSuffix(name, "_API_BASE"):
			why, try = "an API base is for tests only", "remove the variable: an API base is for tests only"
		case !scalar:
			why, try = "the value type must be a string, integer, or boolean", "use a string, integer, or boolean in [env]"
		case len(value) > 4096 || !plainValuePattern.MatchString(value):
			why, try = "the value must use the permitted characters and at most 4096 bytes", "use letters, digits, or ._:/@+=,%?&~- without spaces or quotes"
		}
		if why != "" {
			failures = append(failures, fmt.Errorf("deploy/environments/%s.toml: %s: %s\nTry: %s", env, name, why, try))
		}
	}
	return errors.Join(failures...)
}

func hasSecretName(secrets map[string]string, name string) bool {
	_, ok := secrets[name]
	return ok
}

func sortedEnvNames(values map[string]any) []string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func appEnv(env string, values map[string]any) ([]byte, error) {
	if err := ValidateEnv(env, values, nil); err != nil {
		return nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Written by spinup deploy from deploy/environments/%s.toml. It holds no secret.\n", env)
	for _, name := range sortedEnvNames(values) {
		value, _ := plainValue(values[name])
		fmt.Fprintf(&b, "%s=%s\n", name, value)
	}
	return []byte(b.String()), nil
}

// ComposeReadsAppEnv reports whether api reads app.env, including Compose long syntax.
func ComposeReadsAppEnv(data []byte) bool {
	var doc struct {
		Services map[string]struct {
			EnvFile any `yaml:"env_file"`
		}
	}
	if yaml.Unmarshal(data, &doc) != nil {
		return false
	}
	files := doc.Services["api"].EnvFile
	if s, ok := files.(string); ok {
		return s == "app.env"
	}
	entries, ok := files.([]any)
	if !ok {
		return false
	}
	for _, entry := range entries {
		if entry == "app.env" {
			return true
		}
		if long, ok := entry.(map[string]any); ok && long["path"] == "app.env" {
			return true
		}
	}
	return false
}

// CheckAppEnvCompose prevents a deploy that would discard the plain values.
func CheckAppEnvCompose(data []byte, values map[string]any) error {
	if len(values) > 0 && !ComposeReadsAppEnv(data) {
		return errors.New("deploy/compose.yml does not read app.env, so the values of [env] would be lost\nTry: run spinup upgrade to get the current deploy pack")
	}
	return nil
}
