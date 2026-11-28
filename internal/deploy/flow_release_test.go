package deploy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEnvFileOldWebKeys checks that an environment file from before ADR 0041 still loads.
// The keys replicas.web and [resources.web] stay in the maps, and the release .env ignores them.
func TestEnvFileOldWebKeys(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "deploy", "environments")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	data := "smoke_urls = [\"/\"]\n[replicas]\napi = 2\nweb = 2\n[resources.web]\ncpus = \"0.25\"\nmemory = \"128m\"\n"
	if err := os.WriteFile(filepath.Join(dir, "staging.toml"), []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
	f, err := LoadEnvFile(root, "staging")
	if err != nil {
		t.Fatal(err)
	}
	if f.Replicas["api"] != 2 || f.Replicas["web"] != 2 {
		t.Fatalf("replicas = %v", f.Replicas)
	}
	l := &local{envFile: f}
	var env strings.Builder
	for _, kv := range l.envPairs(Blue, []Image{{Service: "api", Ref: "todo-api:r"}}, "1000", "1000") {
		env.WriteString(kv[0] + "=" + kv[1] + "\n")
	}
	if strings.Contains(env.String(), "WEB_") || !strings.Contains(env.String(), "API_REPLICAS=2\n") {
		t.Fatalf(".env =\n%s", env.String())
	}
}

func TestScaffoldEnvFile(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	dir := filepath.Join(root, "deploy", "environments")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	staging := []byte("smoke_urls = [\"/healthz\"]\n")
	if err := os.WriteFile(filepath.Join(dir, "staging.toml"), staging, 0644); err != nil {
		t.Fatal(err)
	}
	created, err := ScaffoldEnvFile(root, "preview")
	if err != nil || !created {
		t.Fatalf("ScaffoldEnvFile() = %v, %v", created, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "preview.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(staging) {
		t.Errorf("preview = %q, want %q", data, staging)
	}
	created, err = ScaffoldEnvFile(root, "preview")
	if err != nil || created {
		t.Errorf("second ScaffoldEnvFile() = %v, %v", created, err)
	}
	created, err = ScaffoldEnvFile(root, "staging")
	if err != nil || created {
		t.Errorf("staging ScaffoldEnvFile() = %v, %v", created, err)
	}
}
