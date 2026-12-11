package ops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"

	run "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/ui"
)

// sslEnvironment lists the supported options with documented libpq environment variables.
var sslEnvironment = map[string]string{
	"sslmode": "PGSSLMODE", "sslcert": "PGSSLCERT", "sslkey": "PGSSLKEY",
	"sslrootcert": "PGSSLROOTCERT", "sslcrl": "PGSSLCRL", "sslcrldir": "PGSSLCRLDIR",
	"sslsni": "PGSSLSNI", "sslcompression": "PGSSLCOMPRESSION", "sslcertmode": "PGSSLCERTMODE",
	"sslnegotiation": "PGSSLNEGOTIATION", "ssl_min_protocol_version": "PGSSLMINPROTOCOLVERSION",
	"ssl_max_protocol_version": "PGSSLMAXPROTOCOLVERSION", "connect_timeout": "PGCONNECT_TIMEOUT",
}

type databaseTarget struct {
	database    string
	local       bool
	sslPassword string
	env         []string
	secrets     []string
}

func targetError(why string) error {
	return &ui.Error{
		What: "Cannot use the database target", Why: why,
		Try: "pass a PostgreSQL URL with one host, a database name, and supported SSL or connect_timeout parameters",
	}
}

// parseDatabaseTarget never retains parser errors or the URL in an error.
func parseDatabaseTarget(raw string) (*databaseTarget, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return nil, targetError("the URL is not a valid PostgreSQL URL")
	}
	host := u.Hostname()
	if host == "" || strings.ContainsAny(host, ",/\\ \t\r\n%[]\x00") || strings.Contains(raw, "#") {
		return nil, targetError("the URL must identify one host without a fragment")
	}
	if strings.Contains(host, ":") {
		address, err := netip.ParseAddr(host)
		if err != nil || !address.Is6() || !strings.HasPrefix(u.Host, "[") {
			return nil, targetError("an IPv6 host must be a valid address inside brackets")
		}
	}
	port := u.Port()
	if port == "" {
		if strings.HasSuffix(u.Host, ":") {
			return nil, targetError("the port is empty")
		}
		port = "5432"
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return nil, targetError("the port must be an integer from 1 to 65535")
	}
	database := strings.TrimPrefix(u.Path, "/")
	if database == "" || strings.ContainsRune(database, 0) {
		return nil, targetError("the database name is empty or contains a null character")
	}
	values, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, targetError("the URL parameters are invalid")
	}
	t := &databaseTarget{
		database: database, secrets: []string{raw},
		local: host == "localhost" || host == "127.0.0.1" || host == "::1",
	}
	// ReplaceEnv prevents inherited PG settings from changing this target.
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(strings.ToUpper(key), "PG") {
			t.env = append(t.env, entry)
		}
	}
	t.env = append(t.env, "PGHOST="+host, "PGPORT="+port, "PGPASSFILE="+os.DevNull)
	if u.User != nil {
		user := u.User.Username()
		password, _ := u.User.Password()
		if strings.ContainsRune(user, 0) || strings.ContainsRune(password, 0) {
			return nil, targetError("the credentials contain a null character")
		}
		t.env = append(t.env, "PGUSER="+user, "PGPASSWORD="+password)
		t.secrets = append(t.secrets, user, password)
	}
	for key, entries := range values {
		envKey, ok := sslEnvironment[key]
		if (!ok && key != "sslpassword") || len(entries) != 1 || entries[0] == "" || strings.ContainsRune(entries[0], 0) {
			return nil, targetError("a URL parameter is unsupported, repeated, empty, or contains a null character")
		}
		if key == "sslpassword" {
			// A service value occupies one line. libpq trims its surrounding whitespace.
			if strings.ContainsAny(entries[0], "\r\n") || strings.TrimSpace(entries[0]) != entries[0] {
				return nil, targetError("the SSL password cannot be represented in a libpq service file")
			}
			t.sslPassword = entries[0]
			t.secrets = append(t.secrets, entries[0])
			continue
		}
		t.env = append(t.env, envKey+"="+entries[0])
	}
	sort.Strings(t.env)
	return t, nil
}

// selectDatabaseTarget applies guards only to an explicitly selected environment.
// A nil target preserves the Compose path.
func selectDatabaseTarget(o Options, config *project.Config, what, action string, destructive bool) (*databaseTarget, error) {
	if o.DatabaseURL == "" {
		return nil, guardLocal(o, config, what, action, destructive)
	}
	t, err := parseDatabaseTarget(o.DatabaseURL)
	if err != nil {
		return nil, err
	}
	var env project.Env
	if o.Env != "" {
		env, err = config.ResolveEnv(o.Env)
		if err != nil {
			return nil, &ui.Error{What: "Cannot use the database target", Why: "the selected environment is not declared", Try: "pass --env with a declared environment name"}
		}
	}
	if (!t.local || env.Protected || o.Env == "production") && !o.AllowProduction {
		return nil, &ui.Error{
			What: "Cannot use the database target because it is protected or is not local",
			Try:  "verify the target, then pass --allow-production.",
		}
	}
	// The deployment host does not describe the explicit database target.
	env.Host = "explicit database target"
	if err := project.ConfirmProtected(env, action, o.confirm()); err != nil {
		return nil, &ui.Error{
			What: "Cannot use the database target", Why: "the protected environment confirmation failed",
			Try: "pass --confirm-env with the selected environment name, or confirm in a terminal",
		}
	}
	return t, nil
}

func (t *databaseTarget) command(root, tool string) run.Cmd {
	args := []string{"--format=custom", "--no-password"}
	if tool == "pg_restore" {
		args = []string{"--clean", "--if-exists", "--no-owner", "--no-acl", "--single-transaction", "--exit-on-error", "--no-password"}
	}
	// A quoted value prevents a database name from becoming connection options.
	quoted := strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(t.database)
	args = append(args, "--dbname=dbname='"+quoted+"'")
	return run.Cmd{Name: tool, Args: args, Dir: root, Env: t.env, ReplaceEnv: true}
}

func (t *databaseTarget) print(w io.Writer, c run.Cmd, redirect string) error {
	if t != nil {
		database := strings.TrimPrefix(c.Args[len(c.Args)-1], "--dbname=")
		c.Redact = append([]string{database}, t.secrets...)
	}
	return printCmd(w, c, redirect)
}

// runDatabase suppresses direct client diagnostics because they can contain credentials.
// Dump stdout stays byte-exact. Text redaction would damage a binary archive.
func runDatabase(ctx context.Context, runner run.Runner, c run.Cmd, t *databaseTarget, what string) error {
	if t != nil {
		if t.sslPassword != "" {
			// libpq has no environment variable for sslpassword.
			file, err := os.CreateTemp("", "spinup-pg-service-*")
			if err != nil {
				return sslFileError(what)
			}
			defer func() { _ = os.Remove(file.Name()) }()
			_, writeErr := fmt.Fprintf(file, "[spinup_copy]\nsslpassword=%s\n", t.sslPassword)
			closeErr := file.Close()
			if writeErr != nil || closeErr != nil {
				return sslFileError(what)
			}
			c.Env = append(append([]string{}, c.Env...), "PGSERVICE=spinup_copy", "PGSERVICEFILE="+file.Name())
		}
		c.Stderr = nil
		if c.Name == "pg_restore" {
			c.Stdout = nil
		}
	}
	_, err := runner.Run(ctx, c)
	if err == nil {
		return nil
	}
	if t == nil {
		return opError(what, err)
	}
	ue := &ui.Error{What: what, Why: "the PostgreSQL client command failed", Try: "verify the database target and the PostgreSQL client configuration, then retry"}
	var missing *run.NotFoundError
	var exit *run.ExitError
	switch {
	case errors.As(err, &missing):
		ue.Why = "the " + c.Name + " command was not found"
		ue.Try = "install matching PostgreSQL client tools, then retry"
	case errors.As(err, &exit):
		ue.Why = fmt.Sprintf("%s exited with status %d", c.Name, exit.Code)
		ue.Code = exit.Code
	}
	// Do not wrap the original error. It can retain raw client diagnostics.
	return ue
}

func sslFileError(what string) error {
	return &ui.Error{What: what, Why: "the private SSL settings file could not be written", Try: "check access to the temporary directory, then retry"}
}
