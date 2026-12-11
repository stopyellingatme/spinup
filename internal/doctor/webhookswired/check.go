package webhookswired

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
	bindingsPath  = "api/internal/webhooks/webhooks.go"
	migrationPath = "api/db/kit/00019_webhook_events.sql"
	appPkg        = "github.com/stopyellingatme/spinup/kit/app"
	webhooksPkg   = "github.com/stopyellingatme/spinup/kit/x/webhooks"
	publicPath    = "/api/webhooks/"
	docsHint      = " (see docs/build/webhooks.md)"
	okMessage     = "webhooks wiring is present"
)

// The directories of each wiring part (ADR 0044 section 13.4). The check reads each Go file in
// them, so wiring in a helper package under api/internal/ counts.
var (
	apiDirs    = []string{"api/cmd/api", "api/internal"}
	workerDirs = []string{"api/cmd/worker", "api/internal"}
	mountDirs  = []string{"api/cmd", "api/internal"}
)

func init() {
	doctor.Register(doctor.Check{ID: "webhooks-wired", Title: "Webhooks wiring", Scope: doctor.Local, Quick: true, Run: runCheck})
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
	if !slices.Contains(lock.Packs, "webhooks") {
		return doctor.Result{Status: doctor.Skip, Message: "no webhooks module"}
	}
	return checkProject(c.Root)
}

// checkProject runs the checks of ADR 0044 sections 13.2 and 13.3.
func checkProject(root string) doctor.Result {
	if _, err := os.Stat(filepath.Join(root, migrationPath)); err != nil {
		return fail(migrationPath+" is missing, so the table webhook_events has no migration.", "run spinup upgrade, or spinup module add webhooks, to restore "+migrationPath)
	}
	if _, err := os.Stat(filepath.Join(root, bindingsPath)); err != nil {
		return fail(bindingsPath+" is missing. The API and the worker build the module from its function Bindings.",
			"run spinup module add webhooks to restore "+bindingsPath+", or write it with func Bindings() []kitwebhooks.Binding")
	}
	files := map[string]*ast.File{}
	for _, dir := range []string{"api/cmd", "api/internal"} {
		if result, ok := parseDir(root, dir, files); !ok {
			return result
		}
	}
	bindings := files[bindingsPath]
	if bindings == nil {
		return fail("cannot read "+bindingsPath+".", "check the permissions of "+bindingsPath)
	}
	fn := findFunc(bindings, "Bindings")
	if fn == nil {
		return fail(bindingsPath+" has no function Bindings.", "add func Bindings() []kitwebhooks.Binding to "+bindingsPath)
	}
	if path, ok := findMount(files); ok {
		return fail(path+" mounts the path "+publicPath+" with WithRoutes or mux.Handle. That mount is inside the session and API key middleware, so a vendor request meets the session and the key check.",
			"remove that mount, and mount the module with app.WithPublicRoute(kitwebhooks.Pattern, hooks, app.PublicMaxBody(hooks.MaxBody()), app.PublicRateLimit(\"webhook\"))")
	}
	if !anyFile(files, apiDirs, publicRoute) {
		return fail("no Go file under api/cmd/api/ or api/internal/ calls app.WithPublicRoute with the Pattern of kit/x/webhooks.",
			"add app.WithPublicRoute(kitwebhooks.Pattern, hooks, app.PublicMaxBody(hooks.MaxBody()), app.PublicRateLimit(\"webhook\")), to app.New in "+apiPath)
	}
	if !anyFile(files, workerDirs, workCall) {
		return fail("no Go file under api/cmd/worker/ or api/internal/ calls the method Work of the webhooks module, so no event runs.",
			"add hooks.Work(w) before newWorker returns w in "+workerPath)
	}
	if !anyFile(files, apiDirs, publicWebhookRoute) {
		return doctor.Result{Status: doctor.Warn, Message: "valid vendor events can get a 429 under the public class.",
			Try: "mount the module with app.WithPublicRoute(kitwebhooks.Pattern, hooks, app.PublicMaxBody(hooks.MaxBody()), app.PublicRateLimit(\"webhook\"))" + docsHint}
	}
	if emptyList(fn) {
		return doctor.Result{Status: doctor.Warn, Message: okMessage + ", but Bindings in " + bindingsPath + " returns no binding, so the app has no webhook source yet.",
			Try: "add a binding of a vendor source to Bindings when the app needs one" + docsHint}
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

// inDirs reports whether path is in one of dirs.
func inDirs(path string, dirs []string) bool {
	return slices.ContainsFunc(dirs, func(dir string) bool { return strings.HasPrefix(path, dir+"/") })
}

// anyFile reports whether one file in dirs passes check.
func anyFile(files map[string]*ast.File, dirs []string, check func(*ast.File) bool) bool {
	for path, file := range files {
		if inDirs(path, dirs) && check(file) {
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

// publicRoute reports whether file calls app.WithPublicRoute with the Pattern of the kit package.
func publicRoute(file *ast.File) bool {
	app, hooks := importName(file, appPkg, "app"), importName(file, webhooksPkg, "webhooks")
	if app == "" || hooks == "" {
		return false
	}
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && selector(c.Fun, app, "WithPublicRoute") && len(c.Args) > 0 && selector(c.Args[0], hooks, "Pattern") {
			found = true
		}
		return !found
	})
	return found
}

// publicWebhookRoute reports whether the vendor mount selects the webhook class.
func publicWebhookRoute(file *ast.File) bool {
	app, hooks := importName(file, appPkg, "app"), importName(file, webhooksPkg, "webhooks")
	if app == "" || hooks == "" {
		return false
	}
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok || !selector(c.Fun, app, "WithPublicRoute") || len(c.Args) < 3 || !selector(c.Args[0], hooks, "Pattern") {
			return !found
		}
		for _, arg := range c.Args[2:] {
			option, ok := arg.(*ast.CallExpr)
			if !ok || !selector(option.Fun, app, "PublicRateLimit") || len(option.Args) != 1 {
				continue
			}
			value, ok := option.Args[0].(*ast.BasicLit)
			if ok && value.Kind == token.STRING {
				text, err := strconv.Unquote(value.Value)
				if err == nil && text == "webhook" {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

// findMount returns the first file that mounts the public path with Handle or HandleFunc. Inside
// WithRoutes or a mux, both mounts pass the session and API key middleware. The path is a string
// literal, the Pattern of the kit package, or a constant expression of string literals and string
// constants of the same package. A path that the check cannot resolve is not a mount.
func findMount(files map[string]*ast.File) (string, bool) {
	paths := make([]string, 0, len(files))
	for path := range files {
		if inDirs(path, mountDirs) {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	pkgConsts := packageConsts(files)
	for _, path := range paths {
		file := files[path]
		hooks := importName(file, webhooksPkg, "webhooks")
		consts := localConsts(file, pkgConsts[filepath.ToSlash(filepath.Dir(path))])
		found := false
		ast.Inspect(file, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok || len(c.Args) == 0 {
				return !found
			}
			sel, ok := c.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc") {
				return !found
			}
			if hooks != "" && selector(c.Args[0], hooks, "Pattern") {
				found = true
			} else if value, ok := consts.eval(c.Args[0], 0); ok {
				found = strings.Contains(value, publicPath)
			}
			return !found
		})
		if found {
			return path, true
		}
	}
	return "", false
}

// constants maps the name of a constant to its expression.
type constants map[string]ast.Expr

// maxDepth limits the chain of constants that eval follows. It also stops a cycle.
const maxDepth = 16

// eval returns the value of a string expression of literals, constants in c, and the operator +.
// It returns false for each other expression.
func (c constants) eval(expr ast.Expr, depth int) (string, bool) {
	if depth > maxDepth {
		return "", false
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		value, err := strconv.Unquote(e.Value)
		return value, err == nil
	case *ast.ParenExpr:
		return c.eval(e.X, depth+1)
	case *ast.Ident:
		value, ok := c[e.Name]
		if !ok {
			return "", false
		}
		return c.eval(value, depth+1)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		left, ok := c.eval(e.X, depth+1)
		if !ok {
			return "", false
		}
		right, ok := c.eval(e.Y, depth+1)
		return left + right, ok
	}
	return "", false
}

// addSpecs adds each constant of decl that has its own expression.
func (c constants) addSpecs(decl *ast.GenDecl) {
	if decl.Tok != token.CONST {
		return
	}
	for _, spec := range decl.Specs {
		value, ok := spec.(*ast.ValueSpec)
		if !ok || len(value.Values) != len(value.Names) {
			continue
		}
		for i, name := range value.Names {
			c[name.Name] = value.Values[i]
		}
	}
}

// packageConsts returns the top-level constants of each directory. One directory is one package.
func packageConsts(files map[string]*ast.File) map[string]constants {
	out := map[string]constants{}
	for path, file := range files {
		dir := filepath.ToSlash(filepath.Dir(path))
		if out[dir] == nil {
			out[dir] = constants{}
		}
		for _, decl := range file.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok {
				out[dir].addSpecs(gen)
			}
		}
	}
	return out
}

// localConsts returns the constants of pkg and the constants that the functions of file declare.
func localConsts(file *ast.File, pkg constants) constants {
	out := constants{}
	for name, expr := range pkg {
		out[name] = expr
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if stmt, ok := n.(*ast.DeclStmt); ok {
				if gen, ok := stmt.Decl.(*ast.GenDecl); ok {
					out.addSpecs(gen)
				}
			}
			return true
		})
	}
	return out
}

// workCall reports whether file calls Work on a value of the module: a variable that holds the
// result of webhooks.New, or a variable, a parameter, or a field of the type *webhooks.Module.
func workCall(file *ast.File) bool {
	hooks := importName(file, webhooksPkg, "webhooks")
	if hooks == "" {
		return false
	}
	modules := map[string]bool{}
	moduleType := func(expr ast.Expr) bool {
		star, ok := expr.(*ast.StarExpr)
		return ok && selector(star.X, hooks, "Module")
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch decl := n.(type) {
		case *ast.AssignStmt:
			for i, expr := range decl.Rhs {
				if c, ok := expr.(*ast.CallExpr); ok && selector(c.Fun, hooks, "New") && i < len(decl.Lhs) {
					if id, ok := decl.Lhs[i].(*ast.Ident); ok {
						modules[id.Name] = true
					}
				}
			}
		case *ast.Field:
			if moduleType(decl.Type) {
				for _, name := range decl.Names {
					modules[name.Name] = true
				}
			}
		case *ast.ValueSpec:
			if decl.Type != nil && moduleType(decl.Type) {
				for _, name := range decl.Names {
					modules[name.Name] = true
				}
			}
		}
		return true
	})
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok || len(c.Args) != 1 {
			return !found
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Work" {
			return !found
		}
		switch x := sel.X.(type) {
		case *ast.Ident:
			found = modules[x.Name]
		case *ast.SelectorExpr:
			found = modules[x.Sel.Name]
		}
		return !found
	})
	return found
}

func findFunc(file *ast.File, name string) *ast.FuncDecl {
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == name {
			return fn
		}
	}
	return nil
}

// emptyList reports whether each return statement of fn returns nil or a composite literal with no
// element, in the source text (ADR 0044 section 13.3).
func emptyList(fn *ast.FuncDecl) bool {
	if fn.Body == nil {
		return false
	}
	returns, empty := 0, true
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		ret, ok := n.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		returns++
		if len(ret.Results) != 1 {
			empty = false
			return false
		}
		switch value := ret.Results[0].(type) {
		case *ast.Ident:
			empty = empty && value.Name == "nil"
		case *ast.CompositeLit:
			empty = empty && len(value.Elts) == 0
		default:
			empty = false
		}
		return false
	})
	return returns > 0 && empty
}
