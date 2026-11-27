package webtool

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

func TestCommands(t *testing.T) {
	for _, tc := range []struct {
		manager, client string
		want            []string
	}{
		{"pnpm", "openapi-fetch", []string{"pnpm install --frozen-lockfile --offline", "pnpm install", "pnpm install --lockfile-only --prefer-offline --ignore-scripts", "pnpm install --lockfile-only --prefer-offline --ignore-scripts", "pnpm install --lockfile-only --prefer-offline --ignore-scripts", "pnpm check --flag", "pnpm exec vite --flag", "pnpm dlx sv@1.0.0 --flag", "pnpm exec openapi-typescript ../api/openapi/bundle.gen.yaml -o output", "pnpm exec openapi-typescript ../api/openapi/bundle.gen.yaml -o output"}},
		{"pnpm", "heyapi", []string{"pnpm install --frozen-lockfile --offline", "pnpm install", "pnpm install --lockfile-only --prefer-offline --ignore-scripts", "pnpm install --lockfile-only --prefer-offline --ignore-scripts", "pnpm install --lockfile-only --prefer-offline --ignore-scripts", "pnpm check --flag", "pnpm exec vite --flag", "pnpm dlx sv@1.0.0 --flag", "pnpm exec openapi-ts --input ../api/openapi/bundle.gen.yaml --output output", "pnpm exec openapi-typescript ../api/openapi/bundle.gen.yaml -o output"}},
		{"bun", "openapi-fetch", []string{"bun install --frozen-lockfile --offline", "bun install", "bun install --lockfile-only", "bun install --lockfile-only --offline", "bun install --lockfile-only", "bun --bun run check --flag", "bunx --bun --no-install vite --flag", "bunx --bun sv@1.0.0 --flag", "bunx --bun --no-install openapi-typescript ../api/openapi/bundle.gen.yaml -o output", "bunx --bun --no-install openapi-typescript ../api/openapi/bundle.gen.yaml -o output"}},
		{"bun", "heyapi", []string{"bun install --frozen-lockfile --offline", "bun install", "bun install --lockfile-only", "bun install --lockfile-only --offline", "bun install --lockfile-only", "bun --bun run check --flag", "bunx --bun --no-install vite --flag", "bunx --bun sv@1.0.0 --flag", "bunx --bun --no-install openapi-ts --input ../api/openapi/bundle.gen.yaml --output output", "bunx --bun --no-install openapi-typescript ../api/openapi/bundle.gen.yaml -o output"}},
	} {
		t.Run(tc.manager+"/"+tc.client, func(t *testing.T) {
			mode := "embed"
			if tc.manager == "pnpm" {
				mode = "node"
			}
			tool := For(map[string]any{"frontend_mode": mode, "package_manager": tc.manager, "api_client": tc.client})
			cmds := []string{tool.Install(true, true).String(), tool.Install(false, false).String(), tool.RefreshLock().String(), tool.RefreshLockWith(true).String(), tool.RefreshLockWith(false).String(), tool.Run("check", "--flag").String(), tool.Exec("vite", "--flag").String(), tool.Dlx("sv@1.0.0", "--flag").String(), tool.Client("output").String(), tool.Schema("output").String()}
			if !reflect.DeepEqual(cmds, tc.want) {
				t.Errorf("commands = %q, want %q", cmds, tc.want)
			}
			if got := tool.InWeb("/app", tool.Run("dev")).Dir; got != filepath.Join("/app", "web") {
				t.Errorf("directory = %q", got)
			}
		})
	}
}

func TestNoDirectBunCommands(t *testing.T) {
	root := ".."
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		slash := filepath.ToSlash(rel)
		if strings.HasPrefix(slash, "webtool/") || strings.HasPrefix(slash, "doctor/quick/") || strings.HasPrefix(slash, "testutil/") || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		aliases := map[string]bool{}
		for _, imp := range file.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return err
			}
			if p == "github.com/stopyellingatme/spinup/internal/exec" {
				name := "exec"
				if imp.Name != nil {
					name = imp.Name.Name
				}
				aliases[name] = true
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			c, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			sel, ok := c.Type.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Cmd" {
				return true
			}
			ident, ok := sel.X.(*ast.Ident)
			if !ok || !aliases[ident.Name] {
				return true
			}
			for _, e := range c.Elts {
				kv, ok := e.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := kv.Key.(*ast.Ident)
				if !ok || key.Name != "Name" {
					continue
				}
				lit, ok := kv.Value.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				name, err := strconv.Unquote(lit.Value)
				if err == nil && (name == "bun" || name == "bunx") {
					t.Errorf("%s: direct %s command", fset.Position(lit.Pos()), name)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestClientDir(t *testing.T) {
	build := t.TempDir()
	got, err := ClientDir(build)
	if err != nil || got != build {
		t.Fatalf("missing client: got %q, %v", got, err)
	}
	client := filepath.Join(build, "client")
	if err := os.WriteFile(client, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ClientDir(build); err != nil || got != build {
		t.Fatalf("client file: got %q, %v", got, err)
	}
	if err := os.Remove(client); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(client, 0o750); err != nil {
		t.Fatal(err)
	}
	if got, err := ClientDir(build); err != nil || got != client {
		t.Fatalf("client dir: got %q, %v", got, err)
	}
	if BuildDir != "build" {
		t.Fatalf("BuildDir = %q", BuildDir)
	}
}
