package connect_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/connect"
)

// vendorWords are names of outside services. The package knows no named vendor (ADR 0049 sections 1.4 and 5.8).
var vendorWords = []string{
	"google", "gmail", "microsoft", "outlook", "azure", "office365", "apple", "icloud", "github", "gitlab",
	"slack", "stripe", "retell", "salesforce", "hubspot", "zoom", "facebook", "twitter", "okta", "auth0",
	"dropbox", "notion", "calendly", "quickbooks", "xero", "shopify", "twilio", "zendesk", "intuit", "amazon",
}

// TestNeutralNames checks each exported name and each file name of the package and of the fake,
// and that no file imports golang.org/x/oauth2 (ADR 0049 section 1.5).
func TestNeutralNames(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{".", "oauthfake"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("list %s: %v", dir, err)
		}
		fset := token.NewFileSet()
		for _, name := range files {
			check := func(kind, text string) {
				lower := strings.ToLower(text)
				for _, w := range vendorWords {
					if strings.Contains(lower, w) {
						t.Errorf("%s: the %s %q holds the vendor name %q", name, kind, text, w)
					}
				}
			}
			check("file name", filepath.Base(name))
			file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range file.Imports {
				if strings.Contains(imp.Path.Value, "oauth2") {
					t.Errorf("%s imports %s", name, imp.Path.Value)
				}
			}
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			ast.Inspect(file, func(n ast.Node) bool {
				if d, ok := n.(*ast.Ident); ok && d.IsExported() {
					check("name", d.Name)
				}
				return true
			})
		}
	}
}

func TestTokenRedacted(t *testing.T) {
	t.Parallel()
	const marker = "MARKER-token-7f3a"
	tok := connect.Token{Access: marker + "-access", Refresh: marker + "-refresh", Expiry: testStart, Scopes: []string{"read"},
		Fields: map[string]string{"account_id": marker}}
	const want = "connect.Token(redacted)"
	for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		if got := fmt.Sprintf(format, tok); got != want {
			t.Errorf("%s prints %q, want %q", format, got, want)
		}
		if got := fmt.Sprintf(format, &tok); strings.Contains(got, marker) {
			t.Errorf("%s of a pointer prints %q", format, got)
		}
	}
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "token", tok, "pointer", &tok)
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "token", tok)
	if strings.Contains(buf.String(), marker) || strings.Count(buf.String(), want) != 3 {
		t.Errorf("slog prints %s", buf.String())
	}
	data, _ := json.Marshal(struct{ T connect.Token }{tok})
	if strings.Contains(string(data), marker) {
		t.Errorf("JSON prints %s", data)
	}
	env := connect.ProviderEnv{ClientID: "client-1", ClientSecret: marker}
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		if got := fmt.Sprintf(format, env); strings.Contains(got, marker) || !strings.Contains(got, "client-1") {
			t.Errorf("%s of ProviderEnv prints %q", format, got)
		}
	}
	buf.Reset()
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "env", env)
	if data, _ := json.Marshal(env); strings.Contains(buf.String()+string(data), marker) {
		t.Errorf("ProviderEnv prints the secret: %s %s", buf.String(), data)
	}
}
