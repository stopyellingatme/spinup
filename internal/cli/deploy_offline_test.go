package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	runexec "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/ui"
)

func deployOfflineProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, data := range map[string]string{
		"spinup.toml":                         "modules = ['jobs']\n[app]\nname = 'sample'\nmodule = 'example.com/sample'\n[env.production]\nprotected = true\n[[services]]\nname = 'helper'\nport = 9000\ndev_port = 8101\nhealth = '/readyz'\nsecrets = ['ACCESS_TOKEN']\npublic = '/helper'\nauth = 'none'\n",
		"deploy/compose.yml":                  "include: [compose.override.yml]\nservices:\n  api:\n    image: ${API_IMAGE:?required}\n    env_file: [app.env]\n  worker:\n    image: ${API_IMAGE:?required}\n  migrate:\n    image: ${API_IMAGE:?required}\n    profiles: [migrate]\nnetworks:\n  app: {}\n  db: {}\n",
		"deploy/compose.override.yml":         "services: {}\n",
		"deploy/compose.edge.yml":             "services:\n  edge:\n    image: example:fixed\n",
		"deploy/compose.extra.yml":            "services:\n  extra:\n    image: example:fixed\n",
		"deploy/Caddyfile":                    "import Caddyfile.d/*\n",
		"deploy/environments/production.toml": "[env]\nLIMIT = 2\n",
	} {
		deployOfflineWrite(t, root, name, data)
	}
	if err := manifest.New().Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	return root
}

func deployOfflineWrite(t *testing.T, root, name, data string) {
	t.Helper()
	file := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func deployOfflineArgs(root string, names ...string) []string {
	args := []string{"deploy", "--dir", root, "--env", "production", "--dry-run", "--offline", "--non-interactive"}
	for _, name := range names {
		args = append(args, "--secret-name", name)
	}
	return args
}

func TestDeployOfflineFlags(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"requires dry run", []string{"deploy", "--offline"}, "--offline requires --dry-run"},
		{"plan is insufficient", []string{"deploy", "--offline", "--plan"}, "--offline requires --dry-run"},
		{"resume", []string{"deploy", "--offline", "--dry-run", "--resume"}, "--offline cannot combine with --resume or --redeploy"},
		{"redeploy", []string{"deploy", "--offline", "--dry-run", "--redeploy"}, "--offline cannot combine with --resume or --redeploy"},
		{"provision", []string{"deploy", "digital-ocean", "--offline"}, "the command needs the network"},
		{"provision dry run", []string{"deploy", "digital-ocean", "--offline", "--dry-run"}, "has no dry run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errOut := run(t, tc.args...)
			if code == ui.ExitOK || out != "" || !strings.Contains(errOut, tc.want) || !strings.Contains(errOut, "Try:") {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
			}
		})
	}
	code, out, errOut := run(t, "deploy", "--help")
	for _, want := range []string{"--offline", "--secret-name stringArray", "--dry-run", "--plan"} {
		if code != ui.ExitOK || !strings.Contains(out, want) {
			t.Fatalf("missing %q: code=%d out=%q stderr=%q", want, code, out, errOut)
		}
	}
}

func TestDeployOfflineInvalidInputs(t *testing.T) {
	for _, tc := range []struct {
		name, file, data, want string
		names                  []string
	}{
		{name: "malformed project", file: "spinup.toml", data: "[app", want: "spinup.toml cannot be parsed"},
		{name: "malformed environment", file: "deploy/environments/production.toml", data: "[env", want: "invalid TOML"},
		{name: "unknown environment key", file: "deploy/environments/production.toml", data: "unknown = true\n", want: "unknown key unknown"},
		{name: "missing names", want: "required secret names are missing: ACCESS_TOKEN, DATABASE_URL, POSTGRES_PASSWORD"},
		{name: "invalid name", names: []string{"not-valid"}, want: "a supplied secret name must match"},
		{name: "comma is not a separator", names: []string{"DATABASE_URL,POSTGRES_PASSWORD"}, want: "a supplied secret name must match"},
		{name: "overlap", names: []string{"LIMIT"}, want: "the name also exists in secrets/production.enc.yaml"},
		{name: "missing environment file", file: "deploy/environments/production.toml", want: "not an accessible regular source"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := deployOfflineProject(t)
			if tc.file != "" {
				if tc.data == "" {
					if err := os.Remove(filepath.Join(root, tc.file)); err != nil {
						t.Fatal(err)
					}
				} else {
					deployOfflineWrite(t, root, tc.file, tc.data)
				}
			}
			code, out, errOut := run(t, deployOfflineArgs(root, tc.names...)...)
			if code == ui.ExitOK || out != "" || !strings.Contains(errOut, tc.want) || !strings.Contains(errOut, "Try:") {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
			}
		})
	}
}

func TestDeployOfflinePreview(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the recording tools require a POSIX shell")
	}
	root := deployOfflineProject(t)
	bin := t.TempDir()
	for name, body := range map[string]string{
		"git":    "test \"$*\" = 'rev-parse HEAD' || exit 91\nprintf '%s\\n' 0123456789abcdef0123456789abcdef01234567\n",
		"docker": "printf '%s\\n' \"$PWD\" \"$*\" >> \"${0%/*}/compose.calls\"\ncase \"$*\" in 'compose '*' config --format json') ;; *) exit 92 ;; esac\ntest -z \"${COMPOSE_FILE-}${API_IMAGE-}${COMPOSE_ENV_FILES-}\" || exit 93\nif test -f \"${0%/*}/fail\"; then echo private-output >&2; exit 95; fi\nprintf '%s\\n' '{\"services\":{}}'\n",
		"ssh":    "printf forbidden >> \"${0%/*}/forbidden.calls\"\nexit 94\n",
		"sops":   "printf forbidden >> \"${0%/*}/forbidden.calls\"\nexit 94\n",
	} {
		if err := runexec.WriteExecutable(filepath.Join(bin, name), []byte("#!/bin/sh\nset -eu\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("COMPOSE_FILE", "/forbidden")
	t.Setenv("COMPOSE_ENV_FILES", "/forbidden")
	t.Setenv("API_IMAGE", "inherited-value")
	args := deployOfflineArgs(root, "POSTGRES_PASSWORD", "DATABASE_URL", "ACCESS_TOKEN", "DATABASE_URL")
	code, out, errOut := run(t, append(args, "--json")...)
	if code != ui.ExitOK || errOut != "" {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
	}
	var result struct {
		Mode       string                          `json:"mode"`
		Valid      bool                            `json:"valid"`
		Ready      bool                            `json:"deploy_ready"`
		Names      []string                        `json:"secret_names"`
		Unresolved []string                        `json:"unresolved"`
		Unverified []string                        `json:"unverified"`
		Files      []struct{ Path, SHA256 string } `json:"files"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if result.Mode != "offline" || !result.Valid || result.Ready || !slices.Equal(result.Names, []string{"ACCESS_TOKEN", "DATABASE_URL", "POSTGRES_PASSWORD"}) {
		t.Fatal(out)
	}
	if !slices.Equal(result.Unverified, []string{"images", "remote_state", "secret_values"}) || !slices.Contains(result.Unresolved, "PUBLIC_ORIGIN") {
		t.Fatal(out)
	}
	paths := []string{}
	for _, f := range result.Files {
		paths = append(paths, f.Path)
		if filepath.IsAbs(f.Path) || len(f.SHA256) != 64 {
			t.Fatal(out)
		}
	}
	for _, want := range []string{"app.env", "compose.services.yml", "Caddyfile.d/spinup-services.caddy", "compose.extra.yml"} {
		if !slices.Contains(paths, want) {
			t.Fatalf("missing %s: %s", want, out)
		}
	}
	calls, err := os.ReadFile(filepath.Join(bin, "compose.calls"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	if len(lines) != 6 {
		t.Fatalf("Compose calls: %s", calls)
	}
	for i, project := range []string{"sample-blue", "sample-green", "sample"} {
		dir, args := lines[2*i], lines[2*i+1]
		if dir == root || !strings.Contains(args, "-p "+project+" ") || !strings.Contains(args, "--profile *") {
			t.Fatal(string(calls))
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("preview remains: %s (%v)", dir, err)
		}
		want := "compose.services.yml"
		if i == 2 {
			want = "compose.extra.yml"
		}
		if !strings.Contains(args, want) {
			t.Fatal(string(calls))
		}
	}
	if _, err := os.Stat(filepath.Join(bin, "forbidden.calls")); !os.IsNotExist(err) {
		t.Fatalf("a forbidden tool ran: %v", err)
	}
	for _, name := range []string{"secrets", "deploy/app.env", ".spinup"} {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("project changed at %s: %v", name, err)
		}
	}
	code, out, errOut = run(t, args...)
	if code != ui.ExitOK || !strings.Contains(out, "Deploy readiness remains unverified") || errOut != "" {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
	}
	deployOfflineWrite(t, bin, "fail", "fail")
	code, out, errOut = run(t, append(args, "--json")...)
	if code == ui.ExitOK || out != "" || !strings.Contains(errOut, "local Compose configuration validation failed") || strings.Contains(errOut, "private-output") {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
	}
	calls, err = os.ReadFile(filepath.Join(bin, "compose.calls"))
	if err != nil {
		t.Fatal(err)
	}
	lines = strings.Split(strings.TrimSpace(string(calls)), "\n")
	if len(lines) != 14 {
		t.Fatalf("Compose calls after failure: %s", calls)
	}
	for i := 0; i < len(lines); i += 2 {
		if _, err := os.Stat(lines[i]); !os.IsNotExist(err) {
			t.Fatalf("preview remains: %s (%v)", lines[i], err)
		}
	}
}

func TestDeployOfflineKeepsRemotePreview(t *testing.T) {
	root := deployOfflineProject(t)
	for _, flag := range []string{"--plan", "--dry-run"} {
		code, out, errOut := run(t, "deploy", flag, "--dir", root, "--env", "production")
		if code == ui.ExitOK || out != "" || !strings.Contains(errOut, "has no host") {
			t.Fatalf("%s: code=%d out=%q stderr=%q", flag, code, out, errOut)
		}
	}
}
