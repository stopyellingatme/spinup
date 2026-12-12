package templates_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/internal/doctor"
	_ "github.com/stopyellingatme/spinup/internal/doctor/smswired"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/templates"
	"github.com/stopyellingatme/spinup/internal/testutil"
)

// smsPacks and smsModules are the render of the golden row sms (ADR 0050 section 11).
var smsPacks = []string{"base", "api", "web", "auth", "jobs", "webhooks", "sms"}

const smsModules = "auth,jobs,webhooks,sms"

// smsGoldenFiles are the files of the golden row sms.
var smsGoldenFiles = []string{
	"AGENTS.md",
	"api/cmd/api/main.go",
	"api/cmd/worker/main.go",
	"api/db/kit/00021_sms.sql",
	"api/db/kit/00022_sms_number_orders.sql",
	"api/internal/sms/sms.go",
}

// smsSharedLines are the lines of ADR 0050 section 11.3 in both main.go files.
var smsSharedLines = []string{
	`appsms "example.com/todo/api/internal/sms"`,
	`kitsms "github.com/stopyellingatme/spinup/kit/x/sms"`,
	`"github.com/stopyellingatme/spinup/kit/x/sms/twilio"`,
	"var twilioEnv twilio.Env",
	"config.Load(&twilioEnv)",
	"var smsEnv kitsms.Env",
	"config.Load(&smsEnv)",
	"smsOptions, err := smsEnv.Options()",
	"smsProvider, err := twilio.New(cfg, twilioEnv)",
	"case errors.Is(err, kitsms.ErrNotConfigured):",
	"smsOptions = append(smsOptions, kitsms.WithReceiver(smsProvider))",
	"smsSvc, err := kitsms.New(pool, smsSender, append(smsOptions, kitsms.WithLogger(",
	"smsBinding, err := smsSvc.Binding(appsms.HandleInbound)",
	"hookBindings = append(hookBindings, smsBinding)",
	"hookBindings := appwebhooks.Bindings()",
	"kitwebhooks.New(pool, hookBindings,",
}

// smsAPILines are the lines of the API only.
var smsAPILines = []string{`app.WithCommand("sms", smsSvc.Command()),`}

// smsWorkerLines are the lines of the worker only.
var smsWorkerLines = []string{"smsSvc.Work(w)"}

func smsRead(t *testing.T, fsys fs.FS, name string) string {
	t.Helper()
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestSMSPack checks the pack of ADR 0050 section 11.1: its requirements, the classes of its
// files, its fragment, and no page.
func TestSMSPack(t *testing.T) {
	t.Parallel()
	pack, err := templates.Load(templates.Embedded(), "sms")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pack.Requires, []string{"auth", "jobs", "webhooks"}) {
		t.Errorf("requires = %v, want [auth jobs webhooks]", pack.Requires)
	}
	if pack.Description == "" {
		t.Error("the pack has no description")
	}
	classes := map[string]string{}
	for _, file := range pack.Files {
		classes[file.Path] = file.Class
	}
	for path, want := range map[string]string{
		"api/db/kit/00021_sms.sql":               "seed",
		"api/db/kit/00022_sms_number_orders.sql": "seed",
		"api/internal/sms/sms.go":                "scaffold",
	} {
		if got := classes[path]; got != want {
			t.Errorf("%s has the class %q, want %q", path, got, want)
		}
	}
	if len(classes) != 3 {
		t.Errorf("the pack has %d files, want 3: %v", len(classes), classes)
	}
	if _, err := fs.Stat(pack.FS, "fragments/agents-rows.md.tmpl"); err != nil {
		t.Errorf("the pack has no agents rows fragment: %v", err)
	}
	if _, err := fs.Stat(pack.FS, "embed"); err == nil {
		t.Error("the pack has an embed directory, and ADR 0050 section 11.1 gives it no page")
	}
	if !slices.Contains(agentRowPacks, "sms") {
		t.Error("agentRowPacks does not hold sms")
	}
}

// TestSMSWiring checks the branches of ADR 0050 section 11.3 in the two main.go files and the
// scaffold file of section 11.2.
func TestSMSWiring(t *testing.T) {
	t.Parallel()
	all := testutil.RenderPack(t, smsPacks, webAppAnswers(smsModules))
	api := smsRead(t, all, "api/cmd/api/main.go")
	worker := smsRead(t, all, "api/cmd/worker/main.go")
	for _, tc := range []struct {
		name, src string
		lines     []string
		unwanted  []string
	}{
		{"api/cmd/api/main.go", api, append(slices.Clone(smsSharedLines), smsAPILines...), smsWorkerLines},
		{"api/cmd/worker/main.go", worker, append(slices.Clone(smsSharedLines), smsWorkerLines...), smsAPILines},
	} {
		for _, want := range tc.lines {
			if got := strings.Count(tc.src, want); got != 1 {
				t.Errorf("%s holds %q %d times, want 1", tc.name, want, got)
			}
		}
		for _, unwanted := range tc.unwanted {
			if strings.Contains(tc.src, unwanted) {
				t.Errorf("%s holds %q", tc.name, unwanted)
			}
		}
		// The binding joins the list before the webhooks module is built (ADR 0050 section 11.3).
		appendAt, buildAt := strings.Index(tc.src, "hookBindings = append(hookBindings, smsBinding)"), strings.Index(tc.src, "kitwebhooks.New(pool, hookBindings,")
		if appendAt < 0 || buildAt < 0 || appendAt > buildAt {
			t.Errorf("%s does not append the binding before kitwebhooks.New", tc.name)
		}
		file := smsParse(t, tc.name, tc.src)
		// With no sender the binding is left out.
		if cond := smsEnclosingIf(file, "smsSvc", "Binding"); cond != "smsSender != nil" {
			t.Errorf("%s calls smsSvc.Binding under the condition %q, want smsSender != nil", tc.name, cond)
		}
		// The warning for no credential names the two variables and the docs page, and holds no value.
		warn := smsWarning(tc.src)
		for _, want := range []string{"TWILIO_ACCOUNT_SID", "TWILIO_AUTH_TOKEN", "Try:", "build/texts.md"} {
			if !strings.Contains(warn, want) {
				t.Errorf("%s: the warning %q has no %q", tc.name, warn, want)
			}
		}
		if strings.Contains(warn, "twilioEnv") || strings.Count(warn, `"`) != 2 {
			t.Errorf("%s: the warning %q holds a value", tc.name, warn)
		}
	}
	// With no sender the command is still mounted: the option has no condition.
	if cond := smsEnclosingIf(smsParse(t, "api", api), "smsSvc", "Command"); cond != "" {
		t.Errorf("the API mounts the command sms under the condition %q", cond)
	}
	if cond := smsEnclosingIf(smsParse(t, "worker", worker), "smsSvc", "Work"); cond != "" {
		t.Errorf("the worker registers the upkeep job under the condition %q", cond)
	}

	scaffold := smsRead(t, all, "api/internal/sms/sms.go")
	for _, want := range []string{
		"package sms",
		`kitsms "github.com/stopyellingatme/spinup/kit/x/sms"`,
		"func HandleInbound(ctx context.Context, tx pgx.Tx, tenantID int64, in kitsms.Inbound) error {",
		"\treturn nil\n}",
		"runs\n// again",
		"commits it before this call",
		"That row stays",
		"tenant_id",
		"tx.Exec(ctx,",
	} {
		if !strings.Contains(scaffold, want) {
			t.Errorf("api/internal/sms/sms.go has no %q", want)
		}
	}
	smsParse(t, "api/internal/sms/sms.go", scaffold)
}

// TestSMSAbsent checks that an app with webhooks and no sms gets no line of the module, and that an
// app with no webhooks module keeps the bytes of the golden trees (ADR 0050 section 11.5).
func TestSMSAbsent(t *testing.T) {
	t.Parallel()
	hooks := testutil.RenderPack(t, []string{"base", "api", "web", "auth", "jobs", "webhooks"}, webAppAnswers("auth,jobs,webhooks"))
	for _, name := range []string{"api/cmd/api/main.go", "api/cmd/worker/main.go"} {
		src := smsRead(t, hooks, name)
		for _, unwanted := range []string{"sms", "twilio", "smsSvc", "appsms", "kitsms"} {
			if strings.Contains(src, unwanted) {
				t.Errorf("%s holds %q without the sms module", name, unwanted)
			}
		}
		if !strings.Contains(src, "kitwebhooks.New(pool, hookBindings,") {
			t.Errorf("%s does not build the webhooks module from the list", name)
		}
		smsParse(t, name, src)
	}
	if _, err := fs.Stat(hooks, "api/internal/sms/sms.go"); err == nil {
		t.Error("a render without the module has api/internal/sms/sms.go")
	}

	root := testutil.RepoRoot(t)
	golden := func(tree, name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, "testdata/golden", tree, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	billing := testutil.RenderPack(t, []string{"base", "api", "web", "deploy", "auth", "jobs", "billing"},
		map[string]any{"app_name": "todo", "module": "example.com/todo", "modules": "auth,jobs,billing"})
	jobs := testutil.RenderPack(t, []string{"base", "api", "deploy", "jobs"},
		map[string]any{"app_name": "todo", "module": "example.com/todo", "modules": "ci,jobs"})
	for _, tc := range []struct {
		tree string
		fsys fs.FS
		name string
	}{
		{"billing", billing, "api/cmd/api/main.go"},
		{"billing", billing, "api/cmd/worker/main.go"},
		{"jobs", jobs, "api/cmd/api/main.go"},
		{"jobs", jobs, "api/cmd/worker/main.go"},
	} {
		got := smsRead(t, tc.fsys, tc.name)
		if tc.tree != "jobs" && tc.name == "api/cmd/worker/main.go" && !strings.Contains(got, "tenantAdmin.Work(w)") {
			t.Error("the worker lacks lifecycle jobs")
		}
		if tc.tree == "jobs" {
			if got != golden(tc.tree, tc.name) {
				t.Errorf("%s differs from the golden tree %s", tc.name, tc.tree)
			}
		}
		if strings.Contains(got, "hookBindings") || strings.Contains(got, "kitsms") {
			t.Errorf("%s holds a line of a module that is not present", tc.name)
		}
	}
}

// TestSMSRenderDoctor runs the check sms-wired on the rendered wiring (ADR 0050 section 14).
func TestSMSRenderDoctor(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	all := testutil.RenderPack(t, smsPacks, webAppAnswers(smsModules))
	if err := fs.WalkDir(all, "api", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(all, path)
		if err != nil {
			return err
		}
		target := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	}); err != nil {
		t.Fatal(err)
	}
	lock := manifest.New()
	lock.Packs = smsPacks
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	for _, check := range doctor.Checks(doctor.Local, true) {
		if check.ID == "sms-wired" {
			if got := check.Run(t.Context(), &doctor.Context{Root: root}); got.Status != doctor.OK {
				t.Fatalf("rendered wiring=%+v", got)
			}
			return
		}
	}
	t.Fatal("sms-wired is not registered")
}

func TestGoldenSMS(t *testing.T) {
	t.Parallel()
	const name = "sms"
	if !testutil.GoldenSelected(t, name) {
		return
	}
	if _, err := os.Stat(filepath.Join(testutil.RepoRoot(t), "testdata/golden", name)); os.IsNotExist(err) && os.Getenv("SPINUP_GOLDEN_UPDATE") != "1" {
		t.Skipf("golden tree %s is created by the main loop", name)
	}
	render := func() (fs.FS, error) {
		all := testutil.RenderPack(t, smsPacks, webAppAnswers(smsModules))
		checkEmbedRender(t, all)
		selected := fstest.MapFS{}
		for _, file := range smsGoldenFiles {
			data, err := fs.ReadFile(all, file)
			if err != nil {
				return nil, err
			}
			selected[file] = &fstest.MapFile{Data: data, Mode: 0o644}
		}
		return selected, nil
	}
	files, err := render()
	if err != nil {
		t.Fatal(err)
	}
	testutil.Golden(t, name, files)
	testutil.Deterministic(t, render)
}

func smsParse(t *testing.T, name, src string) *ast.File {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("%s does not parse: %v", name, err)
	}
	return file
}

// smsEnclosingIf returns the condition of the innermost if statement around the first call of
// receiver.method, as source text. It returns "" when no if statement encloses the call, and
// "missing" when file has no such call.
func smsEnclosingIf(file *ast.File, receiver, method string) string {
	result := "missing"
	var stack []ast.Node
	ast.Inspect(file, func(n ast.Node) bool {
		if result != "missing" {
			return false
		}
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != method {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); !ok || id.Name != receiver {
			return true
		}
		result = ""
		for i := len(stack) - 1; i >= 0; i-- {
			if stmt, ok := stack[i].(*ast.IfStmt); ok {
				result = smsExpr(stmt.Cond)
				break
			}
		}
		return false
	})
	return result
}

// smsExpr prints a binary comparison of two names, for example smsSender != nil.
func smsExpr(expr ast.Expr) string {
	bin, ok := expr.(*ast.BinaryExpr)
	if !ok {
		return "?"
	}
	left, lok := bin.X.(*ast.Ident)
	right, rok := bin.Y.(*ast.Ident)
	if !lok || !rok {
		return "?"
	}
	return left.Name + " " + bin.Op.String() + " " + right.Name
}

// smsWarning returns the string literal of the warning for no credential, quoted.
func smsWarning(src string) string {
	for line := range strings.SplitSeq(src, "\n") {
		if !strings.Contains(line, "Warn(") || !strings.Contains(line, "sms:") {
			continue
		}
		start := strings.Index(line, `"`)
		end := strings.LastIndex(line, `"`)
		if start < 0 || end <= start {
			return ""
		}
		quoted := line[start : end+1]
		if _, err := strconv.Unquote(quoted); err != nil {
			return ""
		}
		return quoted
	}
	return ""
}
