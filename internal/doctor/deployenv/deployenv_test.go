package deployenv

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/doctor"
)

func TestDeployEnv(t *testing.T) {
	cases := []struct {
		name, text, compose, secrets string
		status                       doctor.Status
		detail                       string
	}{
		{"valid", "[env]\nLLM_MAX_TOKENS_PER_DAY = 200\n", "services:\n  api:\n    env_file: [app.env]\n", "", doctor.OK, ""},
		{"empty", "smoke_urls = []\n", "", "", doctor.OK, ""},
		{"parse", "[env", "", "", doctor.Fail, "parse"},
		{"unknown", "[evn]\nVALUE = 1", "", "", doctor.Fail, "unknown key"},
		{"name", "[env]\nlower = 1", "", "", doctor.Fail, "lower"},
		{"value", "[env]\nVALUE = 'a b'", "", "", doctor.Fail, "VALUE"},
		{"type", "[env]\nVALUE = [1]", "", "", doctor.Fail, "VALUE"},
		{"reserved", "[env]\nSPINUP_API_REPLICAS = 2", "", "", doctor.Fail, "SPINUP_API_REPLICAS"},
		{"otel", "[env]\nOTEL_EXAMPLE = 2", "", "", doctor.Fail, "OTEL_EXAMPLE"},
		{"file", "[env]\nVALUE_FILE = 'synthetic'", "", "", doctor.Fail, "VALUE_FILE"},
		{"secret", "[env]\nLLM_API_TOKEN = 'synthetic-private-value'", "", "", doctor.Fail, "LLM_API_TOKEN"},
		{"base", "[env]\nEXAMPLE_API_BASE = 'https://api.example.com'", "", "", doctor.Fail, "EXAMPLE_API_BASE"},
		{"old_compose", "[env]\nVALUE = 1", "# env_file: [app.env]", "", doctor.Fail, "app.env"},
		{"overlap", "[env]\nVALUE = 1", "services:\n  api:\n    env_file: [app.env]", "VALUE: ENC[AES256_GCM,data:synthetic]\nsops: {}\n", doctor.Fail, "VALUE"},
		{"malformed_secrets", "", "", "[invalid", doctor.Warn, "secrets/production.enc.yaml"},
		{"secrets_shape", "", "", "- invalid", doctor.Warn, "secrets/production.enc.yaml"},
		{"multi_document", "", "", "VALUE: encrypted\n---\nOTHER: encrypted", doctor.Warn, "secrets/production.enc.yaml"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for name, data := range map[string]string{"deploy/environments/production.toml": tc.text, "deploy/compose.yml": tc.compose, "secrets/production.enc.yaml": tc.secrets} {
				if data == "" && strings.HasPrefix(name, "secrets/") {
					continue
				}
				file := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(data), 0644); err != nil {
					t.Fatal(err)
				}
			}
			var result doctor.Result
			found := false
			for _, check := range doctor.Checks(doctor.Local, false) {
				if check.ID == "deploy-env" {
					found = true
					result = check.Run(context.Background(), &doctor.Context{Root: root})
				}
			}
			if !found {
				t.Fatal("deploy-env is not registered")
			}
			if result.Status != tc.status || !strings.Contains(result.Message, tc.detail) {
				t.Fatalf("result = %#v", result)
			}
			if result.Status == doctor.Fail && result.Try == "" {
				t.Fatal("missing Try")
			}
			if strings.Contains(result.Message, "synthetic-private-value") {
				t.Fatal("secret value leaked")
			}
		})
	}
}

func TestDeployEnvAllFiles(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "deploy", "environments")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"staging", "production"} {
		if err := os.WriteFile(filepath.Join(dir, name+".toml"), []byte("[env]\nBAD_TOKEN = 'synthetic'"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	result := runCheck(context.Background(), &doctor.Context{Root: root})
	if result.Status != doctor.Fail || !strings.Contains(result.Message, "staging.toml") || !strings.Contains(result.Message, "production.toml") {
		t.Fatal(result)
	}
}

func TestDeployEnvRefusesProjectAppEnv(t *testing.T) {
	for _, text := range []string{"[env]\nVALUE = 1\n", ""} {
		root := t.TempDir()
		files := map[string]string{
			"deploy/app.env":     "SYNTHETIC_PRIVATE=synthetic-value-7\n",
			"deploy/compose.yml": "services:\n  api:\n    env_file: [app.env]\n",
		}
		if text != "" {
			files["deploy/environments/production.toml"] = text
		}
		for name, data := range files {
			file := filepath.Join(root, name)
			if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(data), 0644); err != nil {
				t.Fatal(err)
			}
		}
		var result doctor.Result
		for _, check := range doctor.Checks(doctor.Local, false) {
			if check.ID == "deploy-env" {
				result = check.Run(context.Background(), &doctor.Context{Root: root})
			}
		}
		if result.Status != doctor.Fail || !strings.Contains(result.Message, "deploy/app.env") || result.Try == "" {
			t.Fatalf("with env %q: got %+v, want a failure that names deploy/app.env", text, result)
		}
		if strings.Contains(result.Message+result.Try, "synthetic-value-7") || strings.Contains(result.Message+result.Try, "SYNTHETIC_PRIVATE") {
			t.Fatalf("result discloses the file content: %+v", result)
		}
	}
}
