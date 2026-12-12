package destroy

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stopyellingatme/spinup/internal/gen/fields"
	"github.com/stopyellingatme/spinup/internal/gen/resource"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/tenancy"
)

// TestBuildTenantFiles proves that destroy resource removes the isolation
// test and the list entry of its table, and keeps the shared schema test and
// the other entries (ADR 0043 section 7.4).
func TestBuildTenantFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	lock := manifest.New()
	list := tenancy.List{Schema: 1, Confirmed: false, Tables: []tenancy.Table{
		{Name: "imports", Scope: tenancy.ScopeManual, Reason: "the owner moves this table by hand"},
		{Name: "notes", Scope: tenancy.ScopeTenant, Generated: true},
		{Name: "todos", Scope: tenancy.ScopeTenant, Generated: true},
	}}
	files := map[string][]byte{
		"api/internal/handlers/todos_tenant_test.go":  []byte("package handlers_test\n"),
		"api/internal/handlers/tenant_schema_test.go": []byte("package handlers_test\n"),
		tenancy.ListPath: list.Marshal(),
	}
	for path, data := range files {
		p := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		lock.Files[path] = manifest.FileEntry{Class: manifest.Scaffold, Template: "gen/resource", Hash: manifest.Hash(data), Mode: "0644"}
	}
	name, _ := fields.ParseName("todo")
	if !slices.Contains(resource.Paths(name), "api/internal/handlers/todos_tenant_test.go") {
		t.Fatalf("resource.Paths lacks the isolation test: %v", resource.Paths(name))
	}
	plan, err := Build(t.Context(), Options{Root: root, Kind: "resource", Name: "todo"}, lock)
	if err != nil {
		t.Fatal(err)
	}
	isolation, ok := plan.Files.Get("api/internal/handlers/todos_tenant_test.go")
	if !ok || !isolation.Delete {
		t.Errorf("plan does not remove the isolation test: %v", plan.Files.Paths())
	}
	if _, ok := plan.Files.Get("api/internal/handlers/tenant_schema_test.go"); ok {
		t.Error("plan changes the shared schema test")
	}
	entry, ok := plan.Files.Get(tenancy.ListPath)
	if !ok || entry.Delete {
		t.Fatalf("plan does not update %s: %v", tenancy.ListPath, plan.Files.Paths())
	}
	want := list
	want.Remove("todos")
	if string(entry.Data) != string(want.Marshal()) {
		t.Fatalf("list:\n%s\nwant:\n%s", entry.Data, want.Marshal())
	}

	// A resource with no entry leaves the list alone.
	plan, err = Build(t.Context(), Options{Root: root, Kind: "resource", Name: "task"}, lock)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plan.Files.Get(tenancy.ListPath); ok {
		t.Error("plan updates the list for a table with no entry")
	}
}
