package templates_test

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	run "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/testutil"
)

func TestTenantLifecycleWiring(t *testing.T) {
	t.Parallel()
	for _, modules := range []string{"auth,jobs", "auth,jobs,billing", "auth,jobs,connect", "auth,jobs,webhooks,sms", "auth,jobs,audit,apikeys,billing,connect,webhooks,sms,llm,live"} {
		t.Run(modules, func(t *testing.T) {
			t.Parallel()
			tree := testutil.RenderPack(t, append([]string{"base", "api", "web"}, strings.Split(modules, ",")...), webAppAnswers(modules))
			api := embedFile(t, tree, "api/cmd/api/main.go")
			worker := embedFile(t, tree, "api/cmd/worker/main.go")
			for _, want := range []string{"tenantAdmin.Routes(authn)", `app.WithCommand("tenants", tenantAdmin.Command())`} {
				if !strings.Contains(api, want) {
					t.Errorf("API lacks %s", want)
				}
			}
			for _, want := range []string{"tenantAdmin.Work(w)", "tenantAdmin.Retention(reg)", "reg.Check(", "reg.Schedule(w, jobs.Daily(3, 30))", "retention.WithMarker(", "tenantAdmin.Mark(ctx, tenantID, reason, reason)"} {
				if !strings.Contains(worker, want) {
					t.Errorf("worker lacks %s", want)
				}
			}
			if strings.Contains(modules, "billing") {
				for _, want := range []string{"tenants.WithMarkCheck(", "billingSvc.DeleteCheck(ctx, q, tenantID)"} {
					if !strings.Contains(api, want) {
						t.Errorf("API lacks %s", want)
					}
				}
			}
			last := -1
			for _, hook := range []struct{ module, name, method, order string }{
				{"billing", "billing.customer", "billingSvc.RemoveTenant", "100"},
				{"connect", "connect.accounts", "connectSvc.RemoveTenantStrict", "200"},
				{"sms", "sms.numbers", "smsSvc.ReleaseTenantNumbers", "400"},
				{"sms", "sms.vendor", "smsSvc.PurgeTenant", "410"},
			} {
				for _, src := range []string{api, worker} {
					present := strings.Contains(modules, hook.module)
					if strings.Contains(src, `Name: "`+hook.name+`"`) != present {
						t.Errorf("hook %s presence differs", hook.name)
					}
					if !present {
						continue
					}
					// The name, the order, and the adapter must sit in one AddHook statement.
					head := `tenantAdmin.AddHook(tenants.Hook{Name: "` + hook.name + `", Order: ` + hook.order + `, Run: `
					at := strings.Index(src, head)
					if at < 0 {
						t.Errorf("hook %s lacks order %s in its own statement", hook.name, hook.order)
						continue
					}
					stmt := src[at+len(head):]
					if end := strings.Index(stmt, "tenantAdmin.AddHook("); end >= 0 {
						stmt = stmt[:end]
					}
					if !strings.Contains(stmt, hook.method) {
						t.Errorf("hook %s does not call %s", hook.name, hook.method)
					}
				}
				if strings.Contains(modules, hook.module) {
					at := strings.Index(worker, `Name: "`+hook.name+`"`)
					if at <= last {
						t.Errorf("hook %s is out of order", hook.name)
					}
					last = at
				}
			}
			if strings.Contains(worker, "voice.agent") {
				t.Error("voice hook must remain an app recipe")
			}
			if strings.Contains(modules, "apikeys") {
				for _, path := range []string{`"/api/tenant/delete"`, `"/api/tenant/exports"`} {
					if !strings.Contains(api, path) {
						t.Errorf("session prefixes lack %s", path)
					}
				}
			}
			if strings.Contains(modules, "webhooks") && !strings.Contains(api, `app.PublicRateLimit("webhook")`) {
				t.Error("webhook lacks its public class")
			}
			for _, path := range []string{"web/src/routes/settings/data/+page.ts", "web/src/routes/settings/data/+page.svelte", "web/src/lib/tenant-lifecycle.ts", "web/src/lib/tenant-lifecycle.test.ts"} {
				if _, err := fs.Stat(tree, path); err != nil {
					t.Error(err)
				}
			}
			session := embedFile(t, tree, "web/src/lib/session.svelte.ts")
			for _, field := range []string{"tenant_state", "delete_after"} {
				if !strings.Contains(session, field) {
					t.Errorf("session drops %s", field)
				}
			}
			layout := embedFile(t, tree, "web/src/routes/+layout.svelte")
			for _, want := range []string{"removalBanner(", "Cancel the removal", "'/settings/data'"} {
				if !strings.Contains(layout, want) {
					t.Errorf("layout lacks %s", want)
				}
			}
		})
	}
}

func TestTenantLifecycleWithoutJobs(t *testing.T) {
	t.Parallel()
	tree := testutil.RenderPack(t, []string{"base", "api", "web", "auth"}, webAppAnswers("auth"))
	for _, path := range []string{"web/src/routes/settings/data/+page.ts", "web/src/routes/settings/data/+page.svelte", "web/src/lib/tenant-lifecycle.ts", "web/src/lib/tenant-lifecycle.test.ts"} {
		if _, err := fs.Stat(tree, path); !os.IsNotExist(err) {
			t.Errorf("unexpected lifecycle file %s: %v", path, err)
		}
	}
	api := embedFile(t, tree, "api/cmd/api/main.go")
	// Without a worker, only the operator list reaches the app mux.
	for _, want := range []string{"tenantAdmin.AdminRoutes(tenantMux, authn)", `mux.Handle("GET /api/admin/tenants", tenantMux)`} {
		if !strings.Contains(api, want) {
			t.Errorf("API lacks %s without jobs", want)
		}
	}
	for _, unwanted := range []string{"tenantAdmin.AdminRoutes(mux,", "/api/admin/tenants/{id}/delete", `mux.Handle("/api/admin/tenants`, `mux.Handle("POST /api/admin/tenants`, `mux.Handle("DELETE /api/admin/tenants`} {
		if strings.Contains(api, unwanted) {
			t.Errorf("API exposes %s without jobs", unwanted)
		}
	}
	for _, path := range []string{"api/cmd/api/main.go", "web/src/routes/+layout.svelte", "web/src/routes/admin/tenants/+page.svelte"} {
		src := embedFile(t, tree, path)
		for _, unwanted := range []string{"tenantAdmin.Routes(", "tenantAdmin.AddHook(", "tenantAdmin.Command(", "removalBanner", "Mark for removal", "Cancel the removal", "/settings/data"} {
			if strings.Contains(src, unwanted) {
				t.Errorf("%s contains %s without jobs", path, unwanted)
			}
		}
	}
}

func TestTenantLifecycleBrowser(t *testing.T) {
	if os.Getenv("SPINUP_WEB_CHECK") != "1" {
		t.Skip("set SPINUP_WEB_CHECK=1 for the browser tests")
	}
	tree := testutil.RenderPack(t, []string{"base", "api", "web", "auth", "jobs"}, webAppAnswers("auth,jobs"))
	dir := filepath.Join(t.TempDir(), "web")
	bunWebCheckWrite(t, tree, dir)
	bun := testutil.RequireBun(t)
	cache := testutil.WarmCache(t, filepath.Join(dir, "bun.lock"), filepath.Join(t.TempDir(), "cache"))
	env := append(os.Environ(), "BUN_INSTALL_CACHE_DIR="+cache)
	bunWebCheckRun(t, dir, bun, env, []string{"install", "--frozen-lockfile", "--offline"})
	bunWebCheckRun(t, dir, bun, env, []string{"--bun", "run", "check"})
	bunWebCheckRun(t, dir, bun, env, []string{"--bun", "run", "test", "src/lib/tenant-lifecycle.test.ts"})
}

func TestTenantLifecycleBuild(t *testing.T) {
	if os.Getenv("SPINUP_LIFECYCLE_BUILD") != "1" {
		t.Skip("set SPINUP_LIFECYCLE_BUILD=1 for the generated build")
	}
	for _, modules := range []string{"auth", "auth,jobs", "auth,jobs,audit,apikeys,billing,connect,webhooks,sms,llm,live"} {
		t.Run(modules, func(t *testing.T) {
			tree := testutil.RenderPack(t, append([]string{"base", "api", "web"}, strings.Split(modules, ",")...), webAppAnswers(modules))
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := fs.WalkDir(tree, "api", func(path string, entry fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				dest := filepath.Join(dir, filepath.FromSlash(path))
				if entry.IsDir() {
					return os.MkdirAll(dest, 0755)
				}
				data, err := fs.ReadFile(tree, path)
				if err != nil {
					return err
				}
				return os.WriteFile(dest, data, 0644)
			}); err != nil {
				t.Fatal(err)
			}
			work := filepath.Join(dir, "go.work")
			if err := os.WriteFile(work, []byte(fmt.Sprintf("go 1.27.0\nuse (\n%q\n%q\n)\n", filepath.Join(dir, "api"), filepath.Join(testutil.RepoRoot(t), "kit"))), 0644); err != nil {
				t.Fatal(err)
			}
			args := []string{"build", "./cmd/api"}
			if strings.Contains(modules, "jobs") {
				args = append(args, "./cmd/worker")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			result, err := (run.OSRunner{}).Run(ctx, run.Cmd{Name: "go", Args: args, Dir: filepath.Join(dir, "api"), Env: []string{"GOWORK=" + work}})
			if err != nil {
				t.Fatalf("generated build: %v\n%s\n%s", err, result.Stdout, result.Stderr)
			}
		})
	}
}
