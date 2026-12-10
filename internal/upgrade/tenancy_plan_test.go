package upgrade

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/tenancy"
)

// The codemod 0009_tenancy runs Plan and Apply in the preview tree (ADR 0043 section 15.3).
// It reads the resource list, and the resource generator reads the modules of the lock.

func TestPlanGeneratorPathsNameTheTenancyInputs(t *testing.T) {
	t.Parallel()
	paths := map[string]bool{}
	if err := addPlanGeneratorPaths(t.TempDir(), paths); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{tenancy.ListPath, project.LockFile, project.ConfigFile} {
		if !paths[name] {
			t.Errorf("addPlanGeneratorPaths does not name %s: %v", name, paths)
		}
	}
}

func TestPreviewTreeHoldsTheResourceList(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		list string
	}{
		{"list", "schema = 1\nconfirmed = true\n"},
		{"no list", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source, target := t.TempDir(), t.TempDir()
			writePlanFile(t, source, project.LockFile, "{}\n", 0o644)
			if tc.list != "" {
				writePlanFile(t, source, tenancy.ListPath, tc.list, 0o644)
			}
			paths := map[string]bool{}
			if err := addPlanGeneratorPaths(source, paths); err != nil {
				t.Fatal(err)
			}
			names := make([]string, 0, len(paths))
			for name := range paths {
				names = append(names, name)
			}
			slices.Sort(names)
			if err := copyPlanTree(context.Background(), source, target, names); err != nil {
				t.Fatalf("copyPlanTree: %v", err)
			}
			data, err := os.ReadFile(filepath.Join(target, tenancy.ListPath))
			switch {
			case tc.list == "" && !os.IsNotExist(err):
				t.Fatalf("preview list = %q, %v, want no file", data, err)
			case tc.list != "" && (err != nil || string(data) != tc.list):
				t.Fatalf("preview list = %q, %v, want %q", data, err, tc.list)
			}
			if _, err := os.Stat(filepath.Join(target, project.LockFile)); err != nil {
				t.Fatalf("preview lock: %v", err)
			}
		})
	}
}

func TestPreviewRunsWithAResourceList(t *testing.T) {
	t.Parallel()
	for _, list := range []bool{false, true} {
		r, root := runFixture(t, false)
		if list {
			writePlanFile(t, root, tenancy.ListPath, "schema = 1\nconfirmed = false\n", 0o644)
		}
		if _, err := r.Plan(context.Background(), Options{To: "0.2.0"}); err != nil {
			t.Fatalf("Plan with list %v: %v", list, err)
		}
	}
}
