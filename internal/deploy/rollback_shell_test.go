package deploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	runexec "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/remote"
)

// rollbackEnvProbe reads app.env when the restored Compose project starts.
type rollbackEnvProbe struct {
	remote.Runner
	root string
	file string
	data []byte
}

func (p *rollbackEnvProbe) Run(ctx context.Context, c remote.Cmd) (runexec.Result, error) {
	if len(c.Argv) > 2 && c.Argv[0] == "docker" && c.Argv[1] == "compose" && slices.Contains(c.Argv, "up") {
		i := slices.Index(c.Argv, "-f")
		if i < 0 || i+1 >= len(c.Argv) {
			return runexec.Result{}, fmt.Errorf("the Compose start has no file: %v", c.Argv)
		}
		composePath := c.Argv[i+1]
		compose, err := os.ReadFile(filepath.Join(p.root, strings.TrimPrefix(composePath, testRoot+"/")))
		if err != nil {
			return runexec.Result{}, err
		}
		if !ComposeReadsAppEnv(compose) {
			return runexec.Result{}, fmt.Errorf("%s does not read app.env", composePath)
		}
		p.file = path.Join(path.Dir(composePath), "app.env")
		p.data, err = os.ReadFile(filepath.Join(p.root, strings.TrimPrefix(p.file, testRoot+"/")))
		if err != nil {
			return runexec.Result{}, err
		}
	}
	return p.Runner.Run(ctx, c)
}

func (p *rollbackEnvProbe) release(t *testing.T, id, value string) string {
	t.Helper()
	f, err := LoadEnvFile(envFixture(t, "staging", "[env]\nEXAMPLE = "+fmt.Sprintf("%q", value)+"\n"), "staging")
	if err != nil {
		t.Fatal(err)
	}
	data, err := appEnv("staging", f.Env)
	if err != nil {
		t.Fatal(err)
	}
	writeTree(t, p.root, map[string]string{
		"releases/" + id + "/app.env":     string(data),
		"releases/" + id + "/compose.yml": "services:\n  api:\n    env_file: [app.env]\n",
	})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestRollbackConfigurationScript(t *testing.T) {
	t.Parallel()
	for _, valid := range []bool{false, true} {
		t.Run(map[bool]string{true: "valid", false: "invalid"}[valid], func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeTree(t, root, map[string]string{
				"release/.env":                     "SPINUP_COLOR=blue\nAPI_IMAGE=app-api:stored\n",
				"release/Caddyfile":                "stored config\n",
				"release/Caddyfile.d/stored.caddy": "stored fragment\n",
				"caddy/Caddyfile":                  "current config\n",
				"caddy/Caddyfile.d/current.caddy":  "current fragment\n",
				"caddy/upstream.caddy":             "live upstream\n",
				"postgres/postgresql.conf":         "database settings\n",
			})
			docker := filepath.Join(root, "docker")
			validate := "exit 1"
			if valid {
				validate = "exit 0"
			}
			if err := runexec.WriteExecutable(docker, []byte("#!/bin/sh\ncase $1 in\ncompose) echo caddy1;;\nexec) "+validate+";;\n*) exit 2;;\nesac\n"), 0700); err != nil {
				t.Fatal(err)
			}
			script := strings.ReplaceAll(rollbackColorScript, "caddy=/opt/$3/caddy", "caddy="+remote.Quote(filepath.Join(root, "caddy")))
			script = strings.ReplaceAll(script, "docker ", remote.Quote(docker)+" ")
			_, err := (runexec.OSRunner{}).Run(context.Background(), runexec.Cmd{Name: "sh", Args: []string{"-c", script, "spinup-rollback", filepath.Join(root, "release"), Green, "app"}})
			if (err == nil) != valid {
				t.Fatal(err)
			}
			read := func(name string) string {
				t.Helper()
				data, err := os.ReadFile(filepath.Join(root, name))
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			want := "current config\n"
			fragment := "current"
			if valid {
				want = "stored config\n"
				fragment = "stored"
			}
			if got := read("caddy/Caddyfile"); got != want {
				t.Fatal(got)
			}
			if got := read("caddy/Caddyfile.d/" + fragment + ".caddy"); !strings.HasPrefix(got, fragment) {
				t.Fatal(got)
			}
			if got := read("release/.env"); got != "SPINUP_COLOR=green\nAPI_IMAGE=app-api:stored\n" {
				t.Fatal(got)
			}
			if got := read("caddy/upstream.caddy"); got != "live upstream\n" {
				t.Fatal(got)
			}
			if got := read("postgres/postgresql.conf"); got != "database settings\n" {
				t.Fatal(got)
			}
		})
	}
}
