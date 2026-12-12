package smswired

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/stopyellingatme/spinup/internal/doctor"
	"github.com/stopyellingatme/spinup/internal/manifest"
)

const (
	apiPath       = "api/cmd/api/main.go"
	workerPath    = "api/cmd/worker/main.go"
	scaffoldPath  = "api/internal/sms/sms.go"
	migrationPath = "api/db/kit/00021_sms.sql"
	smsPkg        = "github.com/stopyellingatme/spinup/kit/x/sms"
	docsHint      = " (see docs/build/texts.md)"
	okMessage     = "sms wiring is present"
)

// The directories of each wiring part (ADR 0050 section 14.2). The check reads each Go file in
// them, so wiring in a helper package under api/internal/ counts.
var (
	apiDirs    = []string{"api/cmd/api", "api/internal"}
	workerDirs = []string{"api/cmd/worker", "api/internal"}
)

func init() {
	doctor.Register(doctor.Check{ID: "sms-wired", Title: "Texts wiring", Scope: doctor.Local, Quick: true, Run: runCheck})
}

func fail(message, try string) doctor.Result {
	return doctor.Result{Status: doctor.Fail, Message: message, Try: try + docsHint}
}

func runCheck(_ context.Context, c *doctor.Context) doctor.Result {
	if c.Root == "" {
		return doctor.Result{Status: doctor.Skip, Message: "outside a spinup project"}
	}
	lock, err := manifest.Load(filepath.Join(c.Root, "spinup.lock"))
	if errors.Is(err, fs.ErrNotExist) {
		return doctor.Result{Status: doctor.Skip, Message: "spinup.lock is missing"}
	}
	if err != nil {
		return doctor.Result{Status: doctor.Fail, Message: "cannot read spinup.lock: " + err.Error(), Try: "correct spinup.lock"}
	}
	if !slices.Contains(lock.Packs, "sms") {
		return doctor.Result{Status: doctor.Skip, Message: "no sms module"}
	}
	return checkProject(c.Root)
}

// checkProject runs the checks of ADR 0050 section 14.2.
func checkProject(root string) doctor.Result {
	if _, err := os.Stat(filepath.Join(root, migrationPath)); err != nil {
		return fail(migrationPath+" is missing, so the tables of the texts have no migration.",
			"run spinup upgrade, or spinup module add sms, to restore "+migrationPath)
	}
	if _, err := os.Stat(filepath.Join(root, scaffoldPath)); err != nil {
		return fail(scaffoldPath+" is missing. The API and the worker pass its function HandleInbound to the binding of the service.",
			"run spinup module add sms to restore "+scaffoldPath+", or write it with func HandleInbound(ctx context.Context, tx pgx.Tx, tenantID int64, in kitsms.Inbound) error")
	}
	files := map[string]*ast.File{}
	for _, dir := range []string{"api/cmd", "api/internal"} {
		if result, ok := parseDir(root, dir, files); !ok {
			return result
		}
	}
	if !anyFile(files, apiDirs, serviceCall("Binding")) {
		return fail("no Go file under api/cmd/api/ or api/internal/ calls the method Binding of the texts service, so no reply reaches the ledger, and a STOP of a person does nothing.",
			"append smsSvc.Binding(appsms.HandleInbound) to the list of appwebhooks.Bindings() before kitwebhooks.New in "+apiPath)
	}
	if !anyFile(files, workerDirs, serviceCall("Binding")) {
		return fail("no Go file under api/cmd/worker/ or api/internal/ calls the method Binding of the texts service. The worker runs the handler of each reply, so it needs the same binding as the API.",
			"append smsSvc.Binding(appsms.HandleInbound) to the list of appwebhooks.Bindings() before kitwebhooks.New in "+workerPath)
	}
	if !anyFile(files, workerDirs, serviceCall("Work")) {
		return fail("no Go file under api/cmd/worker/ or api/internal/ calls the method Work of the texts service, so the upkeep job does not run and no text is pruned.",
			"add smsSvc.Work(w) before newWorker returns w in "+workerPath)
	}
	return doctor.Result{Status: doctor.OK, Message: okMessage}
}

// parseDir parses each Go file under dir that is not a test file. A missing directory adds no file.
func parseDir(root, dir string, files map[string]*ast.File) (doctor.Result, bool) {
	err := filepath.WalkDir(filepath.Join(root, filepath.FromSlash(dir)), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), rel, source, parser.SkipObjectResolution)
		if err != nil {
			return &parseError{path: rel}
		}
		files[rel] = file
		return nil
	})
	var parseErr *parseError
	switch {
	case err == nil, errors.Is(err, fs.ErrNotExist):
		return doctor.Result{}, true
	case errors.As(err, &parseErr):
		return fail("cannot parse "+parseErr.path+".", "correct the Go syntax in "+parseErr.path), false
	default:
		return fail("cannot read "+dir+": "+err.Error(), "check the permissions of "+dir), false
	}
}

type parseError struct{ path string }

func (e *parseError) Error() string { return "cannot parse " + e.path }

// anyFile reports whether one file in dirs passes check.
func anyFile(files map[string]*ast.File, dirs []string, check func(*ast.File) bool) bool {
	for path, file := range files {
		inDirs := slices.ContainsFunc(dirs, func(dir string) bool { return strings.HasPrefix(path, dir+"/") })
		if inDirs && check(file) {
			return true
		}
	}
	return false
}

// importName returns the name that file uses for the package path, or "" when it does not import it.
func importName(file *ast.File, path, fallback string) string {
	for _, imp := range file.Imports {
		value, _ := strconv.Unquote(imp.Path.Value)
		if value != path {
			continue
		}
		if imp.Name != nil {
			return imp.Name.Name
		}
		return fallback
	}
	return ""
}

func selector(expr ast.Expr, receiver, name string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == receiver && sel.Sel.Name == name
}

// serviceCall returns a check that reports whether a file calls method on a value of the texts
// service: a variable that holds the result of sms.New (from an assignment, a short declaration,
// or a var declaration), or a variable, a parameter, or a field of the type *sms.Service.
func serviceCall(method string) func(*ast.File) bool {
	return func(file *ast.File) bool {
		pkg := importName(file, smsPkg, "sms")
		if pkg == "" {
			return false
		}
		services := map[string]bool{}
		serviceType := func(expr ast.Expr) bool {
			star, ok := expr.(*ast.StarExpr)
			return ok && selector(star.X, pkg, "Service")
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch decl := n.(type) {
			case *ast.AssignStmt:
				for i, expr := range decl.Rhs {
					if c, ok := expr.(*ast.CallExpr); ok && selector(c.Fun, pkg, "New") && i < len(decl.Lhs) {
						if id, ok := decl.Lhs[i].(*ast.Ident); ok {
							services[id.Name] = true
						}
					}
				}
			case *ast.Field:
				if serviceType(decl.Type) {
					for _, name := range decl.Names {
						services[name.Name] = true
					}
				}
			case *ast.ValueSpec:
				if decl.Type != nil && serviceType(decl.Type) {
					for _, name := range decl.Names {
						services[name.Name] = true
					}
				}
				// var x, err = sms.New(...) infers the type: the first name holds the service.
				for i, expr := range decl.Values {
					if c, ok := expr.(*ast.CallExpr); ok && selector(c.Fun, pkg, "New") && i < len(decl.Names) {
						services[decl.Names[i].Name] = true
					}
				}
			}
			return true
		})
		found := false
		ast.Inspect(file, func(n ast.Node) bool {
			if found {
				return false
			}
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := c.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != method {
				return true
			}
			switch x := sel.X.(type) {
			case *ast.Ident:
				found = services[x.Name]
			case *ast.SelectorExpr:
				found = services[x.Sel.Name]
			}
			return !found
		})
		return found
	}
}
