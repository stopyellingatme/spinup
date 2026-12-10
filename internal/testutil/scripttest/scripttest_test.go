package scripttest

import (
	"context"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"

	"github.com/stopyellingatme/spinup/internal/cloud/digitalocean/dofake"
	"github.com/stopyellingatme/spinup/internal/testutil"
)

func TestScripts(t *testing.T) {
	root := testutil.RepoRoot(t)
	candidates, err := filepath.Glob(filepath.Join(root, "testdata", "script", "*.txtar"))
	if err != nil {
		t.Fatal(err)
	}
	pattern := os.Getenv("SPINUP_SCRIPT_RUN")
	if _, err := path.Match(pattern, ""); err != nil {
		t.Fatalf("select scripts: %v\nTry: use a valid SPINUP_SCRIPT_RUN glob", err)
	}
	var files []string
	for _, file := range candidates {
		name := strings.TrimSuffix(filepath.Base(file), ".txtar")
		if strings.HasPrefix(name, "app_gate_") && os.Getenv("SPINUP_APP_GATE") != "1" {
			continue
		}
		if pattern != "" {
			matches, err := path.Match(pattern, name)
			if err != nil {
				t.Fatal(err)
			}
			if !matches {
				continue
			}
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		t.Skipf("no scripts match SPINUP_SCRIPT_RUN=%q (app gates require SPINUP_APP_GATE=1)", pattern)
	}
	binDir := t.TempDir()
	binary := filepath.Join(binDir, "spinup")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	// Building this test binary is the permitted os/exec exception.
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", binary, filepath.Join(root, "cmd", "spinup"))
	cmd.Dir = root
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build spinup: %v\n%s\nTry: correct the build failure", err, output)
	}
	// Scripts get their own HOME, so pin the Go caches to the real ones. Otherwise an
	// app-gate build would start with an empty module cache and fail offline.
	goEnv := exec.CommandContext(t.Context(), "go", "env", "GOCACHE", "GOMODCACHE")
	goEnv.Dir = root
	out, err := goEnv.Output()
	if err != nil {
		t.Fatalf("go env: %v\nTry: check the Go installation", err)
	}
	caches := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(caches) != 2 {
		t.Fatalf("go env printed %q, want two lines", out)
	}
	removeNode, err := removeNodeEnv()
	if err != nil {
		t.Fatal(err)
	}
	tenancyVersions, err := tenancyEnv()
	if err != nil {
		t.Fatal(err)
	}
	// Find bun once, in the test process, for [bun] and nonode (ADR 0039 section 12.11.2).
	bun := findScriptBun(t)
	cmds := map[string]func(ts *testscript.TestScript, neg bool, args []string){
		// dofake start runs the DigitalOcean API fake and points the CLI at it.
		"dofake": func(ts *testscript.TestScript, neg bool, args []string) {
			if neg || len(args) != 1 || args[0] != "start" {
				ts.Fatalf("usage: dofake start")
			}
			srv := dofake.New(dofake.Options{ClientID: "spinup-test-client", StaticTokens: []string{"static-test-token"}})
			url := srv.Start()
			ts.Defer(srv.Close)
			ts.Setenv("SPINUP_DO_API_BASE", url)
			ts.Setenv("SPINUP_DO_OAUTH_BASE", url)
			ts.Setenv("SPINUP_DO_CLIENT_ID", "spinup-test-client")
			ts.Setenv("SPINUP_CREDENTIALS_DIR", ts.MkAbs("creds"))
			ts.Setenv("SPINUP_BROWSER", "curl -fsSL")
		},
		// stripefake runs the in-memory Stripe fake of the kit (ADR 0032 §5). See the package doc.
		"stripefake": stripeFakeCmd,
		// migration <VAR> <name> sets VAR to the path of the one app migration
		// with that name (ADR 0043 section 3.9).
		"migration": migrationCmd,
		"mkversion": func(ts *testscript.TestScript, neg bool, args []string) {
			if neg || len(args) < 1 || len(args) > 2 {
				ts.Fatalf("usage: mkversion <version> [overlay-dir]")
			}
			if err := makeVersion(root, ts.MkAbs("templates"), args[0], overlayArg(ts, args)); err != nil {
				ts.Fatalf("mkversion: %v", err)
			}
		},
	}
	for name, cmd := range bunCmds(bun) {
		cmds[name] = cmd
	}
	testscript.Run(t, testscript.Params{
		Files: files,
		// [env:NAME] is true when the environment variable NAME is set and not empty.
		// [bun] is true when a bun at or above the floor exists.
		Condition: func(cond string) (bool, error) {
			if cond == "bun" {
				return bunCondition(bun)
			}
			name, ok := strings.CutPrefix(cond, "env:")
			if !ok || name == "" {
				return false, fmt.Errorf("unknown condition %q\nTry: use [env:NAME] or a built-in condition", cond)
			}
			return os.Getenv(name) != "", nil
		},
		Cmds: cmds,
		Setup: func(env *testscript.Env) error {
			env.Values[stripeKey{}] = &stripeState{}
			env.Values[noNodeKey{}] = &noNodeState{}
			// Scripts have their own HOME, so give git an identity for commits.
			for key, value := range map[string]string{
				"GIT_AUTHOR_NAME": "spinup test", "GIT_AUTHOR_EMAIL": "test@example.com",
				"GIT_COMMITTER_NAME": "spinup test", "GIT_COMMITTER_EMAIL": "test@example.com",
			} {
				env.Setenv(key, value)
			}
			env.Setenv("GOCACHE", caches[0])
			env.Setenv("GOMODCACHE", caches[1])
			// The docker CLI finds its context (Docker Desktop's socket) through ~/.docker.
			if dir := dockerConfig(); dir != "" {
				env.Setenv("DOCKER_CONFIG", dir)
			}
			for _, key := range []string{"GOTOOLCHAIN", "GOFLAGS", "GOPROXY", "PATH", "DATABASE_URL", "CI"} {
				if value, ok := os.LookupEnv(key); ok {
					env.Setenv(key, value)
				}
			}
			// Scripts that migrate must not share a database: give each one its own.
			if base := os.Getenv("DATABASE_URL"); base != "" {
				url, err := scriptDatabase(env, base)
				if err != nil {
					return err
				}
				env.Setenv("DATABASE_URL", url)
			}
			// SPINUP_REPO lets app-gate scripts point SPINUP_KIT_REPLACE at $SPINUP_REPO/kit.
			env.Setenv("SPINUP_REPO", root)
			// REMOVE_NODE_SINCE and REMOVE_NODE_BEFORE frame the window of 0007 and 0008.
			for key, value := range removeNode {
				env.Setenv(key, value)
			}
			// TENANCY_SINCE and TENANCY_BEFORE frame the window of 0009_tenancy (ADR 0043).
			for key, value := range tenancyVersions {
				env.Setenv(key, value)
			}
			// Each script gets its own spies of testutil.WriteSpies, and a final check of
			// their log (ADR 0041 section 17.7).
			spyBin, err := scriptSpies(env)
			if err != nil {
				return err
			}
			env.Setenv("PATH", strings.Join([]string{binDir, spyBin, env.Getenv("PATH")}, string(os.PathListSeparator)))
			env.Setenv("HOME", env.WorkDir)
			env.Setenv("SPINUP_NO_UPDATE_CHECK", "1")
			env.Setenv("NO_COLOR", "1")
			return nil
		},
	})
}

// noNodeKey is the testscript value key of the no-node state of one script.
type noNodeKey struct{}

// noNodeState holds the spy of one script after nonode. Setup stores one for each script.
// wantCalls is true after "! nonode-check" passed: the script called the spy on purpose.
type noNodeState struct {
	env       *testutil.NoNode
	wantCalls bool
}

// scriptSpies writes the spies of one script (testutil.WriteSpies) to a new directory of the
// subtest and returns the directory to put first on PATH. When the script ends, a call of one of
// these spies, or of the spy of nonode, fails the script (ADR 0041 section 17.7).
func scriptSpies(env *testscript.Env) (string, error) {
	tb, ok := env.T().(testing.TB)
	if !ok {
		return "", fmt.Errorf("give the script its spies: the runner is not a testing.TB\nTry: run the scripts with testscript.Run")
	}
	bin, log, err := testutil.WriteSpies(tb.TempDir())
	if err != nil {
		return "", err
	}
	state, _ := env.Values[noNodeKey{}].(*noNodeState)
	env.Defer(func() {
		calls, err := testutil.SpyCalls(log)
		if err != nil {
			tb.Errorf("no-node guard: %v", err)
			return
		}
		if state != nil && state.env != nil && !state.wantCalls {
			more, err := state.env.Calls()
			if err != nil {
				tb.Errorf("no-node guard: %v", err)
				return
			}
			calls += more
		}
		if calls != "" {
			tb.Errorf("no-node guard: the script called a blocked tool:\n%sTry: run each JavaScript tool as bun --bun or bunx --bun. A script must never call Node", calls)
		}
	})
	return bin, nil
}

// scriptBun is the bun that FindBun found in the test process, or "" when there is none.
type scriptBun string

// findScriptBun finds bun once in the test process. The script environment has HOME=$WORK,
// so a lookup in a script would miss $HOME/.spinup-ci/bin.
func findScriptBun(t *testing.T) scriptBun {
	t.Helper()
	if runtime.GOOS == "windows" {
		return ""
	}
	path, ok := testutil.FindBun(t)
	if !ok {
		return ""
	}
	return scriptBun(path)
}

// bunCondition is [bun]. With CI set (not on Windows), a missing bun is an error, so a CI job
// never skips a bun script by accident (ADR 0039 ruling 12.14.9).
func bunCondition(bun scriptBun) (bool, error) {
	if bun != "" {
		return true, nil
	}
	if os.Getenv("CI") != "" && runtime.GOOS != "windows" {
		floor, err := testutil.BunFloor()
		if err != nil {
			return false, err
		}
		return false, fmt.Errorf("condition [bun]: no bun %s or later was found in SPINUP_BUN, PATH, or $HOME/.spinup-ci/bin, and CI is set\nTry: run scripts/ci/install-tools.sh bun", floor)
	}
	return false, nil
}

// migrationCmd is the script command migration <VAR> <name>.
func migrationCmd(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 2 {
		ts.Fatalf("usage: migration <VAR> <name>")
	}
	rel, err := migrationPath(ts.MkAbs("."), args[1])
	if err != nil {
		ts.Fatalf("migration: %v", err)
	}
	ts.Setenv(args[0], rel)
}

// migrationPath returns the path api/db/migrations/<number>_<name>.sql of the one
// app migration under dir with that name. The number is all digits.
func migrationPath(dir, name string) (string, error) {
	const migrations = "api/db/migrations"
	entries, err := os.ReadDir(filepath.Join(dir, migrations))
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %w\nTry: run the command in the root of a generated app", migrations, err)
	}
	var found []string
	for _, e := range entries {
		number, rest, ok := strings.Cut(e.Name(), "_")
		if !ok || e.IsDir() || rest != name+".sql" || number == "" || strings.Trim(number, "0123456789") != "" {
			continue
		}
		found = append(found, migrations+"/"+e.Name())
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("no file in %s has the name %q\nTry: check the name of the migration, without its number and .sql", migrations, name)
	case 1:
		return found[0], nil
	default:
		return "", fmt.Errorf("%d files in %s have the name %q: %s\nTry: give each migration its own name", len(found), migrations, name, strings.Join(found, ", "))
	}
}

func TestMigrationPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	migrations := filepath.Join(dir, "api", "db", "migrations")
	if err := os.MkdirAll(migrations, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"00001_init.sql", "00013_create_notes.sql", "00014_notes.sql", "00015_twice.sql", "00016_twice.sql", "x1_odd.sql"} {
		if err := os.WriteFile(filepath.Join(migrations, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ name, want, err string }{
		{"create_notes", "api/db/migrations/00013_create_notes.sql", ""},
		{"notes", "api/db/migrations/00014_notes.sql", ""},
		{"missing", "", "no file"},
		{"odd", "", "no file"},
		{"twice", "", "2 files"},
	} {
		got, err := migrationPath(dir, tc.name)
		if tc.err == "" && (err != nil || got != tc.want) {
			t.Errorf("migrationPath(%q) = %q, %v, want %q", tc.name, got, err, tc.want)
		}
		if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err) || !strings.Contains(err.Error(), "\nTry:")) {
			t.Errorf("migrationPath(%q) error = %v, want %q and a Try line", tc.name, err, tc.err)
		}
	}
	if _, err := migrationPath(t.TempDir(), "notes"); err == nil || !strings.Contains(err.Error(), "\nTry:") {
		t.Errorf("migrationPath with no directory = %v", err)
	}
}

// bunCmds returns the script commands bunwarm, nonode, and nonode-check (ADR 0039 section
// 12.11.2). bunwarm and nonode change the environment of the rest of the script.
func bunCmds(bun scriptBun) map[string]func(ts *testscript.TestScript, neg bool, args []string) {
	return map[string]func(ts *testscript.TestScript, neg bool, args []string){
		// bunwarm <lockfile> copies the cache entries of lockfile to $WORK/bun-cache, selects
		// the copy, and blocks the network by proxy.
		"bunwarm": func(ts *testscript.TestScript, neg bool, args []string) {
			if neg || len(args) != 1 {
				ts.Fatalf("usage: bunwarm <lockfile>")
			}
			dst := filepath.Join(ts.Getenv("WORK"), "bun-cache")
			if err := testutil.CopyBunCache(ts.MkAbs(args[0]), dst); err != nil {
				ts.Fatalf("bunwarm: %v", err)
			}
			ts.Setenv("BUN_INSTALL_CACHE_DIR", dst)
			for key, value := range testutil.ProxyBlock() {
				ts.Setenv(key, value)
			}
		},
		// nonode puts the spy node and the shadow PATH first for the rest of the script.
		"nonode": func(ts *testscript.TestScript, neg bool, args []string) {
			if neg || len(args) != 0 {
				ts.Fatalf("usage: nonode")
			}
			if bun == "" {
				ts.Fatalf("nonode: no bun at or above the floor was found\nTry: start the script with [!bun] skip, or run scripts/ci/install-tools.sh bun")
			}
			state, _ := ts.Value(noNodeKey{}).(*noNodeState)
			if state == nil || state.env != nil {
				ts.Fatalf("nonode: the script already ran nonode\nTry: run nonode once, after bunwarm")
			}
			base := []string{"PATH=" + ts.Getenv("PATH"), "BUN_INSTALL_CACHE_DIR=" + ts.Getenv("BUN_INSTALL_CACHE_DIR")}
			n, err := testutil.BuildNoNode(ts.MkAbs(filepath.Join(ts.Getenv("WORK"), ".nonode")), string(bun), base)
			if err != nil {
				ts.Fatalf("nonode: %v", err)
			}
			for _, entry := range n.Env {
				key, value, _ := strings.Cut(entry, "=")
				ts.Setenv(key, value)
			}
			state.env = &n
		},
		// nonode-check fails when the spy log has content. "! nonode-check" fails when it is empty.
		"nonode-check": func(ts *testscript.TestScript, neg bool, args []string) {
			if len(args) != 0 {
				ts.Fatalf("usage: nonode-check")
			}
			state, _ := ts.Value(noNodeKey{}).(*noNodeState)
			if state == nil || state.env == nil {
				ts.Fatalf("nonode-check: the script did not run nonode\nTry: run nonode before nonode-check")
			}
			calls, err := state.env.Calls()
			if err != nil {
				ts.Fatalf("nonode-check: %v", err)
			}
			switch {
			case neg && calls == "":
				ts.Fatalf("nonode-check: the spy log is empty, want a node call")
			case !neg && calls != "":
				ts.Fatalf("nonode-check: a blocked tool was called:\n%s\nTry: run each JavaScript tool as bun --bun or bunx --bun", calls)
			case neg:
				state.wantCalls = true
			}
		},
	}
}

func overlayArg(ts *testscript.TestScript, args []string) string {
	if len(args) < 2 {
		return ""
	}
	return ts.MkAbs(args[1])
}

// makeVersion writes a synthetic template version for SPINUP_TEMPLATES_DIR (ADR 0006 §3):
// <dir>/<version>/packs and stackversions.yaml copied from the repository, then the files of
// overlay (which mirrors that layout) copied on top. Each line of <overlay>/DELETE names a
// path, relative to the version directory, to remove.
func makeVersion(root, dir, version, overlay string) error {
	target := filepath.Join(dir, version)
	if err := os.CopyFS(filepath.Join(target, "packs"), os.DirFS(filepath.Join(root, "internal", "templates", "packs"))); err != nil {
		return err
	}
	stack, err := os.ReadFile(filepath.Join(root, "internal", "stackversions", "stackversions.yaml"))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(target, "stackversions.yaml"), stack, 0o644); err != nil {
		return err
	}
	if overlay == "" {
		return nil
	}
	return filepath.WalkDir(overlay, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(overlay, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if rel == "DELETE" {
			for _, line := range strings.Split(string(data), "\n") {
				if line = strings.TrimSpace(line); line != "" {
					if err := os.RemoveAll(filepath.Join(target, filepath.FromSlash(line))); err != nil {
						return err
					}
				}
			}
			return nil
		}
		dest := filepath.Join(target, rel)
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dest, data, 0o644)
	})
}

// dockerConfig returns the docker CLI configuration of the real user: DOCKER_CONFIG, or
// ~/.docker. Scripts have their own HOME, so the CLI would not find its context.
func dockerConfig() string {
	if value := os.Getenv("DOCKER_CONFIG"); value != "" {
		return value
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".docker")
}

var scriptDatabases atomic.Int64

// scriptDatabase creates a new, empty database next to the one in base (with psql) and returns
// its URL. The database is dropped when the script ends.
func scriptDatabase(env *testscript.Env, base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("parse DATABASE_URL: %w\nTry: export a postgres:// URL", err)
	}
	name := fmt.Sprintf("spinup_script_%d_%d", os.Getpid(), scriptDatabases.Add(1))
	psql := func(sql string) error {
		out, err := exec.CommandContext(context.Background(), "psql", base, "-v", "ON_ERROR_STOP=1", "-qc", sql).CombinedOutput()
		if err != nil {
			return fmt.Errorf("psql %q: %w\n%s\nTry: install the psql client, or unset DATABASE_URL", sql, err, out)
		}
		return nil
	}
	if err := psql("CREATE DATABASE " + name); err != nil {
		return "", err
	}
	env.Defer(func() { _ = psql("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)") })
	u.Path = "/" + name
	return u.String(), nil
}
