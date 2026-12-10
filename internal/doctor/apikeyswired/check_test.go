package apikeyswired

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/doctor"
)

func TestWiring(t *testing.T) {
	source := `package main
 func main() {
 keyStore, err := apikeys.NewStore(pool, cfg)
 keyStore.Start(ctx, flush)
 authn, err := auth.New(auth.WithBearer(keyStore))
 app.New(app.WithMiddleware(authn.Middleware()), app.WithMiddleware(keyStore.Middleware()), app.WithRoutes(keyStore.Routes(authn)), app.WithCommand("apikeys", keyStore.Command()), app.WithShutdown(keyStore.Close))
 }`
	if got := checkWiring([]byte(source)); got.Status != doctor.OK {
		t.Fatalf("%+v", got)
	}
	for _, part := range []string{"auth.WithBearer(keyStore)", "keyStore.Start(ctx, flush)", "app.WithMiddleware(keyStore.Middleware())", "app.WithRoutes(keyStore.Routes(authn))", `app.WithCommand("apikeys", keyStore.Command())`, "app.WithShutdown(keyStore.Close)"} {
		t.Run(part, func(t *testing.T) {
			if got := checkWiring([]byte(strings.Replace(source, part, "nil", 1))); got.Status != doctor.Warn {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestMiddlewareOrder(t *testing.T) {
	source := `package main
 func main() {
 provider, _ := flags.New()
 keyStore, _ := apikeys.NewStore(pool, cfg)
 keyStore.Start(ctx, flush)
 authn, _ := auth.New(auth.WithBearer(keyStore))
 app.New(app.WithMiddleware(authn.Middleware()), app.WithMiddleware(keyStore.Middleware()), app.WithMiddleware(provider.Middleware()))
 }`
	if got := checkWiring([]byte(source)); got.Status != doctor.Warn || !strings.Contains(got.Try, "after the auth and flags") {
		t.Fatal(got)
	}
}

func TestMissingTriggers(t *testing.T) {
	got := checkTriggers(t.TempDir())
	if got.Status != doctor.Warn || !strings.Contains(got.Try, "api_keys_audit_truncate") || !strings.Contains(got.Try, "api_key_plans_audit") {
		t.Fatal(got)
	}
}

// packMigrations writes the kit migrations of the audit and apikeys packs into
// a new app root. With tenant, it writes 00014 too, after edit changes it.
func packMigrations(t *testing.T, tenant bool, edit func(string) string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "api", "db", "kit")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"00006_audit_events.sql":    "../../templates/packs/audit/files/api/db/kit/00006_audit_events.sql",
		"00009_api_keys.sql":        "../../templates/packs/apikeys/files/api/db/kit/00009_api_keys.sql",
		"00014_api_keys_tenant.sql": "../../templates/packs/apikeys/files/api/db/kit/00014_api_keys_tenant.sql",
	}
	for name, source := range files {
		if name == "00014_api_keys_tenant.sql" && !tenant {
			continue
		}
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if name == "00014_api_keys_tenant.sql" && edit != nil {
			text = edit(text)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestTenantPlanTrigger(t *testing.T) {
	if got := checkTriggers(packMigrations(t, false, nil)); got.Status != doctor.OK {
		t.Fatalf("before 00014: %+v", got)
	}
	if got := checkTriggers(packMigrations(t, true, nil)); got.Status != doctor.OK {
		t.Fatalf("with 00014: %+v", got)
	}
	// 00014 replaces the plan row trigger. The old trigger of 00009 no longer counts.
	root := packMigrations(t, true, func(sql string) string {
		return strings.Replace(sql, "audit_row_change('', 'tenant_id')", "audit_row_change('user_id', 'user_id')", 1)
	})
	got := checkTriggers(root)
	if got.Status != doctor.Warn || !strings.Contains(got.Try, "api_key_plans FOR EACH ROW EXECUTE FUNCTION audit_row_change('', 'tenant_id');") {
		t.Fatalf("the user form after 00014: %+v", got)
	}
	// A later app migration that attaches the tenant form fixes it.
	if err := os.MkdirAll(filepath.Join(root, "api", "db", "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	fix := "-- +goose Up\nCREATE TRIGGER api_key_plans_audit AFTER INSERT OR UPDATE OR DELETE ON public.api_key_plans FOR EACH ROW EXECUTE FUNCTION audit_row_change('', 'tenant_id');\n"
	if err := os.WriteFile(filepath.Join(root, "api", "db", "migrations", "20261210000000_plans.sql"), []byte(fix), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := checkTriggers(root); got.Status != doctor.OK {
		t.Fatalf("with the fix: %+v", got)
	}
	// Before 00014 the Try line prints the user form.
	if got := checkTriggers(t.TempDir()); !strings.Contains(got.Try, "audit_row_change('user_id', 'user_id')") {
		t.Fatalf("the Try line before 00014: %+v", got)
	}
}
