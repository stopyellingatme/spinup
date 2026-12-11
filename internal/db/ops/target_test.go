package ops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	run "github.com/stopyellingatme/spinup/internal/exec"
)

func TestExplicitTargetParsing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, target string
		valid        bool
	}{
		{"short scheme", "postgres://localhost/copy", true},
		{"long scheme", "postgresql://user:secret@localhost:5433/copy", true},
		{"ipv4", "postgres://127.0.0.1/copy", true},
		{"ipv6", "postgres://[::1]:5433/copy", true},
		{"SSL password", "postgres://localhost/copy?sslpassword=key-secret", true},
		{"escaped name", "postgres://localhost/a%27%5Cb%20host%3Dother", true},
		{"url name", "postgres://localhost/postgres%3A%2F%2Fother%2Fcopy", true},
		{"wrong scheme", "https://user:secret@localhost/copy", false},
		{"missing host", "postgres:///copy", false},
		{"missing name", "postgres://localhost", false},
		{"empty name", "postgres://localhost/", false},
		{"bad escape", "postgres://user:secret@localhost/%zz", false},
		{"bad query escape", "postgres://localhost/copy?sslmode=%zz", false},
		{"query separator", "postgres://localhost/copy?sslmode=require;host=other", false},
		{"multiple hosts", "postgres://localhost,other/copy", false},
		{"encoded hosts", "postgres://localhost%2Cother/copy", false},
		{"multiple ipv6 hosts", "postgres://[::1],[::1]/copy", false},
		{"invalid bracketed host", "postgres://[localhost]/copy", false},
		{"invalid colon host", "postgres://localhost:5433:5434/copy", false},
		{"unbracketed ipv6", "postgres://::1/copy", false},
		{"socket host", "postgres://%2Ftmp/copy", false},
		{"invalid port", "postgres://localhost:bad/copy", false},
		{"large port", "postgres://localhost:65536/copy", false},
		{"zero port", "postgres://localhost:0/copy", false},
		{"empty port", "postgres://localhost:/copy", false},
		{"fragment", "postgres://localhost/copy#secret", false},
		{"nul name", "postgres://localhost/copy%00", false},
		{"nul password", "postgres://user:secret%00@localhost/copy", false},
		{"duplicate ssl", "postgres://localhost/copy?sslmode=require&sslmode=disable", false},
		{"empty parameter", "postgres://localhost/copy?sslmode=", false},
		{"SSL password line break", "postgres://localhost/copy?sslpassword=secret%0Ahost%3Dother", false},
		{"SSL password whitespace", "postgres://localhost/copy?sslpassword=%20secret", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := newProject(t, "", map[string]string{})
			var out bytes.Buffer
			fake := &run.Fake{}
			err := Dump(context.Background(), Options{Dir: root, DatabaseURL: tc.target, AllowProduction: true, DryRun: true, Out: &out}, fake, "")
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, error=%v", tc.valid, err)
			}
			if err != nil {
				assertTargetError(t, err, tc.target, "secret", "%zz")
			}
			if tc.valid && (!strings.HasPrefix(out.String(), "pg_dump --format=custom --no-password ") || !strings.Contains(out.String(), "--dbname=")) {
				t.Fatal("dry-run omitted the database argument")
			}
			if strings.Contains(out.String(), tc.target) || strings.Contains(out.String(), "secret") {
				t.Fatal("target credentials appeared in the display")
			}
			if len(fake.Calls()) != 0 {
				t.Fatal("dry-run invoked a command")
			}
			if _, err := os.Stat(filepath.Join(root, ".spinup")); !os.IsNotExist(err) {
				t.Fatal("dry-run created dump files")
			}
		})
	}
}

func TestExplicitTargetRejectsParameters(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"host", "hostaddr", "port", "dbname", "service", "user", "password", "passfile", "options", "application_name", "target_session_attrs", "unknown"} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			root := newProject(t, "", map[string]string{})
			fake := &run.Fake{}
			target := "postgres://user:secret@localhost/copy?" + key + "=hidden-value"
			err := Dump(context.Background(), Options{Dir: root, DatabaseURL: target, Out: io.Discard}, fake, "")
			if err == nil {
				t.Fatal("unsupported parameter was accepted")
			}
			assertTargetError(t, err, target, "secret", "hidden-value")
			if len(fake.Calls()) != 0 {
				t.Fatal("invalid target invoked a command")
			}
		})
	}
}

func TestExplicitTargetGuards(t *testing.T) {
	t.Parallel()
	const config = "default_env='production'\n[env.production]\n[env.preview]\nprotected=true\n[env.dev]\n"
	for _, tc := range []struct {
		name, host, env, confirm, input string
		allow, yes, ci, interactive     bool
		want                            string
	}{
		{name: "localhost", host: "localhost"},
		{name: "ipv4", host: "127.0.0.1"},
		{name: "ipv6", host: "[::1]"},
		{name: "remote", host: "db.invalid", want: "protected or is not local"},
		{name: "other loopback", host: "127.0.0.2", want: "protected or is not local"},
		{name: "mapped ipv6", host: "[::ffff:127.0.0.1]", want: "protected or is not local"},
		{name: "suffix", host: "localhost.invalid", want: "protected or is not local"},
		{name: "yes cannot allow", host: "db.invalid", yes: true, ci: true, want: "protected or is not local"},
		{name: "remote allowed", host: "db.invalid", allow: true},
		{name: "production", host: "localhost", env: "production", want: "protected or is not local"},
		{name: "production allowed", host: "localhost", env: "production", allow: true},
		{name: "protected", host: "localhost", env: "preview", confirm: "preview", want: "protected or is not local"},
		{name: "protected needs confirmation", host: "localhost", env: "preview", allow: true, yes: true, want: "--confirm-env"},
		{name: "protected confirmed", host: "localhost", env: "preview", allow: true, confirm: "preview"},
		{name: "protected wrong confirmation", host: "localhost", env: "preview", allow: true, confirm: "secret", want: "--confirm-env"},
		{name: "protected CI", host: "localhost", env: "preview", allow: true, yes: true, ci: true},
		{name: "protected prompt", host: "localhost", env: "preview", allow: true, interactive: true, input: "preview\n"},
		{name: "protected prompt mismatch", host: "localhost", env: "preview", allow: true, interactive: true, input: "other\n", want: "confirmation"},
		{name: "unknown environment", host: "localhost", env: "absent", allow: true, want: "environment"},
	} {
		for _, restore := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/restore=%v", tc.name, restore), func(t *testing.T) {
				t.Parallel()
				root := newProject(t, config, map[string]string{"in.dump": "PGDMP"})
				var out bytes.Buffer
				fake := &run.Fake{}
				o := Options{Dir: root, DatabaseURL: "postgres://user:secret@" + tc.host + "/copy", AllowProduction: tc.allow,
					Env: tc.env, ConfirmName: tc.confirm, Yes: tc.yes, CI: tc.ci, Interactive: tc.interactive,
					In: strings.NewReader(tc.input), Out: &out, DryRun: true}
				var err error
				if restore {
					// The restore confirmation remains independent of the target guards.
					o.Yes = true
					err = Restore(context.Background(), o, fake, filepath.Join(root, "in.dump"))
				} else {
					err = Dump(context.Background(), o, fake, "")
				}
				if tc.want == "" && err != nil {
					t.Fatal(errorText(err))
				}
				if tc.want != "" && (err == nil || !strings.Contains(errorText(err), tc.want)) {
					t.Fatalf("error=%v, want %q", err, tc.want)
				}
				if err != nil {
					assertTargetError(t, err, o.DatabaseURL, "secret")
				}
				if len(fake.Calls()) != 0 {
					t.Fatal("dry-run invoked a command")
				}
			})
		}
	}
}

func TestExplicitTargetRestoreNeedsYes(t *testing.T) {
	t.Parallel()
	root := newProject(t, "", map[string]string{"in.dump": "PGDMP"})
	err := Restore(context.Background(), Options{Dir: root, DatabaseURL: "postgres://localhost/copy", DryRun: true}, &run.Fake{}, filepath.Join(root, "in.dump"))
	if err == nil || !strings.Contains(errorText(err), "--yes") {
		t.Fatalf("error=%v", err)
	}
}

func TestExplicitTargetCommands(t *testing.T) {
	// PG variables from the parent must not redirect the selected target.
	for _, key := range []string{"PGHOST", "PGHOSTADDR", "PGPORT", "PGDATABASE", "PGUSER", "PGPASSWORD", "PGSERVICE", "PGSERVICEFILE", "PGPASSFILE", "PGOPTIONS", "PGSSLMODE", "PGCONNECT_TIMEOUT", "PGSYSCONFDIR"} {
		t.Setenv(key, "inherited-value")
	}
	t.Setenv("DATABASE_URL", "postgres://other.invalid/other")
	t.Setenv("COPY_TEST_VALUE", "preserved")
	ssl := map[string]string{
		"sslmode": "verify-full", "sslcert": "/safe/client.crt", "sslkey": "/safe/client.key",
		"sslrootcert": "/safe/root.crt", "sslcrl": "/safe/revoked.crl", "sslcrldir": "/safe/revoked",
		"sslsni": "1", "sslcompression": "0", "ssl_min_protocol_version": "TLSv1.2",
		"ssl_max_protocol_version": "TLSv1.3", "sslnegotiation": "postgres", "sslcertmode": "require", "connect_timeout": "5",
	}
	query := url.Values{}
	for key, value := range ssl {
		query.Set(key, value)
	}
	const database = "copy'\\ host=other dbname=other postgres://other/other"
	target := "postgresql://copy_user:secret@127.0.0.1:5433/" + url.PathEscape(database) + "?" + query.Encode()
	root := newProject(t, "", map[string]string{"in.dump": "PGDMP-in"})
	var out bytes.Buffer
	fake := &run.Fake{}
	fake.Expect("pg_dump").Return("PGDMP-secret", "", 0)
	fake.Expect("pg_restore").Return("", "", 0)
	o := Options{Dir: root, DatabaseURL: target, Yes: true, Out: &out, ErrOut: &out}
	file := filepath.Join(root, "out.dump")
	if err := Dump(context.Background(), o, fake, file); err != nil {
		t.Fatal(err)
	}
	if err := Restore(context.Background(), o, fake, filepath.Join(root, "in.dump")); err != nil {
		t.Fatal(err)
	}
	fake.AssertDone(t)
	calls := fake.Calls()
	dbArg := "--dbname=dbname='copy\\'\\\\ host=other dbname=other postgres://other/other'"
	wantArgs := [][]string{
		{"--format=custom", "--no-password", dbArg},
		{"--clean", "--if-exists", "--no-owner", "--no-acl", "--single-transaction", "--exit-on-error", "--no-password", dbArg},
	}
	for i, c := range calls {
		if c.Dir != root || !c.ReplaceEnv || !reflect.DeepEqual(c.Args, wantArgs[i]) {
			t.Fatalf("unexpected arguments or environment mode for %s", c.Name)
		}
		env := environmentMap(c.Env)
		for key, value := range map[string]string{"PGHOST": "127.0.0.1", "PGPORT": "5433", "PGUSER": "copy_user", "PGPASSWORD": "secret", "PGPASSFILE": os.DevNull, "COPY_TEST_VALUE": "preserved"} {
			if env[key] != value {
				t.Errorf("%s=%q, want %q", key, env[key], value)
			}
		}
		for _, entry := range c.Env {
			if strings.Contains(entry, "inherited-value") {
				t.Fatal("an inherited PG variable survived")
			}
		}
		for _, key := range []string{"PGHOSTADDR", "PGDATABASE", "PGSERVICE", "PGOPTIONS"} {
			if _, ok := env[key]; ok {
				t.Errorf("unexpected %s", key)
			}
		}
		for key, value := range ssl {
			envKey := "PG" + strings.ToUpper(strings.ReplaceAll(key, "_", ""))
			if key == "connect_timeout" {
				envKey = "PGCONNECT_TIMEOUT"
			}
			if env[envKey] != value {
				t.Errorf("%s=%q, want %q", envKey, env[envKey], value)
			}
		}
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "PGDMP-secret" {
		t.Fatalf("archive changed: %q, %v", data, err)
	}
	info, err := os.Stat(file)
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("archive permissions: %v, %v", info, err)
	}
	if calls[1].Stdin == nil {
		t.Fatal("restore did not receive the archive through stdin")
	}
}

func TestExplicitTargetFailureRedaction(t *testing.T) {
	t.Parallel()
	const target = "postgres://copy_user:secret@localhost/copy"
	for _, tool := range []string{"pg_dump", "pg_restore"} {
		for _, failure := range []error{
			&run.NotFoundError{Name: tool},
			&run.ExitError{Cmd: target, Code: 7, StderrTail: "secret " + target},
			errors.New("parser text secret " + target),
		} {
			t.Run(fmt.Sprintf("%s/%T", tool, failure), func(t *testing.T) {
				t.Parallel()
				root := newProject(t, "", map[string]string{"out.dump": "old", "in.dump": "PGDMP"})
				var out bytes.Buffer
				fake := &run.Fake{}
				fake.Expect(tool).Return("secret "+target, "parser text secret "+target, 0).Fail(failure)
				o := Options{Dir: root, DatabaseURL: target, Yes: true, Out: &out, ErrOut: &out}
				var err error
				if tool == "pg_dump" {
					err = Dump(context.Background(), o, fake, filepath.Join(root, "out.dump"))
				} else {
					err = Restore(context.Background(), o, fake, filepath.Join(root, "in.dump"))
				}
				if err == nil {
					t.Fatal("failure returned success")
				}
				assertTargetError(t, err, target, "secret", "parser text")
				if out.Len() != 0 {
					t.Fatal("failed command exposed tool output")
				}
				var missing *run.NotFoundError
				if errors.As(failure, &missing) && !strings.Contains(errorText(err), "matching PostgreSQL client tools") {
					t.Fatalf("missing tool guidance: %s", errorText(err))
				}
				data, _ := os.ReadFile(filepath.Join(root, "out.dump"))
				if string(data) != "old" {
					t.Fatal("failed command replaced the existing dump")
				}
				entries, _ := os.ReadDir(root)
				for _, entry := range entries {
					if strings.HasPrefix(entry.Name(), ".dump-") {
						t.Fatal("failed command retained a temporary dump")
					}
				}
			})
		}
	}
}

type targetRecordingRunner func(context.Context, run.Cmd) (run.Result, error)

func (f targetRecordingRunner) Run(ctx context.Context, c run.Cmd) (run.Result, error) {
	return f(ctx, c)
}

func TestExplicitTargetSSLPassword(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("fail=%v", fail), func(t *testing.T) {
			t.Parallel()
			root := newProject(t, "", map[string]string{})
			var serviceFile string
			runner := targetRecordingRunner(func(_ context.Context, c run.Cmd) (run.Result, error) {
				env := environmentMap(c.Env)
				serviceFile = env["PGSERVICEFILE"]
				data, err := os.ReadFile(serviceFile)
				if err != nil || string(data) != "[spinup_copy]\nsslpassword=key-secret\n" || env["PGSERVICE"] != "spinup_copy" {
					t.Fatalf("private SSL service is invalid: %v", err)
				}
				info, err := os.Stat(serviceFile)
				if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
					t.Fatal("SSL service file is not private")
				}
				if strings.Contains(c.String(), "key-secret") || strings.Contains(c.String(), serviceFile) {
					t.Fatal("command display contains SSL credentials")
				}
				if fail {
					return run.Result{}, errors.New("key-secret")
				}
				_, err = io.WriteString(c.Stdout, "PGDMP-key-secret")
				return run.Result{}, err
			})
			o := Options{Dir: root, DatabaseURL: "postgres://localhost/copy?sslpassword=key-secret", Out: io.Discard}
			err := Dump(context.Background(), o, runner, "")
			if (err != nil) != fail {
				t.Fatalf("fail=%v, error=%v", fail, err)
			}
			if err != nil {
				assertTargetError(t, err, "key-secret")
			}
			if serviceFile == "" {
				t.Fatal("runner did not receive a private SSL service")
			}
			if _, err := os.Stat(serviceFile); !os.IsNotExist(err) {
				t.Fatal("SSL service file remained after the command")
			}
		})
	}
}

func environmentMap(entries []string) map[string]string {
	values := map[string]string{}
	for _, entry := range entries {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	return values
}

func assertTargetError(t *testing.T, err error, secrets ...string) {
	t.Helper()
	if !strings.Contains(errorText(err), "Try:") {
		t.Fatal("target error has no recovery instruction")
	}
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		for _, secret := range secrets {
			if secret != "" && strings.Contains(errorText(cause), secret) {
				t.Fatal("target error retained sensitive text")
			}
		}
	}
}
