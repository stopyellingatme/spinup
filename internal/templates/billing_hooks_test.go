package templates_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/templates"
	"github.com/stopyellingatme/spinup/internal/testutil"
)

const (
	billingHooksPath = "api/internal/billing/hooks.go"
	billingHooksCall = "appbilling.Hooks(billingSvc)"
)

// TestBillingPackHooksScaffold checks the scaffold file of ADR 0052 section 17.2.
func TestBillingPackHooksScaffold(t *testing.T) {
	t.Parallel()
	pack, err := templates.Load(templates.Embedded(), "billing")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, file := range pack.Files {
		if file.Path == billingHooksPath {
			found = true
			if file.Class != "scaffold" {
				t.Errorf("%s has the class %q, want scaffold", billingHooksPath, file.Class)
			}
		}
	}
	if !found {
		t.Fatalf("the billing pack has no %s", billingHooksPath)
	}
}

func billingHooksRender(t *testing.T, packs []string, modules string) fs.FS {
	t.Helper()
	return testutil.RenderPack(t, packs, map[string]any{"app_name": "todo", "module": "example.com/todo", "modules": modules})
}

func readRendered(t *testing.T, fsys fs.FS, path string) string {
	t.Helper()
	data, err := fs.ReadFile(fsys, path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// TestBillingHooksCall checks that each program calls the hooks of the app one
// time, after the constructor and before Register and Routes (ADR 0052 section 17.2).
func TestBillingHooksCall(t *testing.T) {
	t.Parallel()
	tree := billingHooksRender(t, []string{"base", "api", "web", "deploy", "auth", "jobs", "billing"}, "auth,jobs,billing")
	scaffold := readRendered(t, tree, billingHooksPath)
	for _, want := range []string{"package billing", "func Hooks(s *kitbilling.Service)", "OnPaymentFailed", "AttemptCount", "NextPaymentAttempt", "more than one time", "no order", "no text of the event object"} {
		if !strings.Contains(scaffold, want) {
			t.Errorf("%s lacks %q", billingHooksPath, want)
		}
	}
	if _, err := parser.ParseFile(token.NewFileSet(), billingHooksPath, scaffold, parser.AllErrors); err != nil {
		t.Errorf("%s does not parse: %v", billingHooksPath, err)
	}
	for path, after := range map[string]string{
		"api/cmd/api/main.go":    "billingSvc.Routes(",
		"api/cmd/worker/main.go": "billingSvc.Register(w)",
	} {
		src := readRendered(t, tree, path)
		if _, err := parser.ParseFile(token.NewFileSet(), path, src, parser.AllErrors); err != nil {
			t.Errorf("%s does not parse: %v", path, err)
		}
		if n := strings.Count(src, billingHooksCall); n != 1 {
			t.Errorf("%s holds %q %d times, want 1", path, billingHooksCall, n)
			continue
		}
		call, ctor, next := strings.Index(src, billingHooksCall), strings.Index(src, "kitbilling.New("), strings.Index(src, after)
		if ctor < 0 || next < 0 || ctor >= call || call >= next {
			t.Errorf("%s: the constructor is at %d, the call at %d, and %q at %d, want them in that order", path, ctor, call, after, next)
		}
	}
}

// TestBillingHooksAbsent checks that a render with no billing module holds no line of the hooks.
func TestBillingHooksAbsent(t *testing.T) {
	t.Parallel()
	tree := billingHooksRender(t, []string{"base", "api", "web", "deploy", "auth", "jobs"}, "auth,jobs")
	if _, err := fs.Stat(tree, billingHooksPath); err == nil {
		t.Errorf("a render with no billing module has %s", billingHooksPath)
	}
	for _, path := range []string{"api/cmd/api/main.go", "api/cmd/worker/main.go"} {
		src := readRendered(t, tree, path)
		for _, line := range []string{billingHooksCall, "The handlers of the app for billing events"} {
			if strings.Contains(src, line) {
				t.Errorf("%s holds %q with no billing module", path, line)
			}
		}
	}
}
