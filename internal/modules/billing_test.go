package modules

import (
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/templates"
)

func TestSelectBilling(t *testing.T) {
	t.Parallel()
	lock := manifest.New()
	lock.Packs = []string{"base", "api", "web"}
	lock.Answers = map[string]any{"app_name": "demo", "module": "example.com/demo", "db_version": "18"}
	got, err := Select(t.Context(), SelectOptions{Config: &project.Config{}, Lock: lock, FS: templates.Embedded(), Names: []string{"billing"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Added, ",") != "auth,billing,jobs" || strings.Join(got.Required, ",") != "auth,jobs" {
		t.Fatalf("selection=%+v", got)
	}
	lock.Packs = []string{"base", "api"}
	if _, err := Select(t.Context(), SelectOptions{Config: &project.Config{}, Lock: lock, FS: templates.Embedded(), Names: []string{"billing"}}); err == nil || !strings.Contains(err.Error(), "API-only") {
		t.Fatalf("error=%v", err)
	}
}

func TestBillingNextSteps(t *testing.T) {
	for _, want := range []string{
		"[billing]", "[[billing.plans]]", "spinup g billing", "stripe.New", "stripe.WithBaseURL",
		"kitbilling.New", "kitbilling.WithJobs",
		"kitbilling.WithPublicOrigin", "kitbilling.WithWebhookSecrets", "kitbilling.WithLogger",
		"kitbilling.WithAPIKeys(keyStore)", "apikeys.WithSessionOnly(kitbilling.SessionPrefix)",
		"app.WithRoutes(billingSvc.Routes(authn))", `app.WithCommand("billing", billingSvc.Command())`,
		"billingSvc.Register(w)", "spinup secrets set STRIPE_SECRET_KEY", "spinup secrets set STRIPE_WEBHOOK_SECRET",
		"Stripe Dashboard", "2026-10-28.endive", "Customer Portal", "stripe listen --forward-to localhost:5173/api/billing/webhook",
		"spinup db migrate", "billing-drift", "billing-wired",
		"api/internal/billing/hooks.go",
	} {
		if !strings.Contains(BillingNextSteps(), want) {
			t.Errorf("missing %q", want)
		}
	}
	// The wiring part starts with the review rule of ADR 0044 section 11.5.
	steps := BillingNextSteps()
	rule := "Next: after the merge, check api/cmd/api/main.go and api/cmd/worker/main.go, and add only what is missing."
	if !strings.Contains(steps, rule) || strings.Index(steps, rule) > strings.Index(steps, "kitbilling.New") {
		t.Errorf("the review rule is missing, or it comes after the wiring: %q", rule)
	}
	// Both programs call the hooks after the constructor and before Register and Routes (ADR 0052 section 17.2).
	if n := strings.Count(steps, " appbilling.Hooks(billingSvc)\n"); n != 2 {
		t.Errorf("the code of the steps calls appbilling.Hooks(billingSvc) %d times, want 2 (API and worker)", n)
	}
	_, worker, found := strings.Cut(steps, "Next: in api/cmd/worker/main.go")
	if !found {
		t.Fatal("the next steps have no worker part")
	}
	if call, register := strings.Index(worker, "appbilling.Hooks(billingSvc)"), strings.Index(worker, "billingSvc.Register(w)"); call < 0 || call > register {
		t.Errorf("the worker steps call the hooks at %d and Register at %d, want the hooks first", call, register)
	}
	for _, gone := range []string{"paste", "leaves main.go", "leaves the main.go", "does not change main.go"} {
		if strings.Contains(steps, gone) {
			t.Errorf("the next steps say %q", gone)
		}
	}
	// A plan grants no role since ADR 0043 section 12.5.
	for _, gone := range []string{"WithRoles", "api/internal/roles", `role = "pro"`} {
		if strings.Contains(BillingNextSteps(), gone) {
			t.Errorf("the next steps still name %q", gone)
		}
	}
}
