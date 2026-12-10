package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	livegen "github.com/stopyellingatme/spinup/internal/gen/live"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/migrate"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/templates"
	"github.com/stopyellingatme/spinup/internal/tenancy"
)

// PlanReport contains the plans for the complete version chain.
// Its JSON representation excludes file contents.
type PlanReport struct {
	// Steps lists each plan in upgrade order.
	Steps []*Plan
}

type reportFile struct {
	Path     string         `json:"path"`
	From     string         `json:"from,omitempty"`
	Action   Action         `json:"action"`
	Class    manifest.Class `json:"class"`
	Template string         `json:"template,omitempty"`
	Mode     string         `json:"mode"`
	Reason   string         `json:"reason,omitempty"`
}
type reportStep struct {
	From           string       `json:"from"`
	To             string       `json:"to"`
	Files          []reportFile `json:"files"`
	Tombstoned     []string     `json:"tombstoned"`
	MissingManaged []string     `json:"missing_managed"`
}

// MarshalJSON encodes stable plan metadata without template or application contents.
func (p PlanReport) MarshalJSON() ([]byte, error) {
	steps := make([]reportStep, 0, len(p.Steps))
	for _, plan := range p.Steps {
		step := reportStep{From: plan.From, To: plan.To, Files: []reportFile{}, Tombstoned: plan.Tombstoned, MissingManaged: plan.MissingManaged}
		for _, f := range plan.Files {
			step.Files = append(step.Files, reportFile{Path: f.Path, From: f.From, Action: f.Action, Class: f.Class, Template: f.Template, Mode: fmt.Sprintf("%04o", f.Mode.Perm()), Reason: f.Reason})
		}
		steps = append(steps, step)
	}
	return json.Marshal(struct {
		Steps []reportStep `json:"steps"`
	}{Steps: steps})
}

// Plan previews every step and writes only .spinup/plan.json in the project.
func (r *Runner) Plan(ctx context.Context, o Options) (*PlanReport, error) {
	if err := r.defaults(); err != nil {
		return nil, err
	}
	lock, err := r.lock()
	if err != nil {
		return nil, err
	}
	versions, err := chain(ctx, r.Source, lock.TemplateVersion, o.To, nil)
	if err != nil {
		return nil, err
	}
	versions, err = r.pluginChain(ctx, lock, versions, o.Offline)
	if err != nil {
		return nil, err
	}
	report, err := r.preview(ctx, lock, versions, o)
	if err != nil {
		return nil, err
	}
	if err := writeUpgradeJSON(filepath.Join(r.Root, ".spinup", "plan.json"), report); err != nil {
		return nil, err
	}
	return report, nil
}

func (r *Runner) preview(ctx context.Context, lock *manifest.Lock, versions []string, o Options, changes ...*moduleChange) (*PlanReport, error) {
	var change *moduleChange
	targetPacks := PackSet{}
	answers := lock.Answers
	if len(changes) > 0 && changes[0] != nil {
		change = changes[0]
		targetPacks.Names, answers = change.Packs, change.Answers
	}
	_, namesForRender := targetPacks.resolve(nil, lock.Packs)
	temp, err := os.MkdirTemp("", "spinup-plan-")
	if err != nil {
		return nil, fmt.Errorf("create plan directory: %w\nTry: check temporary directory permissions", err)
	}
	defer os.RemoveAll(temp)
	paths := make(map[string]bool)
	for name := range lock.Files {
		paths[name] = true
	}
	if err := addPlanMigrationPaths(r.Root, paths); err != nil {
		return nil, fmt.Errorf("inspect project migrations for planning: %w\nTry: check permissions on api/db/migrations and api/db/kit", err)
	}
	if err := addPlanGeneratorPaths(r.Root, paths); err != nil {
		return nil, err
	}
	if err := addPlanNodeServerPaths(r.Root, paths); err != nil {
		return nil, err
	}
	for _, version := range versions {
		to, loadErr := r.Source.Load(ctx, version)
		if loadErr != nil {
			return nil, loadErr
		}
		from, loadErr := r.Source.Load(ctx, lock.TemplateVersion)
		if loadErr != nil && !errors.Is(loadErr, templates.ErrVersionUnavailable) {
			return nil, loadErr
		}
		_, selection, pluginErr := r.pluginPacks(ctx, lock, from, to, targetPacks, o.Offline)
		if pluginErr != nil {
			return nil, pluginErr
		}
		to, namesForRender = selection.resolve(to, namesForRender)
		rendered, renderErr := Render(to, namesForRender, answers)
		if renderErr != nil {
			return nil, renderErr
		}
		for _, file := range rendered.Files {
			paths[file.Path] = true
		}
	}
	names := make([]string, 0, len(paths))
	for name := range paths {
		names = append(names, name)
	}
	slices.Sort(names)
	if err := copyPlanTree(ctx, r.Root, temp, names); err != nil {
		return nil, fmt.Errorf("copy project for planning: %w\nTry: check project file permissions", err)
	}
	report := &PlanReport{Steps: []*Plan{}}
	if len(versions) == 0 {
		if _, err := fmt.Fprintln(r.Out, "Already up to date."); err != nil {
			return nil, err
		}
	}
	for _, version := range versions {
		to, err := r.Source.Load(ctx, version)
		if err != nil {
			return nil, err
		}
		from, err := r.Source.Load(ctx, lock.TemplateVersion)
		if err != nil && !errors.Is(err, templates.ErrVersionUnavailable) {
			return nil, err
		}
		oldPacks, newPacks, err := r.pluginPacks(ctx, lock, from, to, targetPacks, o.Offline)
		if err != nil {
			return nil, err
		}
		// Apply Before codemods only in the temporary tree. The real project and lock stay unchanged.
		shadow := *lock
		shadow.AppliedMigrations = slices.Clone(lock.AppliedMigrations)
		lock = &shadow
		answers = clonePlanAnswers(answers)
		migrationCtx := &migrate.Ctx{Root: temp, From: lock.TemplateVersion, To: to.Version, Answers: answers, Lock: lock, Runner: r.Exec, Old: from, New: to}
		if err := r.previewMigrations(migrationCtx, migrate.Before); err != nil {
			return nil, err
		}
		answers = migrationCtx.Answers
		plan, err := BuildPlan(ctx, PlanInput{Root: temp, Lock: lock, Old: from, New: to, OldAnswers: lock.Answers, NewAnswers: answers, OldPacks: &oldPacks, NewPacks: &newPacks, Merger: r.Merger, ForceManaged: o.ForceManaged})
		if err != nil {
			return nil, err
		}
		if err := requireBase(plan, from, lock.TemplateVersion); err != nil {
			return nil, err
		}
		if change != nil {
			if err := change.editPlan(temp, plan); err != nil {
				return nil, err
			}
		}
		lock, err = NextLock(lock, plan, to, answers, newPacks)
		if err != nil {
			return nil, err
		}
		if err := applyGeneratedPlan(ctx, temp, lock, plan, o.ForceManaged); err != nil {
			return nil, err
		}
		if err := plan.Format(r.Out); err != nil {
			return nil, err
		}
		if err := printKitNotes(r.Out, to, r.behaviorVersion(lock)); err != nil {
			return nil, err
		}
		report.Steps = append(report.Steps, plan)
		if err := r.previewMigrations(migrationCtx, migrate.After); err != nil {
			return nil, err
		}
	}
	return report, nil
}

// addPlanGeneratorPaths includes generator inputs that need not appear in the lock.
func addPlanGeneratorPaths(source string, paths map[string]bool) error {
	paths[project.ConfigFile] = true
	// The codemod 0009_tenancy reads the resource list, and the resource generator reads the
	// modules of the lock (ADR 0043 section 15.3).
	paths[tenancy.ListPath] = true
	paths[project.LockFile] = true
	root, err := os.OpenRoot(source)
	if err != nil {
		return fmt.Errorf("open generator inputs for planning: %w\nTry: check the project permissions", err)
	}
	defer root.Close()
	// The MCP tools and the live feeds of the app need no lock entry, but their markers
	// decide tools_gen.go and feeds_gen.go.
	for _, dir := range []string{"api/internal/mcp", livegen.Dir} {
		entries, err := fs.ReadDir(root.FS(), dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect generator inputs for planning: %w\nTry: check permissions on %s", err, dir)
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".go") {
				paths[dir+"/"+entry.Name()] = true
			}
		}
	}
	return nil
}

// addPlanNodeServerPaths includes the inputs of the codemod 0008 that need not appear in the
// lock: user server files and the files under web/node-removed/. The preview then names the
// same moves as the upgrade (ADR 0041 section 13.2).
func addPlanNodeServerPaths(source string, paths map[string]bool) error {
	inputs, err := migrate.RemoveNodeReportInputs(source)
	if err != nil {
		return fmt.Errorf("inspect the Node server files for planning: %w\nTry: check permissions on web/src and web/node-removed", err)
	}
	for _, name := range inputs {
		paths[name] = true
	}
	return nil
}

func addPlanMigrationPaths(source string, paths map[string]bool) error {
	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, dir := range []string{"api/db/migrations", "api/db/kit"} {
		entries, err := fs.ReadDir(root.FS(), dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			paths[dir+"/"+entry.Name()] = true
		}
	}
	return nil
}

// printKitNotes prints the kit steps of a target version and the behavior versions that are
// newer than the one the app selects. Behaviors are opt-in: the plan only names them.
func printKitNotes(out io.Writer, to *templates.Version, behavior int) error {
	if len(to.KitMigration) == 0 {
		return nil
	}
	notes, err := migrate.ParseKitNotes(to.KitMigration)
	if err != nil {
		return fmt.Errorf("read kit notes for %s: %w", to.Version, err)
	}
	for _, step := range notes.Steps {
		if _, err := fmt.Fprintf(out, "Kit %s [%s]: %s\n", step.ID, step.Kind, step.Desc); err != nil {
			return fmt.Errorf("print kit notes: %w\nTry: use a writable output", err)
		}
	}
	for _, b := range notes.Behaviors {
		if b.Version <= behavior {
			continue
		}
		if _, err := fmt.Fprintf(out, "Kit behavior %d (opt in with behavior_version = %d in spinup.toml): %s\n", b.Version, b.Version, b.Desc); err != nil {
			return fmt.Errorf("print kit notes: %w\nTry: use a writable output", err)
		}
	}
	return nil
}

// behaviorVersion returns the behavior version that the app selects in spinup.toml. It falls back
// to the lock, and then to 1, when spinup.toml cannot be read.
func (r *Runner) behaviorVersion(lock *manifest.Lock) int {
	if cfg, err := project.Load(r.Root); err == nil {
		return cfg.EffectiveBehaviorVersion()
	}
	if lock != nil && lock.BehaviorVersion > 1 {
		return lock.BehaviorVersion
	}
	return 1
}

// Copy only paths that planning reads. Unrelated files and ignored dependency trees
// can be large, contain secrets, or contain symlinks outside the project.
func copyPlanTree(ctx context.Context, source, target string, paths []string) error {
	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := root.Stat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		dest := filepath.Join(target, filepath.FromSlash(name))
		if info.IsDir() {
			if err := os.MkdirAll(dest, 0755); err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("copy %q: not a regular file", name)
		}
		data, err := root.ReadFile(name)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(dest, data, info.Mode().Perm()); err != nil {
			return err
		}
	}
	return nil
}

// previewMigrations reports codemods and simulates Before changes in the temporary tree.
func (r *Runner) previewMigrations(c *migrate.Ctx, stage migrate.Stage) error {
	pending, err := migrate.Pending(c.From, c.To, c.Lock.AppliedMigrations, stage)
	if err != nil {
		return err
	}
	for _, m := range pending {
		changes, planErr := m.Plan(c)
		for _, change := range changes {
			// The Apply step of a report codemod prints its manual steps after the merge.
			report := m.ID == migrate.RemoveNodeReportID || m.ID == migrate.TenancyReportID
			if r.skipManualSteps && report && strings.HasPrefix(change.Desc, "Manual step: ") {
				continue
			}
			if _, err := fmt.Fprintf(r.Out, "Migration %s: %s: %s\n", m.ID, change.Path, change.Desc); err != nil {
				return fmt.Errorf("print migration plan: %w\nTry: use a writable output", err)
			}
		}
		if planErr != nil {
			return planErr
		}
		if stage == migrate.Before {
			if err := m.Apply(c); err != nil {
				return err
			}
			c.Lock.AppliedMigrations = append(c.Lock.AppliedMigrations, m.ID)
		}
	}
	return nil
}
