package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDBTargetHelp(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"dump", "restore"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			code, out, errOut := run(t, "db", command, "--help")
			if code != 0 || errOut != "" {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errOut)
			}
			for _, flag := range []string{"--database-url string", "--allow-production", "--non-interactive", "--dry-run", "--yes"} {
				if !strings.Contains(out, flag) {
					t.Errorf("help lacks %q:\n%s", flag, out)
				}
			}
		})
	}
}

func TestDBTargetFlags(t *testing.T) {
	t.Setenv("CI", "")
	root := dbTargetProject(t)
	archive := filepath.Join(root, "copy.dump")
	for _, command := range []string{"dump", "restore"} {
		t.Run(command, func(t *testing.T) {
			for _, tc := range []struct {
				name, host, wantError string
				flags                 []string
			}{
				{name: "local", host: "127.0.0.1"},
				{name: "remote refused despite yes", host: "192.0.2.1", wantError: "--allow-production"},
				{name: "remote allowed", host: "192.0.2.1", flags: []string{"--allow-production"}},
				{name: "protected refused", host: "localhost", flags: []string{"--env", "secure"}, wantError: "--allow-production"},
				{name: "protected needs confirmation", host: "localhost", flags: []string{"--env", "secure", "--allow-production"}, wantError: "--confirm-env"},
				{name: "protected wrong confirmation", host: "localhost", flags: []string{"--env", "secure", "--allow-production", "--confirm-env", "local"}, wantError: "--confirm-env"},
				{name: "protected confirmed", host: "localhost", flags: []string{"--env", "secure", "--allow-production", "--confirm-env", "secure"}},
				{name: "production name refused", host: "localhost", flags: []string{"--env", "production"}, wantError: "--allow-production"},
				{name: "production name allowed", host: "localhost", flags: []string{"--env", "production", "--allow-production"}},
				{name: "invalid URL", host: "localhost/%zz", wantError: "valid PostgreSQL URL"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					target := "postgres://copy_user:copy_password@" + tc.host + "/selected_copy?sslmode=require&sslpassword=copy_tls"
					args := []string{"db", command, archive, "--dir", root, "--database-url", target, "--dry-run", "--non-interactive", "--yes"}
					code, out, errOut := run(t, append(args, tc.flags...)...)
					for _, secret := range []string{target, "copy_user", "copy_password", "copy_tls"} {
						if strings.Contains(out+errOut, secret) {
							t.Fatal("the CLI printed a database credential")
						}
					}
					if tc.wantError != "" {
						if code == 0 || !strings.Contains(errOut, tc.wantError) || !strings.Contains(errOut, "Try:") {
							t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errOut)
						}
						if out != "" {
							t.Fatalf("a refused command printed stdout: %q", out)
						}
						return
					}
					if code != 0 || errOut != "" {
						t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errOut)
					}
					want := "pg_dump --format=custom --no-password"
					redirect := "> " + archive
					if command == "restore" {
						want = "pg_restore --clean --if-exists --no-owner --no-acl --single-transaction --exit-on-error --no-password"
						redirect = "< " + archive
					}
					if out != want+" '--dbname=***' "+redirect+"\n" {
						t.Fatalf("incorrect direct command: %q", out)
					}
				})
			}
		})
	}
	info, err := os.Stat(filepath.Join(root, "copy.dump"))
	if err != nil || info.Size() != 0 {
		t.Fatalf("dry-run changed the archive: info=%v err=%v", info, err)
	}
}

func TestDBTargetRestoreNeedsYes(t *testing.T) {
	t.Parallel()
	root := dbTargetProject(t)
	code, out, errOut := run(t, "db", "restore", filepath.Join(root, "copy.dump"), "--dir", root,
		"--database-url", "postgres://localhost/selected_copy", "--non-interactive", "--dry-run")
	if code == 0 || out != "" || !strings.Contains(errOut, "--yes") || !strings.Contains(errOut, "Try:") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
}

func TestDBTargetEnvironmentKeepsCompose(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://copy_user:copy_password@192.0.2.1/unselected")
	root := dbTargetProject(t)
	for _, command := range []string{"dump", "restore"} {
		code, out, errOut := run(t, "db", command, filepath.Join(root, "copy.dump"), "--dir", root, "--non-interactive", "--dry-run", "--yes")
		if code != 0 || errOut != "" || !strings.HasPrefix(out, "docker compose ") || strings.Contains(out, "copy_password") {
			t.Fatalf("%s: exit=%d stdout=%q stderr=%q", command, code, out, errOut)
		}
	}
}

func dbTargetProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range map[string]string{
		"spinup.toml": "default_env='local'\n[app]\nname='sample'\n[env.local]\n[env.secure]\nprotected=true\n[env.production]\nprotected=false\n",
		"copy.dump":   "",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}
