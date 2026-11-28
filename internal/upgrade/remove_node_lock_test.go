package upgrade

import (
	"slices"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/migrate"
)

// TestRemoveNodeDropsPnpmLockEntry proves the lock-entry rule of ADR 0041 section 13.2: the
// codemod 0007 deletes the seed web/pnpm-lock.yaml, and the next lock has no entry for it.
func TestRemoveNodeDropsPnpmLockEntry(t *testing.T) {
	t.Parallel()
	const pkg = "{\"name\": \"demo\"}\n"
	old := planVersion("0.0.1",
		planSpec{path: "web/package.json", data: pkg, class: "managed"},
		planSpec{path: "web/pnpm-lock.yaml", data: "lockfileVersion: '9.0'\n", class: "seed"},
	)
	newer := planVersion(migrate.RemoveNodeSince,
		planSpec{path: "web/package.json", data: pkg, class: "managed"},
		planSpec{path: "web/bun.lock", data: "{}\n", class: "seed"},
	)
	for _, v := range []any{old.Packs, newer.Packs} {
		v.(fstest.MapFS)["web/pack.toml"] = &fstest.MapFile{Data: []byte("name = 'web'\n")}
	}
	lock := manifest.New()
	lock.TemplateVersion = old.Version
	lock.Packs = []string{"base", "web"}
	lock.Answers = map[string]any{"app_name": "demo", "frontend_mode": "node", "package_manager": "pnpm"}
	lock.Files["web/package.json"] = manifest.FileEntry{Class: manifest.Managed, Template: "base/file0.tmpl", Hash: manifest.Hash([]byte(pkg)), Mode: "0644"}
	lock.Files["web/pnpm-lock.yaml"] = manifest.FileEntry{Class: manifest.Seed}
	root := t.TempDir()
	writePlanFile(t, root, "web/package.json", pkg, 0o644)
	writePlanFile(t, root, "web/pnpm-lock.yaml", "lockfileVersion: '9.0'\n", 0o644)

	pending, err := migrate.Pending(old.Version, newer.Version, nil, migrate.Before)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(pending, func(m migrate.Migration) bool { return m.ID == migrate.RemoveNodeID })
	if index < 0 {
		t.Fatalf("%s is not pending from %s to %s", migrate.RemoveNodeID, old.Version, newer.Version)
	}
	c := &migrate.Ctx{Root: root, From: old.Version, To: newer.Version, Answers: clonePlanAnswers(lock.Answers), Lock: lock}
	if err := pending[index].Apply(c); err != nil {
		t.Fatal(err)
	}

	plan, err := BuildPlan(t.Context(), PlanInput{Root: root, Lock: lock, Old: old, New: newer, OldAnswers: lock.Answers, NewAnswers: c.Answers})
	if err != nil {
		t.Fatal(err)
	}
	decisions := map[string]Action{}
	for _, d := range plan.Files {
		decisions[d.Path] = d.Action
	}
	if decisions["web/pnpm-lock.yaml"] != ActionDelete || decisions["web/bun.lock"] != ActionCreate {
		t.Fatalf("decisions = %v, want delete web/pnpm-lock.yaml and create web/bun.lock", decisions)
	}
	if len(plan.Tombstoned) != 0 {
		t.Fatalf("the deleted seed became a tombstone: %v", plan.Tombstoned)
	}
	next, err := NextLock(lock, plan, newer, c.Answers)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := next.Files["web/pnpm-lock.yaml"]; ok {
		t.Fatal("the next lock keeps an entry for web/pnpm-lock.yaml")
	}
	if entry, ok := next.Files["web/bun.lock"]; !ok || entry.Class != manifest.Seed {
		t.Fatalf("web/bun.lock entry = %+v, %v, want a seed", entry, ok)
	}
	for _, key := range []string{"frontend_mode", "package_manager"} {
		if _, ok := next.Answers[key]; ok {
			t.Fatalf("the next lock keeps the answer %s: %v", key, next.Answers)
		}
	}
	if lock.Answers["frontend_mode"] != "node" {
		t.Fatal("the codemod changed the answers of the old lock")
	}
}
