package connectwired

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
	providersPath = "api/internal/connect/connect.go"
	migrationPath = "api/db/kit/00020_connect.sql"
	appPkg        = "github.com/stopyellingatme/spinup/kit/app"
	cryptPkg      = "github.com/stopyellingatme/spinup/kit/crypt"
	connectPkg    = "github.com/stopyellingatme/spinup/kit/x/connect"
	apikeysPkg    = "github.com/stopyellingatme/spinup/kit/x/apikeys"
	sessionPath   = "/api/connect/"
	docsHint      = " (see docs/build/connected-accounts.md)"
	okMessage     = "connect wiring is present"
)

// The check reads each Go file under these directories (ADR 0049 section 14.4), so wiring in a
// helper package under api/internal/ counts.
var wiringDirs = []string{"api/cmd/api", "api/internal"}

func init() {
	doctor.Register(doctor.Check{ID: "connect-wired", Title: "Connected accounts wiring", Scope: doctor.Local, Quick: true, Run: runCheck})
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
	if !slices.Contains(lock.Packs, "connect") {
		return doctor.Result{Status: doctor.Skip, Message: "no connect module"}
	}
	return checkProject(c.Root, slices.Contains(lock.Packs, "apikeys"))
}

// checkProject runs the checks of ADR 0049 sections 14.2 and 14.3.
func checkProject(root string, withAPIKeys bool) doctor.Result {
	if _, err := os.Stat(filepath.Join(root, migrationPath)); err != nil {
		return fail(migrationPath+" is missing, so the tables connect_connections and connect_states have no migration.",
			"run spinup upgrade, or spinup module add connect, to restore "+migrationPath)
	}
	if _, err := os.Stat(filepath.Join(root, providersPath)); err != nil {
		return fail(providersPath+" is missing. The API builds the connect service from its function Providers.",
			"run spinup module add connect to restore "+providersPath+", or write it with func Providers(cfg config.Base) ([]kitconnect.Provider, error)")
	}
	files := map[string]*ast.File{}
	for _, dir := range wiringDirs {
		if result, ok := parseDir(root, dir, files); !ok {
			return result
		}
	}
	if path, ok := findPublicMount(files); ok {
		return fail(path+" mounts a path under "+sessionPath+" with app.WithPublicRoute. That mount has no session, so each connect route answers with an error.",
			"remove that mount, and mount the routes with app.WithRoutes(connectSvc.Routes(authn))")
	}
	if !anyFile(files, routesCall) {
		return fail("no Go file under api/cmd/api/ or api/internal/ passes the method Routes of the connect service to app.WithRoutes, so the app has no connect route.",
			"add app.WithRoutes(connectSvc.Routes(authn)), to app.New in "+apiPath)
	}
	if !anyFile(files, cryptLoad) {
		return fail("no Go file under api/cmd/api/ or api/internal/ calls crypt.Load, so the connect service has no data key.",
			"load the keyring with keys, err := crypt.Load(cfg, cryptEnv) in "+apiPath+", and pass keys to kitconnect.New")
	}
	if withAPIKeys && !anyFile(files, sessionOnly) {
		return fail("no Go file under api/cmd/api/ or api/internal/ passes kitconnect.SessionPrefix to apikeys.WithSessionOnly, so an API key reaches the connect routes.",
			"add kitconnect.SessionPrefix to the call of apikeys.WithSessionOnly in "+apiPath)
	}
	var warnings, tries []string
	if file := files[providersPath]; file != nil {
		if fn := findFunc(file, "Providers"); fn != nil && emptyList(fn) {
			warnings = append(warnings, "Providers in "+providersPath+" returns no provider, so the app has no outside service to connect yet.")
			tries = append(tries, "declare a provider in Providers when the app needs one")
		}
	}
	if !anyFile(files, cryptCommand) {
		warnings = append(warnings, "no Go file mounts the app command crypt, so crypt status and crypt rotate do not run.")
		tries = append(tries, `add app.WithCommand("crypt", crypt.Command(keys, connectSvc.Rotator())), to app.New in `+apiPath+", or run the rotation from a command of your own")
	}
	if len(warnings) > 0 {
		return doctor.Result{Status: doctor.Warn, Message: okMessage + ", but " + strings.Join(warnings, " Also, "), Try: strings.Join(tries, ". Also, ") + docsHint}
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

// anyFile reports whether one file passes check.
func anyFile(files map[string]*ast.File, check func(*ast.File) bool) bool {
	for _, file := range files {
		if check(file) {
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

// findCall reports whether file has a call of pkg.name whose arguments pass match.
func findCall(file *ast.File, pkg, name string, match func([]ast.Expr) bool) bool {
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && selector(c.Fun, pkg, name) && match(c.Args) {
			found = true
		}
		return !found
	})
	return found
}

// cryptLoad reports whether file calls crypt.Load.
func cryptLoad(file *ast.File) bool {
	crypt := importName(file, cryptPkg, "crypt")
	return crypt != "" && findCall(file, crypt, "Load", func([]ast.Expr) bool { return true })
}

// sessionOnly reports whether file passes the SessionPrefix of the kit package to apikeys.WithSessionOnly.
func sessionOnly(file *ast.File) bool {
	keys, connect := importName(file, apikeysPkg, "apikeys"), importName(file, connectPkg, "connect")
	if keys == "" || connect == "" {
		return false
	}
	return findCall(file, keys, "WithSessionOnly", func(args []ast.Expr) bool {
		return slices.ContainsFunc(args, func(arg ast.Expr) bool { return selector(arg, connect, "SessionPrefix") })
	})
}

// cryptCommand reports whether file mounts the app command crypt.
func cryptCommand(file *ast.File) bool {
	app := importName(file, appPkg, "app")
	if app == "" {
		return false
	}
	consts := localConsts(file, constants{})
	return findCall(file, app, "WithCommand", func(args []ast.Expr) bool {
		if len(args) == 0 {
			return false
		}
		value, ok := consts.eval(args[0], 0)
		return ok && value == "crypt"
	})
}

// routesCall reports whether file passes the method Routes of a connect service to app.WithRoutes.
// A service is a variable that holds the result of connect.New, or a variable, a parameter, or a
// field of the type *connect.Service.
func routesCall(file *ast.File) bool {
	app, connect := importName(file, appPkg, "app"), importName(file, connectPkg, "connect")
	if app == "" || connect == "" {
		return false
	}
	services := serviceNames(file, connect)
	return findCall(file, app, "WithRoutes", func(args []ast.Expr) bool {
		if len(args) != 1 {
			return false
		}
		c, ok := args[0].(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Routes" {
			return false
		}
		switch x := sel.X.(type) {
		case *ast.Ident:
			return services[x.Name]
		case *ast.SelectorExpr:
			return services[x.Sel.Name]
		}
		return false
	})
}

// serviceNames returns the names in file that hold a connect service.
func serviceNames(file *ast.File, connect string) map[string]bool {
	names := map[string]bool{}
	serviceType := func(expr ast.Expr) bool {
		star, ok := expr.(*ast.StarExpr)
		return ok && selector(star.X, connect, "Service")
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch decl := n.(type) {
		case *ast.AssignStmt:
			for i, expr := range decl.Rhs {
				if c, ok := expr.(*ast.CallExpr); ok && selector(c.Fun, connect, "New") && i < len(decl.Lhs) {
					if id, ok := decl.Lhs[i].(*ast.Ident); ok {
						names[id.Name] = true
					}
				}
			}
		case *ast.Field:
			if serviceType(decl.Type) {
				for _, name := range decl.Names {
					names[name.Name] = true
				}
			}
		case *ast.ValueSpec:
			if decl.Type != nil && serviceType(decl.Type) {
				for _, name := range decl.Names {
					names[name.Name] = true
				}
			}
		}
		return true
	})
	return names
}

// findPublicMount returns the first file that passes a path under /api/connect/ to
// app.WithPublicRoute. The path is the SessionPrefix of the kit package, a string literal, or a
// constant expression of string literals and string constants of the same package. A path that the
// check cannot resolve is not a mount.
func findPublicMount(files map[string]*ast.File) (string, bool) {
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	pkgConsts := packageConsts(files)
	for _, path := range paths {
		file := files[path]
		app := importName(file, appPkg, "app")
		if app == "" {
			continue
		}
		connect := importName(file, connectPkg, "connect")
		consts := localConsts(file, pkgConsts[filepath.ToSlash(filepath.Dir(path))])
		if findCall(file, app, "WithPublicRoute", func(args []ast.Expr) bool {
			if len(args) == 0 {
				return false
			}
			if connect != "" && selector(args[0], connect, "SessionPrefix") {
				return true
			}
			value, ok := consts.eval(args[0], 0)
			return ok && strings.Contains(value, sessionPath)
		}) {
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

// localConsts returns the constants of pkg, the top-level constants of file, and the constants that
// the functions of file declare.
func localConsts(file *ast.File, pkg constants) constants {
	out := constants{}
	for name, expr := range pkg {
		out[name] = expr
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			out.addSpecs(d)
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			ast.Inspect(d.Body, func(n ast.Node) bool {
				if stmt, ok := n.(*ast.DeclStmt); ok {
					if gen, ok := stmt.Decl.(*ast.GenDecl); ok {
						out.addSpecs(gen)
					}
				}
				return true
			})
		}
	}
	return out
}

func findFunc(file *ast.File, name string) *ast.FuncDecl {
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == name {
			return fn
		}
	}
	return nil
}

// emptyList reports whether each return statement of fn returns, as its first result, nil or a
// composite literal with no element, in the source text (ADR 0049 section 14.3).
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
		if len(ret.Results) == 0 {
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
