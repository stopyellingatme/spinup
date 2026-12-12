package resource

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestMigrationPathsOrder checks that the generator reads the migrations in the order of goose.
func TestMigrationPathsOrder(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, name := range []string{"api/db/kit/00012_tenants.sql", "api/db/migrations/00019_tenancy.sql", "api/db/migrations/2_notes.sql", "api/db/migrations/notes.txt"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("-- +goose Up\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := migrationPaths(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"api/db/kit/00012_tenants.sql", "api/db/migrations/2_notes.sql", "api/db/migrations/00019_tenancy.sql"}
	for i := range got {
		got[i] = filepath.ToSlash(got[i])
	}
	if !slices.Equal(got, want) {
		t.Fatalf("migrationPaths = %v, want %v", got, want)
	}
}
