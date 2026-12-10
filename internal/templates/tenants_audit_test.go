package templates_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

func TestTenantAuditWiring(t *testing.T) {
	for _, tc := range []struct {
		name, modules string
		packs         []string
		want          bool
	}{
		{"auth", "auth", []string{"base", "api", "web", "auth"}, false},
		{"audit", "auth,audit", []string{"base", "api", "web", "auth", "audit"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := testutil.RenderPack(t, tc.packs, map[string]any{"app_name": "todo", "module": "example.com/todo", "modules": tc.modules})
			src := readRendered(t, tree, "api/cmd/api/main.go")
			file, err := parser.ParseFile(token.NewFileSet(), "main.go", src, 0)
			if err != nil {
				t.Fatal(err)
			}
			found, got := false, false
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "New" {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok || pkg.Name != "tenants" {
					return true
				}
				found = true
				for _, arg := range call.Args {
					opt, ok := arg.(*ast.CallExpr)
					if !ok {
						continue
					}
					name, ok := opt.Fun.(*ast.SelectorExpr)
					if !ok || name.Sel.Name != "WithAudit" {
						continue
					}
					id, ok := name.X.(*ast.Ident)
					if ok && id.Name == "tenants" {
						got = true
					}
				}
				return false
			})
			if !found {
				t.Fatal("missing tenants.New call")
			}
			if got != tc.want {
				t.Fatalf("WithAudit: got %v, want %v", got, tc.want)
			}
		})
	}
}
