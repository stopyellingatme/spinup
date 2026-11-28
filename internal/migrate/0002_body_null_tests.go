package migrate

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/stopyellingatme/spinup/internal/manifest"
)

// handlerTestsGlob selects the generated resource tests, relative to the project root.
const handlerTestsGlob = "api/internal/handlers/*_test.go"

// staleBodyNullTests returns the sorted paths of the handler tests that hold the stale
// "body null" case, relative to root. httpx.CheckJSONBody answers a null body with 422 and
// no field errors, so the old generated case fails after codemod 0002. A file that does not
// parse, or whose case differs from the generated form, stays as it is.
func staleBodyNullTests(root string) ([]string, error) {
	matches, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(handlerTestsGlob)))
	if err != nil {
		return nil, fmt.Errorf("find %s: %w\nTry: check the file names in api/internal/handlers", handlerTestsGlob, err)
	}
	var paths []string
	for _, match := range matches {
		rel, err := filepath.Rel(root, match)
		if err != nil {
			return nil, fmt.Errorf("find %s: %w\nTry: check the file names in api/internal/handlers", handlerTestsGlob, err)
		}
		rel = filepath.ToSlash(rel)
		data, err := readRegular(root, rel)
		if err != nil {
			return nil, err
		}
		if data == nil {
			continue
		}
		if _, changed := removeStaleBodyNull(data); changed {
			paths = append(paths, rel)
		}
	}
	slices.Sort(paths)
	return paths, nil
}

// fixStaleBodyNullTests removes the stale case from each path and returns the changed paths.
// It keeps the lock in step with each rewrite (see refreshPristineHash).
func fixStaleBodyNullTests(root string, paths []string, lock *manifest.Lock) ([]string, error) {
	var changed []string
	for _, rel := range paths {
		data, err := readRegular(root, rel)
		if err != nil {
			return changed, err
		}
		if data == nil {
			continue
		}
		fixed, ok := removeStaleBodyNull(data)
		if !ok {
			continue
		}
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(rel)), fixed, 0o644); err != nil {
			return changed, fmt.Errorf("write %s: %w\nTry: check the file permissions", rel, err)
		}
		refreshPristineHash(lock, rel, data, fixed)
		changed = append(changed, rel)
	}
	return changed, nil
}

// refreshPristineHash sets the lock hash of rel to the hash of fixed when the entry hash
// equals the hash of old. The generator records each handler test in the lock, and
// spinup destroy deletes only a file whose bytes match that hash. Without this step the
// rewrite makes the test look edited, so destroy keeps it and deletes its handler. An
// entry that differs from old belongs to a user edit and stays as it is. A nil lock or a
// missing entry gets no new entry.
func refreshPristineHash(lock *manifest.Lock, rel string, old, fixed []byte) {
	if lock == nil {
		return
	}
	entry, ok := lock.Files[rel]
	if !ok || entry.Hash != manifest.Hash(old) {
		return
	}
	entry.Hash = manifest.Hash(fixed)
	lock.Files[rel] = entry
}

// readRegular reads a regular file under root. It returns nil for a missing file or a
// path that is not a regular file, so the codemod leaves such a path alone.
func readRegular(root, rel string) ([]byte, error) {
	path := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("check %s: %w\nTry: check the file permissions", rel, err)
	}
	if !info.Mode().IsRegular() {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w\nTry: check the file permissions", rel, err)
	}
	return data, nil
}

// removeStaleBodyNull removes every generated element of this form from the table of a
// Test<Plural>RequiresFields function:
//
//	{"body null", "null", []httpx.FieldError{
//		{Field: "title", Message: "is required"},
//	}},
//
// It removes only whole lines and changes no other byte.
func removeStaleBodyNull(src []byte) ([]byte, bool) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, parser.SkipObjectResolution)
	if err != nil {
		return src, false
	}
	type span struct{ start, end int }
	var spans []span
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || !requiresFieldsTest(fn.Name.Name) {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			table, ok := n.(*ast.CompositeLit)
			if !ok || !fieldErrorTable(table.Type) {
				return true
			}
			for _, elt := range table.Elts {
				fields, ok := staleBodyNullCase(elt)
				if !ok {
					continue
				}
				if s, ok := generatedLines(src, fset.Position(elt.Pos()).Offset, fset.Position(elt.End()).Offset, fields); ok {
					spans = append(spans, span{s[0], s[1]})
				}
			}
			return false
		})
	}
	if len(spans) == 0 {
		return src, false
	}
	out := slices.Clone(src)
	for i := len(spans) - 1; i >= 0; i-- {
		out = append(out[:spans[i].start], out[spans[i].end:]...)
	}
	// The result must still parse. Otherwise keep the file as it is.
	if _, err := parser.ParseFile(token.NewFileSet(), "", out, parser.SkipObjectResolution); err != nil {
		return src, false
	}
	return out, true
}

// requiresFieldsTest reports a generated name such as TestTodosRequiresFields.
func requiresFieldsTest(name string) bool {
	return strings.HasPrefix(name, "Test") && strings.HasSuffix(name, "RequiresFields") && len(name) > len("TestRequiresFields")
}

// fieldErrorTable reports the generated table type:
// []struct{ name, body string; want []httpx.FieldError }.
func fieldErrorTable(expr ast.Expr) bool {
	array, ok := expr.(*ast.ArrayType)
	if !ok || array.Len != nil {
		return false
	}
	st, ok := array.Elt.(*ast.StructType)
	if !ok || st.Fields == nil || len(st.Fields.List) != 2 {
		return false
	}
	first, second := st.Fields.List[0], st.Fields.List[1]
	if len(first.Names) != 2 || first.Names[0].Name != "name" || first.Names[1].Name != "body" || !isIdent(first.Type, "string") {
		return false
	}
	return len(second.Names) == 1 && second.Names[0].Name == "want" && isFieldErrorSlice(second.Type)
}

// staleBodyNullCase reports {"body null", "null", []httpx.FieldError{{Field: "x", Message: "is required"}, ...}}
// and returns the field names in order.
func staleBodyNullCase(expr ast.Expr) ([]string, bool) {
	lit, ok := expr.(*ast.CompositeLit)
	if !ok || lit.Type != nil || len(lit.Elts) != 3 {
		return nil, false
	}
	if !isString(lit.Elts[0], "body null") || !isString(lit.Elts[1], "null") {
		return nil, false
	}
	want, ok := lit.Elts[2].(*ast.CompositeLit)
	if !ok || !isFieldErrorSlice(want.Type) || len(want.Elts) == 0 {
		return nil, false
	}
	var fields []string
	for _, elt := range want.Elts {
		fe, ok := elt.(*ast.CompositeLit)
		if !ok || fe.Type != nil || len(fe.Elts) != 2 {
			return nil, false
		}
		field, ok1 := fe.Elts[0].(*ast.KeyValueExpr)
		message, ok2 := fe.Elts[1].(*ast.KeyValueExpr)
		if !ok1 || !ok2 || !isIdent(field.Key, "Field") || !isIdent(message.Key, "Message") || !isString(message.Value, "is required") {
			return nil, false
		}
		name, ok := stringValue(field.Value)
		if !ok {
			return nil, false
		}
		fields = append(fields, name)
	}
	return fields, true
}

// generatedLines returns the whole lines of the element at [start, end) when their text is
// exactly the gofmt form of the generator, with any indent. A comment or another change
// inside the element makes it differ, so the codemod keeps it.
func generatedLines(src []byte, start, end int, fields []string) ([2]int, bool) {
	lineStart := bytes.LastIndexByte(src[:start], '\n') + 1
	indent := string(src[lineStart:start])
	if strings.Trim(indent, "\t") != "" {
		return [2]int{}, false
	}
	var want strings.Builder
	fmt.Fprintf(&want, "%s{\"body null\", \"null\", []httpx.FieldError{\n", indent)
	for _, field := range fields {
		fmt.Fprintf(&want, "%s\t{Field: %s, Message: \"is required\"},\n", indent, strconv.Quote(field))
	}
	fmt.Fprintf(&want, "%s}},\n", indent)
	stop := lineStart + want.Len()
	if end > stop || stop > len(src) || string(src[lineStart:stop]) != want.String() {
		return [2]int{}, false
	}
	return [2]int{lineStart, stop}, true
}

func isIdent(expr ast.Expr, name string) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == name
}

func isFieldErrorSlice(expr ast.Expr) bool {
	array, ok := expr.(*ast.ArrayType)
	if !ok || array.Len != nil {
		return false
	}
	sel, ok := array.Elt.(*ast.SelectorExpr)
	return ok && isIdent(sel.X, "httpx") && sel.Sel.Name == "FieldError"
}

func stringValue(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)
	return value, err == nil
}

func isString(expr ast.Expr, want string) bool {
	value, ok := stringValue(expr)
	return ok && value == want
}
