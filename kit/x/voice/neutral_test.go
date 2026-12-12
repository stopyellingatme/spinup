package voice_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// vendorWords are the words that no exported name and no struct field of the
// package voice holds (ADR 0046 section 1.3).
var vendorWords = []string{"retell", "llm", "voice_id", "response_engine", "data_storage"}

const (
	voicePath = "github.com/stopyellingatme/spinup/kit/x/voice"
	textsPath = "github.com/stopyellingatme/spinup/kit/x/sms"
)

// packageFiles parses each Go file of the package voice that is not a test.
func packageFiles(t *testing.T) []*ast.File {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		t.Fatal("the package voice has no Go file")
	}
	return files
}

func vendorWord(s string) string {
	low := strings.ToLower(s)
	for _, w := range vendorWords {
		if strings.Contains(low, w) {
			return w
		}
	}
	return ""
}

func TestNoAdapterImport(t *testing.T) {
	t.Parallel()
	for _, f := range packageFiles(t) {
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if strings.HasPrefix(p, voicePath+"/") {
				t.Errorf("the package voice imports %s. It must import no package under its own directory", p)
			}
			// The texts packages and the voice package do not import each other (ADR 0054 section 11.3).
			if p == textsPath || strings.HasPrefix(p, textsPath+"/") {
				t.Errorf("the package voice imports the texts package %s", p)
			}
		}
	}
}

func TestNoVendorWord(t *testing.T) {
	t.Parallel()
	check := func(kind, name string) {
		if w := vendorWord(name); w != "" {
			t.Errorf("%s %q holds the vendor word %q", kind, name, w)
		}
	}
	for _, f := range packageFiles(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if n.Name.IsExported() {
					check("the function", n.Name.Name)
				}
			case *ast.TypeSpec:
				if n.Name.IsExported() {
					check("the type", n.Name.Name)
				}
			case *ast.ValueSpec:
				for _, id := range n.Names {
					if id.IsExported() {
						check("the name", id.Name)
					}
				}
			case *ast.StructType:
				for _, field := range n.Fields.List {
					for _, id := range field.Names {
						check("the struct field", id.Name)
					}
					if field.Tag != nil {
						tag, _ := strconv.Unquote(field.Tag.Value)
						check("the struct tag", reflect.StructTag(tag).Get("json"))
					}
				}
			}
			return true
		})
	}
}

func TestVendorWordFinds(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"RetellAgent", "LLMID", "Voice_ID", "response_engine", "data_storage_setting"} {
		if vendorWord(s) == "" {
			t.Errorf("vendorWord(%q) found no word", s)
		}
	}
	for _, s := range []string{"Provider", "AgentSpec", "Storage", "VoiceID"} {
		if w := vendorWord(s); w != "" {
			t.Errorf("vendorWord(%q) = %q, want none", s, w)
		}
	}
}
