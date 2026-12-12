package deploy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/build"
	runexec "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/remote"
	"github.com/stopyellingatme/spinup/internal/testutil"
	"github.com/stopyellingatme/spinup/internal/ui"
)

type offlineRecorder struct {
	t       *testing.T
	calls   []runexec.Cmd
	dirs    []string
	inspect func(runexec.Cmd)
	fail    bool
	cancel  context.CancelFunc
}

func (r *offlineRecorder) Run(ctx context.Context, c runexec.Cmd) (runexec.Result, error) {
	r.calls = append(r.calls, c)
	if c.Name == "git" && reflect.DeepEqual(c.Args, []string{"rev-parse", "HEAD"}) {
		return runexec.Result{Stdout: []byte(testSHA)}, nil
	}
	if c.Name != "docker" || len(c.Args) == 0 || c.Args[0] != "compose" {
		r.t.Fatalf("forbidden command: %s", c.String())
	}
	r.dirs = append(r.dirs, c.Dir)
	if r.inspect != nil {
		r.inspect(c)
	}
	if r.cancel != nil {
		r.cancel()
		return runexec.Result{}, ctx.Err()
	}
	if r.fail {
		return runexec.Result{}, errors.New("private output must not escape")
	}
	return runexec.Result{Stdout: []byte(`{"services":{}}`)}, nil
}

func offlineFixture(t *testing.T) (Options, Deps, *offlineRecorder, *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"spinup.toml":                         "modules = ['jobs']\n[app]\nname = 'sample'\nmodule = 'example.com/sample'\n[env.production]\nprotected = true\n[[services]]\nname = 'helper'\nport = 9000\ndev_port = 8101\nhealth = '/readyz'\nsecrets = ['ACCESS_TOKEN']\npublic = '/helper'\nauth = 'none'\n",
		"deploy/compose.yml":                  "include: [compose.override.yml]\nservices:\n  api:\n    image: ${API_IMAGE:?required}\n    env_file: [app.env]\n    profiles: [app]\n",
		"deploy/compose.override.yml":         "services: {}\n",
		"deploy/compose.edge.yml":             "services:\n  edge:\n    image: example:fixed\n",
		"deploy/Caddyfile":                    "import Caddyfile.d/*\n",
		"deploy/environments/production.toml": "[env]\nZ_LIMIT = 2\nA_LIMIT = true\n",
	})
	lock := manifest.New()
	data, err := os.ReadFile(filepath.Join(root, "deploy/compose.yml"))
	if err != nil {
		t.Fatal(err)
	}
	lock.Files["deploy/compose.yml"] = manifest.FileEntry{Class: manifest.Managed, Template: "compose.yml", Hash: manifest.Hash(data), Mode: "0644"}
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	// A broken link fails any attempt to use a repository environment or secret file.
	for _, name := range []string{".env", "secrets"} {
		if err := os.Symlink(filepath.Join(root, "absent"), filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	r := &offlineRecorder{t: t}
	out := &bytes.Buffer{}
	forbidden := func() { t.Fatal("forbidden deploy dependency") }
	d := Deps{
		Exec:    r,
		Dial:    func(context.Context, project.Env, bool) (remote.Runner, error) { forbidden(); return nil, nil },
		Decrypt: func(context.Context, string, string) (map[string]string, error) { forbidden(); return nil, nil },
		Build: func(context.Context, runexec.Runner, build.ImageOptions) ([]build.Image, error) {
			forbidden()
			return nil, nil
		},
		HTTPGet:     func(context.Context, string) (int, []byte, error) { forbidden(); return 0, nil, nil },
		PreDeploy:   func() []Hook { forbidden(); return nil },
		PostRelease: func() []Hook { forbidden(); return nil },
		Check:       func(context.Context, string, io.Writer) error { forbidden(); return nil },
	}
	o := Options{Dir: root, Env: "production", DryRun: true, Offline: true, JSON: true, SecretNames: []string{"POSTGRES_PASSWORD", "DATABASE_URL", "ACCESS_TOKEN", "DATABASE_URL"}, Out: out}
	return o, d, r, out
}

func assertOfflineCleanup(t *testing.T, r *offlineRecorder) {
	t.Helper()
	for _, dir := range r.dirs {
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("preview remains: %s (%v)", dir, err)
		}
	}
}

func TestOfflineIsolation(t *testing.T) {
	o, d, r, out := offlineFixture(t)
	t.Setenv("COMPOSE_FILE", "/forbidden")
	t.Setenv("API_IMAGE", "inherited-value")
	t.Setenv("COMPOSE_ENV_FILES", "/forbidden")
	colors := []string{}
	r.inspect = func(c runexec.Cmd) {
		if !c.ReplaceEnv {
			t.Fatal("Compose inherits the environment")
		}
		for _, e := range c.Env {
			if strings.HasPrefix(e, "COMPOSE_") || strings.HasPrefix(e, "API_IMAGE=") {
				t.Fatalf("unsafe environment: %s", e)
			}
		}
		args := strings.Join(c.Args, " ")
		for _, want := range []string{"--project-directory " + c.Dir, "--env-file " + c.Dir + "/.env", "config --format json", "--profile *"} {
			if !strings.Contains(args, want) {
				t.Errorf("missing %s in %s", want, args)
			}
		}
		for _, bad := range []string{"--no-env-resolution", "--no-interpolate", "--no-consistency"} {
			if strings.Contains(args, bad) {
				t.Errorf("skipped validation: %s", args)
			}
		}
		data, err := os.ReadFile(filepath.Join(c.Dir, ".env"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(args, "sample-blue") {
			colors = append(colors, Blue)
			if !bytes.Contains(data, []byte("SPINUP_COLOR=blue")) {
				t.Fatal(string(data))
			}
		}
		if strings.Contains(args, "sample-green") {
			colors = append(colors, Green)
			if !bytes.Contains(data, []byte("SPINUP_COLOR=green")) {
				t.Fatal(string(data))
			}
		}
		if !bytes.Contains(data, []byte("0123456789ab")) {
			t.Fatal("image suffix does not use HEAD")
		}
		plain, err := os.ReadFile(filepath.Join(c.Dir, "app.env"))
		if err != nil || !bytes.Contains(plain, []byte("A_LIMIT=true\nZ_LIMIT=2\n")) {
			t.Fatalf("app.env: %s %v", plain, err)
		}
		info, err := os.Stat(c.Dir)
		if err != nil || info.Mode().Perm() != 0700 {
			t.Fatalf("private directory: %v %v", info, err)
		}
	}
	if err := Deploy(context.Background(), o, d); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(colors, []string{Blue, Green}) {
		t.Fatalf("colors: %v", colors)
	}
	if len(r.dirs) != 3 {
		t.Fatalf("Compose calls: %d", len(r.dirs))
	}
	var got struct {
		Mode  string `json:"mode"`
		Valid bool   `json:"valid"`
		Ready bool   `json:"deploy_ready"`
		Files []struct {
			Path   string `json:"path"`
			SHA256 string `json:"sha256"`
		} `json:"files"`
		Names      []string `json:"secret_names"`
		Unresolved []string `json:"unresolved"`
		Unverified []string `json:"unverified"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Mode != "offline" || !got.Valid || got.Ready {
		t.Fatalf("result: %s", out.String())
	}
	if !reflect.DeepEqual(got.Names, []string{"ACCESS_TOKEN", "DATABASE_URL", "POSTGRES_PASSWORD"}) {
		t.Fatal(got.Names)
	}
	for _, list := range [][]string{got.Names, got.Unresolved, got.Unverified} {
		if !slices.IsSorted(list) {
			t.Fatal(list)
		}
	}
	paths := []string{}
	for _, f := range got.Files {
		paths = append(paths, f.Path)
		if len(f.SHA256) != 64 {
			t.Fatalf("invalid hash: %+v", f)
		}
	}
	if !slices.IsSorted(paths) {
		t.Fatal(paths)
	}
	for _, want := range []string{".env", "app.env", ServicesComposeFile, PublicRoutesFile, "compose.yml", "compose.edge.yml"} {
		if !slices.Contains(paths, want) {
			t.Errorf("missing file: %s", want)
		}
	}
	for _, want := range []string{"SPINUP_COLOR", "API_IMAGE", "DEPLOY_UID", "DEPLOY_GID", "PUBLIC_ORIGIN"} {
		if !slices.Contains(got.Unresolved, want) {
			t.Errorf("missing substitution: %s", want)
		}
	}
	if strings.Contains(out.String(), o.Dir) || strings.Contains(out.String(), r.dirs[0]) || strings.Contains(out.String(), "inherited-value") {
		t.Fatal(out.String())
	}
	first := out.String()
	out.Reset()
	if err := Deploy(context.Background(), o, d); err != nil {
		t.Fatal(err)
	}
	if out.String() != first {
		t.Fatal("preview is not deterministic")
	}
	assertOfflineCleanup(t, r)
}

func TestOfflineFailuresAndCleanup(t *testing.T) {
	for _, scenario := range []string{"Compose failure", "cancellation"} {
		t.Run(scenario, func(t *testing.T) {
			o, d, r, out := offlineFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if scenario == "cancellation" {
				r.cancel = cancel
			} else {
				r.fail = true
			}
			err := Deploy(ctx, o, d)
			if err == nil || !offlineHasTry(err) {
				t.Fatalf("error: %v", err)
			}
			if strings.Contains(err.Error(), "private output") || strings.Contains(err.Error(), r.dirs[0]) {
				t.Fatal(err)
			}
			if out.Len() != 0 {
				t.Fatal(out.String())
			}
			assertOfflineCleanup(t, r)
		})
	}
}

func TestOfflineRejectsInputsBeforeCompose(t *testing.T) {
	for _, scenario := range []string{"no dry run", "resume", "redeploy", "missing names", "invalid name", "overlap", "unknown TOML", "managed drift", "project app.env", "reserved secrets source", "hidden secrets source", "nested secrets source"} {
		t.Run(scenario, func(t *testing.T) {
			o, d, r, _ := offlineFixture(t)
			switch scenario {
			case "no dry run":
				o.DryRun = false
			case "resume":
				o.Resume = true
			case "redeploy":
				o.Redeploy = true
			case "missing names":
				o.SecretNames = nil
			case "invalid name":
				o.SecretNames = append(o.SecretNames, "../invalid")
			case "overlap":
				o.SecretNames = append(o.SecretNames, "A_LIMIT")
			case "unknown TOML":
				writeTree(t, o.Dir, map[string]string{"deploy/environments/production.toml": "unknown = true\n"})
			case "managed drift":
				writeTree(t, o.Dir, map[string]string{"deploy/compose.yml": "services: {}\n"})
			case "hidden secrets source":
				writeTree(t, o.Dir, map[string]string{"deploy/.private/secrets/value": "unused\n"})
			case "nested secrets source":
				writeTree(t, o.Dir, map[string]string{"deploy/nested/environments/secrets/value": "unused\n"})
			case "reserved secrets source":
				writeTree(t, o.Dir, map[string]string{"deploy/secrets/value": "unused\n"})
			case "project app.env":
				writeTree(t, o.Dir, map[string]string{"deploy/app.env": "LOCAL=1\n"})
			}
			err := Deploy(context.Background(), o, d)
			if err == nil || !offlineHasTry(err) {
				t.Fatalf("error: %v", err)
			}
			if scenario == "missing names" && !strings.Contains(err.Error(), "ACCESS_TOKEN, DATABASE_URL, POSTGRES_PASSWORD") {
				t.Fatal(err)
			}
			if len(r.dirs) != 0 {
				t.Fatalf("Compose ran before validation: %v", r.calls)
			}
		})
	}
}

func TestOfflineRejectsFileReferences(t *testing.T) {
	for _, input := range []string{
		"env_file: ../.env", "env_file: /tmp/forbidden", "env_file: secrets/value", "env_file: absent.env",
		"env_file: {path: app.env}", "env_file: [{path: ../.env, required: false}]", "env_file: ${ENV_PATH:-app.env}",
		"label_file: ../labels", "extends: {file: ../compose.yml, service: api}",
	} {
		t.Run(input, func(t *testing.T) {
			o, d, r, _ := offlineFixture(t)
			writeTree(t, o.Dir, map[string]string{"deploy/compose.override.yml": "services:\n  helper:\n    " + input + "\n"})
			err := Deploy(context.Background(), o, d)
			if err == nil || !offlineHasTry(err) {
				t.Fatalf("error: %v", err)
			}
			if len(r.dirs) != 0 {
				t.Fatalf("Compose ran for unsafe input: %v", r.calls)
			}
		})
	}
	for _, input := range []string{
		"include: [../compose.yml]", "include: [{path: compose.override.yml, env_file: ../.env}]",
		"include: [{path: compose.override.yml, project_directory: /tmp}]",
		"secrets: {credential: {file: ../secrets/credential}}", "configs: {settings: {file: /tmp/settings}}",
	} {
		t.Run(input, func(t *testing.T) {
			o, d, r, _ := offlineFixture(t)
			writeTree(t, o.Dir, map[string]string{"deploy/compose.override.yml": input + "\nservices: {}\n"})
			err := Deploy(context.Background(), o, d)
			if err == nil || !offlineHasTry(err) {
				t.Fatalf("error: %v", err)
			}
			if len(r.dirs) != 0 {
				t.Fatal("Compose ran for unsafe input")
			}
		})
	}
	for _, name := range []string{"deploy/compose.override.yml", "deploy/environments/production.toml", "spinup.toml"} {
		t.Run("symlink/"+name, func(t *testing.T) {
			o, d, r, _ := offlineFixture(t)
			path := filepath.Join(o.Dir, name)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(o.Dir, "secrets", "value"), path); err != nil {
				t.Fatal(err)
			}
			if err := Deploy(context.Background(), o, d); err == nil {
				t.Fatal("accepted a symlink")
			}
			if len(r.dirs) != 0 {
				t.Fatal("Compose ran for a symlink")
			}
		})
	}
}

func TestOfflineBackupInventoryAndOverlays(t *testing.T) {
	for _, backend := range []string{"pgbackrest", "pgdump", "walg"} {
		t.Run(backend, func(t *testing.T) {
			o, d, r, out := offlineFixture(t)
			data, err := os.ReadFile(filepath.Join(o.Dir, "spinup.toml"))
			if err != nil {
				t.Fatal(err)
			}
			config := strings.Replace(string(data), "modules = ['jobs']", "modules = ['jobs', 'backups']", 1) + "\n[backups]\nbackend = '" + backend + "'\n"
			writeTree(t, o.Dir, map[string]string{
				"spinup.toml":                       config,
				"deploy/compose.backups.yml":        "services: {}\n",
				"deploy/compose.backups-walg.yml":   "services: {}\n",
				"deploy/compose.extra.yml":          "services: {}\n",
				"deploy/pgbackrest/pgbackrest.conf": "[global]\nrepo1-type=s3\nrepo1-cipher-type=aes-256-cbc\n",
			})
			lock, err := manifest.Load(filepath.Join(o.Dir, "spinup.lock"))
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"deploy/compose.backups.yml", "deploy/compose.backups-walg.yml"} {
				lock.Files[name] = manifest.FileEntry{Class: manifest.Managed, Template: "backup.yml", Hash: manifest.Hash([]byte("services: {}\n")), Mode: "0644"}
			}
			if err := lock.Save(filepath.Join(o.Dir, "spinup.lock")); err != nil {
				t.Fatal(err)
			}
			need := []string{}
			if backend == "pgbackrest" {
				need = slices.Clone(backupStorageNames)
			}
			if backend == "walg" {
				need = []string{"WALG_LIBSODIUM_KEY", "WALG_S3_PREFIX"}
			}
			if len(need) > 0 {
				err := Deploy(context.Background(), o, d)
				if err == nil || !strings.Contains(err.Error(), "required secret names are missing") {
					t.Fatalf("missing names: %v", err)
				}
				if len(r.dirs) != 0 {
					t.Fatal("Compose ran with missing backup names")
				}
			}
			o.SecretNames = append(o.SecretNames, need...)
			if err := Deploy(context.Background(), o, d); err != nil {
				t.Fatal(err)
			}
			edge := strings.Join(r.calls[len(r.calls)-1].Args, " ")
			if !strings.Contains(edge, "compose.extra.yml") {
				t.Fatal(edge)
			}
			for _, suffix := range []string{"compose.backups.yml", "compose.backups-walg.yml"} {
				selected := backend == "pgbackrest" && suffix == "compose.backups.yml" || backend == "walg" && suffix == "compose.backups-walg.yml"
				if strings.Contains(edge, suffix) != selected {
					t.Fatalf("backend %s: %s", backend, edge)
				}
			}
			if strings.Contains(out.String(), "PGBACKREST_REPO1_S3_KEY_SECRET=") {
				t.Fatal(out.String())
			}
			assertOfflineCleanup(t, r)
		})
	}
}

func TestOfflineRenderedPack(t *testing.T) {
	o, d, r, _ := offlineFixture(t)
	config, err := os.ReadFile(filepath.Join(o.Dir, "spinup.toml"))
	if err != nil {
		t.Fatal(err)
	}
	writeTree(t, o.Dir, map[string]string{"spinup.toml": strings.Replace(string(config), "modules = ['jobs']", "modules = ['jobs', 'backups']", 1)})
	o.SecretNames = append(o.SecretNames, backupStorageNames...)
	tree := testutil.RenderPack(t, []string{"base", "api", "deploy", "backups"}, map[string]any{
		"app_name": "sample", "module": "example.com/sample", "modules": "jobs,backups", "monitoring_profile": "none",
	})
	err = fs.WalkDir(tree, "deploy", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(tree, name)
		if err != nil {
			return err
		}
		writeTree(t, o.Dir, map[string]string{name: string(data)})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	lock := manifest.New()
	if err := lock.Save(filepath.Join(o.Dir, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	r.inspect = func(c runexec.Cmd) {
		if !slices.Contains(c.Args, "*") {
			t.Fatal("profiles are not enabled")
		}
	}
	if err := Deploy(context.Background(), o, d); err != nil {
		t.Fatal(err)
	}
	assertOfflineCleanup(t, r)
}

func TestOfflineLateFailureAndCancellation(t *testing.T) {
	for _, scenario := range []string{"green", "edge", "cancelled before start"} {
		t.Run(scenario, func(t *testing.T) {
			o, d, r, _ := offlineFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if scenario == "cancelled before start" {
				cancel()
			}
			r.inspect = func(c runexec.Cmd) {
				if strings.Contains(strings.Join(c.Args, " "), "-p sample-"+scenario+" ") || scenario == "edge" && len(r.dirs) == 3 {
					r.fail = true
				}
			}
			if err := Deploy(ctx, o, d); err == nil {
				t.Fatal("preview succeeded")
			}
			assertOfflineCleanup(t, r)
		})
	}
}

func TestOfflineSuppliedOriginAndInventoryHashes(t *testing.T) {
	o, d, r, out := offlineFixture(t)
	data, err := os.ReadFile(filepath.Join(o.Dir, "spinup.toml"))
	if err != nil {
		t.Fatal(err)
	}
	config := strings.Replace(string(data), "protected = true", "protected = true\npublic_url = 'https://app.example.com'", 1)
	writeTree(t, o.Dir, map[string]string{"spinup.toml": config})
	hashes := map[string]string{}
	r.inspect = func(c runexec.Cmd) {
		if len(r.dirs) == 1 {
			err := filepath.WalkDir(c.Dir, func(name string, entry fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if entry.IsDir() {
					return nil
				}
				data, err := os.ReadFile(name)
				if err != nil {
					return err
				}
				rel, err := filepath.Rel(c.Dir, name)
				if err != nil {
					return err
				}
				hashes[filepath.ToSlash(rel)] = fmt.Sprintf("%x", sha256.Sum256(data))
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := Deploy(context.Background(), o, d); err != nil {
		t.Fatal(err)
	}
	var got offlineResult
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{"PUBLIC_ORIGIN", "PUBLIC_HOST"} {
		if slices.Contains(got.Unresolved, input) {
			t.Fatal(got.Unresolved)
		}
	}
	for _, file := range got.Files {
		if hashes[file.Path] != file.SHA256 {
			t.Fatalf("file hash: %+v", file)
		}
	}
	assertOfflineCleanup(t, r)
}

func offlineHasTry(err error) bool {
	var display *ui.Error
	return strings.Contains(err.Error(), "Try:") || errors.As(err, &display) && display.Try != ""
}

func TestOfflineAllowsServiceMetadata(t *testing.T) {
	o, d, r, _ := offlineFixture(t)
	writeTree(t, o.Dir, map[string]string{"deploy/compose.override.yml": "services:\n  custom:\n    image: example:fixed\n    labels: {file: /tmp/label, env_file: label}\n    environment: {file: /tmp/value, env_file: value}\n"})
	if err := Deploy(context.Background(), o, d); err != nil {
		t.Fatal(err)
	}
	assertOfflineCleanup(t, r)
}
