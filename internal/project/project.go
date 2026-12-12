// Package project loads spinup configuration and resolves project environments.
package project

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/stopyellingatme/spinup/internal/services"
)

const (
	// ConfigFile is the project configuration file name.
	ConfigFile = "spinup.toml"
	// LockFile is the project lock file name.
	LockFile = "spinup.lock"
)

var (
	appNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	envNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// Env defines a deployment environment.
type Env struct {
	Name      string
	Host      string
	User      string
	PublicURL string `toml:"public_url"`
	Protected bool
	Port      int
	// Transport moves images to the host: "ssh" (default, docker save | docker load) or
	// "registry" (push, then pull by digest). See ADR 0009 §4.
	Transport string
	// HostKeys pins the SSH host keys of the VM ("ssh-ed25519 AAAA..."). Provisioning writes it
	// (ADR 0017). When it is empty, SSH uses known_hosts.
	HostKeys []string `toml:"host_keys"`
}

// Plugin defines a configured plugin.
type Plugin struct {
	Name    string
	Source  string
	Version string
}

// Config defines the spinup project configuration.
type Config struct {
	App struct {
		Name   string
		Module string
	} `toml:"app"`
	BehaviorVersion int      `toml:"behavior_version"`
	Modules         []string `toml:"modules"`
	// Auth declares the roles of the app.
	Auth struct {
		// Roles are the role names declared by the app.
		Roles []string `toml:"roles"`
		// AdminRole selects the administrator role.
		AdminRole string `toml:"admin_role"`
		// DefaultRole selects the role for new accounts.
		DefaultRole string `toml:"default_role"`
	} `toml:"auth"`
	// Flags declares the feature flags of the app (ADR 0029).
	Flags map[string]FlagDecl `toml:"flags"`
	// APIKeys declares the API key plans of the app (ADR 0030).
	APIKeys APIKeysDecl `toml:"apikeys"`
	// Billing declares the billing plans of the app (ADR 0032).
	Billing    BillingDecl `toml:"billing"`
	Monitoring struct {
		Profile      string
		HeartbeatURL string `toml:"heartbeat_url"`
		// AlertEmail receives Grafana email notifications.
		AlertEmail string `toml:"alert_email"`
		// SMTPHost identifies the SMTP relay address and port.
		SMTPHost string `toml:"smtp_host"`
		// SMTPUser identifies the SMTP relay user.
		SMTPUser string `toml:"smtp_user"`
		// SMTPFrom sets the sender of Grafana email notifications.
		SMTPFrom string `toml:"smtp_from"`
		// NtfyURL receives Grafana notifications through ntfy.
		NtfyURL string `toml:"ntfy_url"`
		// PrometheusRetention limits the age of stored metrics.
		PrometheusRetention string `toml:"prometheus_retention"`
		// PrometheusRetentionSize limits the disk space for stored metrics.
		PrometheusRetentionSize string `toml:"prometheus_retention_size"`
		// TempoRetention limits the age of stored traces.
		TempoRetention string `toml:"tempo_retention"`
	} `toml:"monitoring"`
	Backups struct {
		Retention string
		// Backend is "pgbackrest" (default) or "pgdump" (ADR 0011 §1).
		Backend string
		// ScheduleFull, ScheduleDiff, and ScheduleVerify are systemd OnCalendar values.
		ScheduleFull   string `toml:"schedule_full"`
		ScheduleDiff   string `toml:"schedule_diff"`
		ScheduleVerify string `toml:"schedule_verify"`
		// MaxAge is an optional Go duration from 1h to 87600h. Only the pgdump
		// backend supports it (ADR 0059 §5). Read it with BackupMaxAge.
		MaxAge string `toml:"max_age"`
	} `toml:"backups"`
	Maintenance struct {
		// Window is the maintenance window in UTC, such as "Sun 02:00-05:00". Empty means any time.
		Window string
	} `toml:"maintenance"`
	Envs       map[string]Env `toml:"env"`
	Plugins    []Plugin       `toml:"plugins"`
	DefaultEnv string         `toml:"default_env"`
	// Services are the sidecar services of the app (ADR 0022).
	Services []services.Service `toml:"services"`
	Extra    map[string]any     `toml:"-"`
	// Preserve explicit empty values so only omitted keys receive defaults.
	authAdminSet   bool
	authDefaultSet bool
}

// FindRoot finds the nearest parent directory containing spinup.toml.
func FindRoot(start string) (string, error) {
	path, err := filepath.Abs(start)
	if err != nil {
		return "", fmt.Errorf("resolve project directory %q: %w", start, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("inspect project directory %q: %w", path, err)
	}
	if !info.IsDir() {
		path = filepath.Dir(path)
	}
	for {
		info, err := os.Stat(filepath.Join(path, ConfigFile))
		if err == nil && !info.IsDir() {
			return path, nil
		}
		parent := filepath.Dir(path)
		if parent == path {
			break
		}
		path = parent
	}
	return "", fmt.Errorf("could not find %s from %q. Try: run this inside a spinup project, or pass --dir", ConfigFile, start)
}

// Load reads and parses a project configuration from root.
func Load(root string) (*Config, error) {
	data, err := os.ReadFile(filepath.Join(root, ConfigFile))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Join(root, ConfigFile), err)
	}
	return Parse(data)
}

// Parse decodes a spinup configuration document.
func Parse(data []byte) (*Config, error) {
	var config Config
	if err := toml.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("parse %s: %w", ConfigFile, err)
	}
	if config.Monitoring.Profile == "" {
		config.Monitoring.Profile = "lite"
	}
	var raw map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse %s extra keys: %w", ConfigFile, err)
	}
	if err := checkFlagFields(raw["flags"]); err != nil {
		return nil, err
	}
	if err := checkAPIKeysFields(raw["apikeys"]); err != nil {
		return nil, err
	}
	if err := checkBillingFields(raw["billing"]); err != nil {
		return nil, err
	}
	if auth, ok := raw["auth"].(map[string]any); ok {
		_, config.authAdminSet = auth["admin_role"]
		_, config.authDefaultSet = auth["default_role"]
	}
	for _, key := range []string{"app", "behavior_version", "modules", "monitoring", "backups", "maintenance", "env", "plugins", "default_env", "services", "auth", "flags", "apikeys", "billing"} {
		delete(raw, key)
	}
	config.Extra = raw
	return &config, nil
}

// EffectiveBehaviorVersion returns the behavior version that the running app receives.
// A missing or invalid value means version 1, the same default as the kit.
func (c *Config) EffectiveBehaviorVersion() int {
	if c == nil || c.BehaviorVersion < 1 {
		return 1
	}
	return c.BehaviorVersion
}

// Validate checks that a project configuration is complete and valid.
func (c *Config) Validate() error {
	if c == nil {
		return errors.New("validate project configuration: configuration is nil")
	}
	var problems []error
	if !appNamePattern.MatchString(c.App.Name) {
		problems = append(problems, fmt.Errorf("app name %q must match %s", c.App.Name, appNamePattern.String()))
	}
	if c.App.Module == "" {
		problems = append(problems, errors.New("app module must not be empty"))
	}
	if c.Monitoring.Profile != "lite" && c.Monitoring.Profile != "full" && c.Monitoring.Profile != "none" {
		problems = append(problems, fmt.Errorf("monitoring profile %q must be lite, full, or none", c.Monitoring.Profile))
	}
	if b := c.Backups.Backend; b != "" && b != "pgbackrest" && b != "pgdump" && b != "walg" {
		problems = append(problems, fmt.Errorf("backups backend %q must be pgbackrest, pgdump, or walg", b))
	}
	if _, err := c.BackupMaxAge(); err != nil {
		problems = append(problems, err)
	}
	envNames := make([]string, 0, len(c.Envs))
	for name := range c.Envs {
		envNames = append(envNames, name)
	}
	sort.Strings(envNames)
	for _, name := range envNames {
		if !envNamePattern.MatchString(name) {
			problems = append(problems, fmt.Errorf("environment name %q must match %s", name, envNamePattern.String()))
		}
		if t := c.Envs[name].Transport; t != "" && t != "ssh" && t != "registry" {
			problems = append(problems, fmt.Errorf("environment %q: transport %q must be ssh or registry", name, t))
		}
	}
	if c.DefaultEnv != "" {
		if _, ok := c.Envs[c.DefaultEnv]; !ok {
			problems = append(problems, fmt.Errorf("default environment %q does not exist", c.DefaultEnv))
		}
	}
	if err := services.Validate(c.Services, nil); err != nil {
		problems = append(problems, err)
	}
	if !slices.Contains(c.Modules, "auth") {
		for _, service := range c.Services {
			if service.AuthMode() == services.AuthSession {
				problems = append(problems, fmt.Errorf("service %q: auth = \"session\" needs the auth module, and this app does not have it. Try: run spinup module add auth (needs the web app), or set auth = \"none\"", service.Name))
			}
		}
	}
	if err := c.AuthRoles().Validate(); err != nil {
		problems = append(problems, err)
	}
	if err := c.FlagDecls().Validate(); err != nil {
		problems = append(problems, err)
	}
	if err := c.APIKeysConfig().Validate(); err != nil {
		problems = append(problems, err)
	}
	if err := c.BillingConfig().Validate(c.BillingContext()); err != nil {
		problems = append(problems, err)
	}
	return errors.Join(problems...)
}

// ResolveEnv resolves an explicit or implied environment.
func (c *Config) ResolveEnv(name string) (Env, error) {
	if c == nil {
		return Env{}, errors.New("resolve environment: configuration is nil")
	}
	if name == "" {
		name = c.DefaultEnv
		if name == "" && len(c.Envs) == 1 {
			for name = range c.Envs {
			}
		}
	}
	if env, ok := c.Envs[name]; ok && name != "" {
		env.Name = name
		return env, nil
	}
	names := make([]string, 0, len(c.Envs))
	for envName := range c.Envs {
		names = append(names, envName)
	}
	sort.Strings(names)
	return Env{}, fmt.Errorf("could not resolve environment %q. Valid environments: %s. Try: pass --env <name>", name, strings.Join(names, ", "))
}

// Confirm controls protected-environment confirmations.
type Confirm struct {
	In          io.Reader
	Out         io.Writer
	Interactive bool
	Yes         bool
	CI          bool
	// Name is the value of --confirm-env. It answers the typed confirmation
	// without a terminal when it equals the environment name.
	Name string
}

// ConfirmProtected confirms an action that targets a protected environment.
func ConfirmProtected(env Env, action string, c Confirm) error {
	if !env.Protected {
		return nil
	}
	if c.Name != "" {
		if c.Name != env.Name {
			return fmt.Errorf("cannot %s in protected environment %q: --confirm-env has the value %q. Try: pass --confirm-env %s", action, env.Name, c.Name, env.Name)
		}
		return nil
	}
	if c.Yes && c.CI {
		return nil
	}
	if !c.Interactive {
		return fmt.Errorf("cannot %s in protected environment %q. Try: pass --confirm-env %s, re-run in a terminal, or pass --yes in CI", action, env.Name, env.Name)
	}
	if c.In == nil {
		return errors.New("read confirmation: input is nil")
	}
	if c.Out == nil {
		return errors.New("write confirmation: output is nil")
	}
	if _, err := fmt.Fprintf(c.Out, `%s targets the protected environment %q (%s). Type the environment name to continue:`, action, env.Name, env.Host); err != nil {
		return fmt.Errorf("write confirmation: %w", err)
	}
	answer, err := bufio.NewReader(c.In).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read confirmation: %w", err)
	}
	answer = strings.TrimSuffix(answer, "\n")
	answer = strings.TrimSuffix(answer, "\r")
	if answer != env.Name {
		return errors.New("confirmation did not match")
	}
	return nil
}
