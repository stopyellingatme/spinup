package migrate

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
)

// TenantMailWorkerID identifies the codemod for the scaffold worker.
const TenantMailWorkerID = "0011_tenant_mail_worker"

// TenantMailWorkerSince identifies the first template release with tenant mail registration.
// The main loop must stamp this boundary with the final release version before publication.
const TenantMailWorkerSince = "0.1.0-alpha.1698"

const tenantMailWorkerPath = "api/cmd/worker/main.go"

const tenantMailManual = "Manual step: add error-checked mailers.RegisterTenant(w, pool) after mailers.Register(w). " +
	"The worker is missing or unrecognized. See docs/upgrade/tenant-mail.md."

func init() { Register(tenantMailWorker(os.Stdout)) }

func tenantMailWorker(out io.Writer) Migration {
	return Migration{
		ID: TenantMailWorkerID, Since: TenantMailWorkerSince, Stage: After,
		Desc: "Register tenant mail in the scaffold worker",
		Plan: func(c *Ctx) ([]Change, error) {
			data, manual, err := tenantMailWorkerEdit(c)
			if err != nil {
				return nil, err
			}
			if manual {
				return []Change{{Path: tenantMailWorkerPath, Desc: tenantMailManual}}, nil
			}
			if data != nil {
				return []Change{{Path: tenantMailWorkerPath, Desc: "Add error-checked tenant mail registration"}}, nil
			}
			return nil, nil
		},
		Apply: func(c *Ctx) error {
			data, manual, err := tenantMailWorkerEdit(c)
			if err != nil {
				return err
			}
			if manual {
				if _, err := fmt.Fprintln(out, tenantMailManual); err != nil {
					return tenantMailWorkerError(err)
				}
				return nil
			}
			if data == nil {
				return nil
			}
			root, err := os.OpenRoot(c.Root)
			if err != nil {
				return tenantMailWorkerError(err)
			}
			defer root.Close()
			info, err := root.Stat(tenantMailWorkerPath)
			if err != nil {
				return tenantMailWorkerError(err)
			}
			if err := root.WriteFile(tenantMailWorkerPath, data, info.Mode().Perm()); err != nil {
				return tenantMailWorkerError(err)
			}
			return nil
		},
	}
}

func tenantMailWorkerEdit(c *Ctx) ([]byte, bool, error) {
	if c.Lock == nil {
		return nil, false, nil
	}
	for _, pack := range []string{"auth", "mail", "jobs"} {
		if !slices.Contains(c.Lock.Packs, pack) {
			return nil, false, nil
		}
	}
	root, err := os.OpenRoot(c.Root)
	if err != nil {
		return nil, false, tenantMailWorkerError(err)
	}
	defer root.Close()
	info, err := root.Lstat(tenantMailWorkerPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, tenantMailWorkerError(err)
	}
	if !info.Mode().IsRegular() {
		return nil, true, nil
	}
	source, err := root.ReadFile(tenantMailWorkerPath)
	if err != nil {
		return nil, false, tenantMailWorkerError(err)
	}
	data, recognized := insertTenantMailWorker(source)
	return data, !recognized, nil
}

// insertTenantMailWorker uses syntax to locate the insertion. It keeps all existing bytes.
func insertTenantMailWorker(source []byte) ([]byte, bool) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, tenantMailWorkerPath, source, parser.ParseComments)
	if err != nil {
		return nil, false
	}
	var fn *ast.FuncDecl
	for _, decl := range file.Decls {
		candidate, ok := decl.(*ast.FuncDecl)
		if ok && candidate.Recv == nil && candidate.Name.Name == "newWorker" {
			if fn != nil {
				return nil, false
			}
			fn = candidate
		}
	}
	if fn == nil || fn.Body == nil {
		return nil, false
	}
	// An existing registration belongs to the app. Do not alter or duplicate it.
	for part := range ast.Preorder(fn.Body) {
		if call, ok := part.(*ast.CallExpr); ok && tenantMailCall(call, "mailers", "RegisterTenant", "w", "pool") {
			return nil, true
		}
	}
	if !tenantMailSignature(fn, file) {
		return nil, false
	}
	workerReady, mailReady := false, false
	var registration *ast.ExprStmt
	for _, stmt := range fn.Body.List {
		if assign, ok := stmt.(*ast.AssignStmt); ok {
			if tenantMailConstruction(assign, "w", "jobs", "NewWorker", file) {
				workerReady = true
			}
			if tenantMailConstruction(assign, "mailers", "mail", "New", file) {
				mailReady = true
			}
		}
		expr, ok := stmt.(*ast.ExprStmt)
		if !ok {
			continue
		}
		call, ok := expr.X.(*ast.CallExpr)
		if !ok || !tenantMailCall(call, "mailers", "Register", "w") {
			continue
		}
		if registration != nil || !workerReady || !mailReady {
			return nil, false
		}
		registration = expr
	}
	if registration == nil {
		return nil, false
	}
	// Insert after the complete line, including its trailing comment.
	end := fset.Position(registration.End()).Offset
	tail := source[end:]
	next := bytes.IndexByte(tail, '\n')
	if next < 0 {
		return nil, false
	}
	rest := strings.TrimSpace(string(tail[:next]))
	if rest != "" && !strings.HasPrefix(rest, "//") {
		return nil, false
	}
	start := fset.Position(registration.Pos()).Offset
	line := bytes.LastIndexByte(source[:start], '\n') + 1
	indent := string(source[line:start])
	if strings.TrimSpace(indent) != "" {
		return nil, false
	}
	newline := "\n"
	if next > 0 && tail[next-1] == '\r' {
		newline = "\r\n"
	}
	unit := "\t"
	if !strings.Contains(indent, "\t") && indent != "" {
		unit = indent
	}
	addition := indent + "if err := mailers.RegisterTenant(w, pool); err != nil {" + newline +
		indent + unit + "return nil, err" + newline + indent + "}" + newline
	offset := end + next + 1
	data := make([]byte, 0, len(source)+len(addition))
	data = append(data, source[:offset]...)
	data = append(data, addition...)
	data = append(data, source[offset:]...)
	return data, true
}

func tenantMailSignature(fn *ast.FuncDecl, file *ast.File) bool {
	if fn.Type.Params == nil || fn.Type.Results == nil || len(fn.Type.Results.List) != 2 {
		return false
	}
	pool := false
	for _, field := range fn.Type.Params.List {
		if len(field.Names) == 1 && field.Names[0].Name == "pool" {
			ptr, ok := field.Type.(*ast.StarExpr)
			pool = ok && tenantMailType(ptr.X, "pgxpool", "Pool", file)
		}
	}
	ptr, ok := fn.Type.Results.List[0].Type.(*ast.StarExpr)
	return pool && ok && tenantMailType(ptr.X, "jobs", "Worker", file) && tenantMailIdent(fn.Type.Results.List[1].Type, "error")
}

func tenantMailConstruction(assign *ast.AssignStmt, name, pkg, method string, file *ast.File) bool {
	if assign.Tok != token.DEFINE || len(assign.Lhs) != 2 || len(assign.Rhs) != 1 || !tenantMailIdent(assign.Lhs[0], name) || !tenantMailIdent(assign.Lhs[1], "err") {
		return false
	}
	call, ok := assign.Rhs[0].(*ast.CallExpr)
	return ok && len(call.Args) > 0 && tenantMailIdent(call.Args[0], "pool") && tenantMailType(call.Fun, pkg, method, file)
}

func tenantMailType(expr ast.Expr, pkg, field string, file *ast.File) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != field {
		return false
	}
	alias, ok := selector.X.(*ast.Ident)
	if !ok {
		return false
	}
	for _, spec := range file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		name := path[strings.LastIndex(path, "/")+1:]
		if spec.Name != nil {
			name = spec.Name.Name
		}
		if name != alias.Name {
			continue
		}
		switch pkg {
		case "mail":
			return strings.HasSuffix(path, "/api/internal/mail")
		case "jobs":
			return path == "github.com/stopyellingatme/spinup/kit/jobs"
		case "pgxpool":
			return path == "github.com/jackc/pgx/v5/pgxpool"
		}
	}
	return false
}

func tenantMailCall(call *ast.CallExpr, receiver, method string, args ...string) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != method || !tenantMailIdent(selector.X, receiver) || len(call.Args) != len(args) || call.Ellipsis.IsValid() {
		return false
	}
	for i, name := range args {
		if !tenantMailIdent(call.Args[i], name) {
			return false
		}
	}
	return true
}

func tenantMailIdent(expr ast.Expr, name string) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && ident.Name == name
}

func tenantMailWorkerError(err error) error {
	return fmt.Errorf("migrate tenant mail worker %s: %w\nTry: check the worker file and add the registration from docs/upgrade/tenant-mail.md", tenantMailWorkerPath, err)
}
