package deploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/ui"
)

func envFixture(t *testing.T, env, text string) string {
	t.Helper()
	root := t.TempDir()
	writeTree(t, root, map[string]string{"deploy/environments/" + env + ".toml": text})
	return root
}

func TestPlainEnvTypes(t *testing.T) {
	root := envFixture(t, "staging", `[env]
TEXT = "https://app.example.com/a?x=1&y=~"
COUNT = 0x2a
ENABLED = true
DISABLED = false
EMPTY = ""
NEGATIVE = -2
`)
	f, err := LoadEnvFile(root, "staging")
	if err != nil {
		t.Fatal(err)
	}
	data, err := appEnv("staging", f.Env)
	if err != nil {
		t.Fatal(err)
	}
	want := "# Written by spinup deploy from deploy/environments/staging.toml. It holds no secret.\nCOUNT=42\nDISABLED=false\nEMPTY=\nENABLED=true\nNEGATIVE=-2\nTEXT=https://app.example.com/a?x=1&y=~\n"
	if string(data) != want {
		t.Fatalf("app.env = %q", data)
	}
	empty, err := appEnv("staging", nil)
	if err != nil || string(empty) != strings.Split(want, "\n")[0]+"\n" {
		t.Fatalf("empty = %q, %v", empty, err)
	}
}

func TestPlainEnvRefusals(t *testing.T) {
	cases := []struct{ name, text, env, key, why string }{
		{"unknown", "unexpected = 1", "staging", "unexpected", "unknown key"},
		{"typo", "[evn]\nVALUE = 1", "staging", "evn", "unknown key"},
		{"nested", "[resources.api]\nmemry = 1", "staging", "resources.api.memry", "unknown key"},
		{"name", "[env]\nlower = 1", "staging", "lower", "name"},
		{"name_long", "[env]\n" + strings.Repeat("A", 129) + " = 1", "staging", strings.Repeat("A", 129), "name"},
		{"space", "[env]\nVALUE = \"a b\"", "staging", "VALUE", "value"},
		{"dollar", "[env]\nVALUE = \"$HOME\"", "staging", "VALUE", "value"},
		{"hash", "[env]\nVALUE = \"a#b\"", "staging", "VALUE", "value"},
		{"quote", "[env]\nVALUE = '\"text\"'", "staging", "VALUE", "value"},
		{"long", "[env]\nVALUE = \"" + strings.Repeat("a", 4097) + "\"", "staging", "VALUE", "value"},
		{"float", "[env]\nVALUE = 1.2", "staging", "VALUE", "type"},
		{"array", "[env]\nVALUE = [1]", "staging", "VALUE", "type"},
		{"table", "[env.VALUE]\nx = 1", "staging", "VALUE", "type"},
		{"date", "[env]\nVALUE = 2026-12-10", "staging", "VALUE", "type"},
		{"file", "[env]\nVALUE_FILE = \"synthetic\"", "staging", "VALUE_FILE", "file"},
		{"secret", "[env]\nLLM_API_TOKEN = \"synthetic-private-value\"", "staging", "LLM_API_TOKEN", "secret"},
		{"base", "[env]\nEXAMPLE_API_BASE = \"https://api.example.com\"", "production", "EXAMPLE_API_BASE", "tests"},
	}
	for _, name := range []string{"SPINUP_ENV", "SPINUP_BEHAVIOR_VERSION", "SPINUP_COLOR", "PUBLIC_ORIGIN", "DATABASE_URL", "SPINUP_API_REPLICAS", "TENANT_DELETE_LIST", "SECRETS_DIR", "OTEL_EXAMPLE"} {
		cases = append(cases, struct{ name, text, env, key, why string }{name, "[env]\n" + name + " = \"synthetic\"", "staging", name, "deploy sets"})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadEnvFile(envFixture(t, tc.env, tc.text), tc.env)
			if err == nil {
				t.Fatal("accepted invalid file")
			}
			for _, s := range []string{"deploy/environments/" + tc.env + ".toml", tc.key, tc.why, "\nTry:"} {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("error misses %q: %v", s, err)
				}
			}
			if strings.Contains(err.Error(), "synthetic-private-value") {
				t.Fatal("secret value leaked")
			}
		})
	}
}

func TestPlainEnvADRCatalog(t *testing.T) {
	data, err := os.ReadFile("../../docs/adr/0058-production-config-without-eject.md")
	if err != nil {
		t.Fatal(err)
	}
	section := strings.Split(strings.Split(string(data), "### 6.")[1], "6.2")[0]
	tested := map[string]bool{}
	for _, row := range strings.Split(section, "\n") {
		if !strings.HasPrefix(row, "| `") {
			continue
		}
		cells := strings.Split(row, "|")
		names := strings.Split(cells[1], "`")
		for i := 1; i < len(names); i += 2 {
			name := strings.NewReplacer("<NAME>", "EXAMPLE", "<CLASS>", "EXAMPLE", "*", "_EXAMPLE").Replace(names[i])
			tested[name] = true
			for _, env := range []string{"staging", "production"} {
				_, err := LoadEnvFile(envFixture(t, env, fmt.Sprintf("[env]\n%s = \"synthetic\"\n", name)), env)
				refused := strings.TrimSpace(cells[3]) == "secret" || strings.Contains(cells[4], "Compose")
				if (err != nil) != refused {
					t.Errorf("%s/%s refused=%v: %v", env, name, refused, err)
				}
			}
		}
	}
	if len(tested) < 35 || !tested["LLM_MAX_TOKENS_PER_DAY"] {
		t.Fatalf("incomplete catalog: %v", tested)
	}
}

func TestPlainEnvBoundariesAndOverlap(t *testing.T) {
	name := strings.Repeat("A", 128)
	values := map[string]any{name: strings.Repeat("a", 4096), "EXAMPLE_API_BASE": "https://api.example.com", "SAFE_VALUE": "AZaz09._:/@+=,%?&~-"}
	if err := ValidateEnv("staging", values, nil); err != nil {
		t.Fatal(err)
	}
	err := ValidateEnv("staging", map[string]any{"EXAMPLE": "plain"}, map[string]string{"EXAMPLE": "synthetic-private-value"})
	if err == nil || !strings.Contains(err.Error(), "secrets") || !strings.Contains(err.Error(), "Try:") || strings.Contains(err.Error(), "synthetic-private-value") {
		t.Fatal(err)
	}
}

func TestFlowPlainEnvPreflight(t *testing.T) {
	for _, overlap := range []bool{false, true} {
		t.Run(fmt.Sprint(overlap), func(t *testing.T) {
			x := newFx(t, "")
			appendFile(t, x.root, "deploy/environments/staging.toml", "\n[env]\nEXAMPLE = \"synthetic\"\n")
			if overlap {
				writeTree(t, x.root, map[string]string{"deploy/compose.yml": "services:\n  api:\n    env_file: [app.env]\n"})
				x.decrypted = map[string]string{"EXAMPLE": "synthetic-private-value"}
			}
			x.expectLocalGit()
			err := x.run()
			want := "does not read app.env"
			if overlap {
				want = "secrets"
			}
			if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "Try:") || x.dialed != 0 || len(x.vm.Uploads()) != 0 {
				t.Fatalf("preflight = %v", err)
			}
		})
	}
}

func TestFlowRefusesProjectAppEnv(t *testing.T) {
	for _, plain := range []bool{false, true} {
		t.Run(fmt.Sprint(plain), func(t *testing.T) {
			x := newFx(t, "")
			const content = "EXAMPLE=synthetic-private-value\n"
			writeTree(t, x.root, map[string]string{
				"deploy/app.env":     content,
				"deploy/compose.yml": "services:\n  api:\n    env_file: [app.env]\n",
			})
			if plain {
				appendFile(t, x.root, "deploy/environments/staging.toml", "\n[env]\nEXAMPLE = \"synthetic\"\n")
			}
			x.expectLocalGit()
			err := x.run()
			if err == nil {
				t.Fatal("accepted a project app.env")
			}
			ui.New(nil, &x.out, &x.errOut, ui.Options{NoColor: true}).RenderError(err)
			message := x.errOut.String()
			for _, want := range []string{
				"Deploy preflight failed", "deploy/app.env exists", "writes this file",
				"[env]", "deploy/environments/staging.toml", "values would be lost",
				"Try:", "move each value", "spinup secrets", "delete deploy/app.env",
			} {
				if !strings.Contains(message, want) {
					t.Errorf("error misses %q: %s", want, message)
				}
			}
			if x.dialed != 0 || len(x.vm.Calls()) != 0 || len(x.vm.Uploads()) != 0 || len(x.built) != 0 {
				t.Fatal("the rejected deploy reached the VM or the build")
			}
			if strings.Contains(err.Error()+x.out.String()+x.errOut.String(), "synthetic-private-value") {
				t.Fatal("the error disclosed a file value")
			}
			data, err := os.ReadFile(filepath.Join(x.root, "deploy", "app.env"))
			if err != nil || string(data) != content {
				t.Fatalf("the project file changed: %v", err)
			}
		})
	}
}

func TestFlowPlainEnvUpload(t *testing.T) {
	x := newFx(t, "")
	l := &local{app: "todo", env: project.Env{Name: "staging"}, secrets: testSecrets, envFile: EnvFile{Env: map[string]any{"ZED": "last", "ALPHA": int64(3)}}}
	f := &flow{l: l, d: x.d, o: x.o, vm: x.vm, release: testRelease, uid: "1000", gid: "1001", out: &x.out}
	x.expectUpstream("")
	x.ok("mkdir", "-p", "--", testRelDir)
	for _, name := range []string{".env", "app.env"} {
		x.vm.ExpectUpload(testRelDir+"/"+name).Return("", "", 0)
	}
	x.ok("sh", "-c")
	x.vm.Expect("find", testRoot+"/secrets").Return("", "", 0)
	for _, name := range secretNames(testSecrets) {
		x.vm.ExpectUpload(testRoot+"/secrets/"+name).Return("", "", 0)
	}
	x.vm.ExpectUpload(testRelDir+"/release.json").Return("", "", 0)
	if _, err := f.upload(context.Background()); err != nil {
		t.Fatal(err)
	}
	x.vm.AssertDone(t)
	data := x.upload(testRelDir + "/app.env")
	if !strings.HasSuffix(string(data), "ALPHA=3\nZED=last\n") {
		t.Fatalf("app.env = %q", data)
	}
	var r map[string]any
	if err := json.Unmarshal(x.upload(testRelDir+"/release.json"), &r); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if r["app_env_sha256"] != hex.EncodeToString(sum[:]) {
		t.Fatalf("hash = %v", r)
	}
	for _, u := range x.vm.Uploads() {
		if u.Path == testRelDir+"/app.env" && u.Mode != 0644 {
			t.Fatal(u.Mode)
		}
	}
	x.assertNoSecrets()
}

func TestPlainEnvComposeDetection(t *testing.T) {
	for _, entry := range []string{"[app.env]", "app.env", "\n      - path: app.env\n        required: true"} {
		if !ComposeReadsAppEnv([]byte("services:\n  api:\n    env_file: " + entry + "\n")) {
			t.Fatalf("missed %s", entry)
		}
	}
	for _, text := range []string{"# env_file: [app.env]", "services:\n  worker:\n    env_file: [app.env]", "services:\n  api:\n    env_file: [other.env]"} {
		if ComposeReadsAppEnv([]byte(text)) {
			t.Fatal(text)
		}
	}
}

func TestStatusPlainEnvChanged(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprint(changed), func(t *testing.T) {
			x, out := statusFx(t)
			current := Release{Release: testRelease, AppEnvSHA256: "new"}
			previous := Release{Release: "20261014T080000Z-0123456789ab", AppEnvSHA256: "new"}
			if changed {
				previous.AppEnvSHA256 = "old"
			}
			c, _ := json.Marshal(current)
			p, _ := json.Marshal(previous)
			history, _ := json.Marshal([]ReleaseEntry{{Release: current.Release}, {Release: previous.Release}})
			x.expectUpstream("")
			x.expectReadCurrent(string(c))
			x.vm.Expect("sh", "-c", readRemoteFileScript, "spinup-read", testRoot+"/releases.json").Return(string(history), "", 0)
			x.vm.Expect("sh", "-c", readRemoteFileScript, "spinup-read", testRoot+"/releases/"+previous.Release+"/release.json").Return(string(p), "", 0)
			x.vm.Expect("sh", "-c").Return("", "", 3)
			x.vm.Expect("sh", "-c").Return("", "", 0)
			x.vm.ExpectClose().Return("", "", 0)
			if err := Status(context.Background(), x.o, x.d); err != nil {
				t.Fatal(err)
			}
			x.vm.AssertDone(t)
			if strings.Contains(out.String(), "app.env changed") != changed {
				t.Fatal(out.String())
			}
		})
	}
}

func TestFlowDeletionDirectory(t *testing.T) {
	x := newFx(t, "")
	f := &flow{l: &local{app: "todo", auth: true, env: project.Env{Name: "staging"}}, d: x.d, o: x.o, vm: x.vm, release: testRelease, uid: "1000", gid: "1001", out: &x.out}
	x.expectUpstream("")
	x.ok("sh", "-c", deletionsDirScript, "spinup-deletions", testRoot+"/deletions", "1000", "1001")
	x.ok("mkdir", "-p", "--", testRelDir)
	for _, name := range []string{".env", "app.env"} {
		x.vm.ExpectUpload(testRelDir+"/"+name).Return("", "", 0)
	}
	x.ok("sh", "-c")
	x.vm.Expect("find", testRoot+"/secrets").Return("", "", 0)
	x.vm.ExpectUpload(testRelDir+"/release.json").Return("", "", 0)
	x.expectMigrate()
	if _, err := f.upload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	x.vm.AssertDone(t)
}
