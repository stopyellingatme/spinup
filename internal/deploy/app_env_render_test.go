package deploy

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/doctor/composelint"
	"github.com/stopyellingatme/spinup/internal/testutil"
	"go.yaml.in/yaml/v3"
)

func TestPlainEnvComposeRender(t *testing.T) {
	sets := []string{"", "auth", "jobs", "auth,jobs", "billing", "auth,jobs,billing", "monitoring", "auth,jobs,monitoring,billing"}
	files, err := filepath.Glob("../templates/golden_*_test.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("golden test files: %v", err)
	}
	packs, err := os.ReadDir("../templates/packs")
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, pack := range packs {
		if pack.IsDir() {
			known[pack.Name()] = true
		}
	}
	pattern := regexp.MustCompile(`"([a-z]+(?:,[a-z]+)*)"`)
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range pattern.FindAllSubmatch(data, -1) {
			modules := string(match[1])
			valid := true
			for _, name := range strings.Split(modules, ",") {
				if !known[name] {
					valid = false
				}
			}
			if valid {
				sets = append(sets, modules)
			}
		}
	}
	slices.Sort(sets)
	for _, modules := range slices.Compact(sets) {
		for _, profile := range []string{"none", "lite", "full"} {
			t.Run(modules+"/"+profile, func(t *testing.T) {
				tree := testutil.RenderPack(t, []string{"base", "api", "deploy"}, map[string]any{"app_name": "sample", "module": "example.com/sample", "modules": modules, "monitoring_profile": profile})
				data, err := fs.ReadFile(tree, "deploy/compose.yml")
				if err != nil {
					t.Fatal(err)
				}
				var doc struct {
					Services map[string]struct {
						EnvFile     []string `yaml:"env_file"`
						Environment map[string]string
						Volumes     []string
					}
				}
				if err := yaml.Unmarshal(data, &doc); err != nil {
					t.Fatal(err)
				}
				_, worker := doc.Services["worker"]
				if worker != slices.Contains(strings.Split(modules, ","), "jobs") {
					t.Errorf("worker present = %v", worker)
				}
				if doc.Services["api"].Environment["SPINUP_API_REPLICAS"] != "${API_REPLICAS:-1}" {
					t.Error("missing replica count")
				}
				for name, svc := range doc.Services {
					if !slices.Contains(svc.EnvFile, "app.env") {
						t.Errorf("%s misses app.env", name)
					}
					for key := range svc.Environment {
						if !slices.Contains(ComposeEnvNames, key) {
							t.Errorf("unreserved Compose name: %s", key)
						}
					}
					wantsDelete := strings.Contains(modules, "auth") && name != "api"
					mount := slices.Contains(svc.Volumes, "/opt/sample/deletions:/run/deletions")
					if mount != wantsDelete || (svc.Environment["TENANT_DELETE_LIST"] == "/run/deletions/tenants.jsonl") != wantsDelete {
						t.Errorf("%s delete list = %#v", name, svc)
					}
					for _, v := range svc.Volumes {
						if strings.Contains(v, "/run/deletions") && (!wantsDelete || strings.HasSuffix(v, ":ro")) {
							t.Errorf("invalid delete mount: %s", v)
						}
					}
				}
				findings, err := composelint.Lint("deploy/compose.yml", data)
				if err != nil || len(findings) > 0 {
					t.Fatalf("security lint: %v, %v", findings, err)
				}
			})
		}
	}
}
