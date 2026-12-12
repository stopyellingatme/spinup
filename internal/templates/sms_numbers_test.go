package templates_test

import (
	"go/ast"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

// The lines of the wiring of number orders (ADR 0054 section 9.3) in both main.go files.
const (
	smsNumbersOption = "kitsms.WithNumbers(smsProvider)"
	smsNumbersBuild  = "hooks, err := kitwebhooks.New(pool, hookBindings,"
	smsNumbersURL    = `smsURL, err := hooks.URL("twilio_sms")`
	smsNumbersUse    = "smsSvc.UseInboundURL(smsURL)"
)

// smsNumbersMarkers are text parts of the wiring of number orders. A render with no sms module holds none.
var smsNumbersMarkers = []string{"WithNumbers", "UseInboundURL", `URL("twilio_sms")`, "smsURL"}

// TestSMSNumbersWiring checks the two places of ADR 0054 section 9.3 in the API and in the worker.
func TestSMSNumbersWiring(t *testing.T) {
	t.Parallel()
	all := testutil.RenderPack(t, smsPacks, webAppAnswers(smsModules))
	for _, name := range []string{"api/cmd/api/main.go", "api/cmd/worker/main.go"} {
		src := smsRead(t, all, name)
		for _, want := range []string{smsNumbersOption, smsNumbersBuild, smsNumbersURL, smsNumbersUse, "smsOptions, err := smsEnv.Options()"} {
			if got := strings.Count(src, want); got != 1 {
				t.Errorf("%s holds %q %d times, want 1", name, want, got)
			}
		}
		// The first place: the option joins the options where the branch builds the service.
		optionAt, newAt := strings.Index(src, smsNumbersOption), strings.Index(src, "smsSvc, err := kitsms.New(pool, smsSender,")
		if optionAt < 0 || newAt < 0 || optionAt > newAt {
			t.Errorf("%s does not pass %s before kitsms.New", name, smsNumbersOption)
		}
		// The second place: the address comes from the module, after the module exists.
		buildAt, urlAt, useAt := strings.Index(src, smsNumbersBuild), strings.Index(src, smsNumbersURL), strings.Index(src, smsNumbersUse)
		if buildAt < 0 || urlAt < buildAt || useAt < urlAt {
			t.Errorf("%s: the order of the build of the module (%d), Module.URL (%d), and UseInboundURL (%d) is wrong", name, buildAt, urlAt, useAt)
		}
		file := smsParse(t, name, src)
		// The option has the adapter and no second argument, and it is in the case with an adapter.
		call, conds, cases := smsNumbersCall(file, "kitsms", "WithNumbers")
		if call == nil {
			t.Fatalf("%s has no call of kitsms.WithNumbers", name)
		}
		if len(call.Args) != 1 {
			t.Errorf("%s passes %d arguments to kitsms.WithNumbers, want 1", name, len(call.Args))
		} else if id, ok := call.Args[0].(*ast.Ident); !ok || id.Name != "smsProvider" {
			t.Errorf("%s passes another value than smsProvider to kitsms.WithNumbers", name)
		}
		if len(conds) != 0 || len(cases) != 1 || cases[0].List != nil {
			t.Errorf("%s: kitsms.WithNumbers is under the conditions %v, want only the default case of the switch", name, conds)
		}
		// The second block runs only with an adapter.
		for _, method := range []string{"URL", "UseInboundURL"} {
			receiver := map[string]string{"URL": "hooks", "UseInboundURL": "smsSvc"}[method]
			call, conds, _ := smsNumbersCall(file, receiver, method)
			if call == nil {
				t.Fatalf("%s has no call of %s.%s", name, receiver, method)
			}
			if len(conds) == 0 || conds[0] != "smsSender != nil" {
				t.Errorf("%s calls %s.%s under the conditions %v, want smsSender != nil first", name, receiver, method, conds)
			}
		}
		// With no adapter the program still builds the service.
		if _, conds, cases := smsNumbersCall(file, "kitsms", "New"); len(conds) != 0 || len(cases) != 0 {
			t.Errorf("%s builds the service under the conditions %v", name, conds)
		}
		// One warning with a Try: line for a failure of either call.
		warn := smsNumbersWarning(src)
		for _, want := range []string{"sms:", "BuyNumber", "Try:", "WEBHOOK_ORIGIN"} {
			if !strings.Contains(warn, want) {
				t.Errorf("%s: the warning of the inbound address %q has no %q", name, warn, want)
			}
		}
		if got := strings.Count(src, warn); warn == "" || got != 1 {
			t.Errorf("%s holds the warning of the inbound address %d times, want 1", name, got)
		}
	}
}

// TestSMSNumbersAbsent checks that a render with no sms module holds no line of the wiring of number orders.
func TestSMSNumbersAbsent(t *testing.T) {
	t.Parallel()
	hooks := testutil.RenderPack(t, []string{"base", "api", "web", "auth", "jobs", "webhooks"}, webAppAnswers("auth,jobs,webhooks"))
	for _, name := range []string{"api/cmd/api/main.go", "api/cmd/worker/main.go"} {
		src := smsRead(t, hooks, name)
		for _, unwanted := range smsNumbersMarkers {
			if strings.Contains(src, unwanted) {
				t.Errorf("%s holds %q without the sms module", name, unwanted)
			}
		}
	}
}

// smsNumbersCall returns the first call of receiver.method, the conditions of the if statements
// around it from the outermost to the innermost, and the case clauses around it.
func smsNumbersCall(file *ast.File, receiver, method string) (*ast.CallExpr, []string, []*ast.CaseClause) {
	var (
		found *ast.CallExpr
		conds []string
		cases []*ast.CaseClause
		stack []ast.Node
	)
	ast.Inspect(file, func(n ast.Node) bool {
		if found != nil {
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
		found = call
		for i := range stack {
			switch s := stack[i].(type) {
			case *ast.IfStmt:
				// The call can be in the condition of the statement: then it does not count as a guard.
				if !smsNumbersInside(s.Cond, call) {
					conds = append(conds, smsExpr(s.Cond))
				}
			case *ast.CaseClause:
				cases = append(cases, s)
			case *ast.FuncLit:
				conds, cases = nil, nil
			}
		}
		return false
	})
	return found, conds, cases
}

// smsNumbersInside reports whether node holds target.
func smsNumbersInside(node ast.Node, target ast.Node) bool {
	inside := false
	ast.Inspect(node, func(n ast.Node) bool {
		if n == target {
			inside = true
		}
		return !inside
	})
	return inside
}

// smsNumbersWarning returns the string literal of the warning of the inbound address, quoted.
func smsNumbersWarning(src string) string {
	for line := range strings.SplitSeq(src, "\n") {
		if !strings.Contains(line, "Warn(") || !strings.Contains(line, "BuyNumber") {
			continue
		}
		start := strings.Index(line, `"`)
		end := strings.Index(line[start+1:], `"`)
		if start < 0 || end < 0 {
			return ""
		}
		return line[start : start+end+2]
	}
	return ""
}
