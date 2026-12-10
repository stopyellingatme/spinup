package upgrade

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/ui"
	"github.com/stopyellingatme/spinup/internal/vfs"
)

// runState is stored only in the main checkout. Status names the next operation.
type runState struct {
	Schema             int            `json:"schema"`
	Chain              []string       `json:"chain"`
	Index              int            `json:"step"`
	Worktree           string         `json:"worktree"`
	Branch             string         `json:"branch"`
	Status             string         `json:"status"`
	Conflicts          []string       `json:"conflicts,omitempty"`
	CommittedConflicts []string       `json:"committed_conflicts,omitempty"`
	Lock               *manifest.Lock `json:"lock"`
	Plan               *Plan          `json:"plan,omitempty"`
	Options            Options        `json:"options"`
	Module             *moduleChange  `json:"module,omitempty"`
	UI                 bool           `json:"ui,omitempty"`
	// Pristine maps each generator file that matched its lock hash at the start of the
	// step to that hash. The lock write of the step refreshes these hashes. A state from
	// an older CLI has no such field, and the refresh then covers nothing.
	Pristine map[string]string `json:"pristine,omitempty"`
	// OpenAPIPending marks an OpenAPI generation that started and did not finish
	// (openapiMark). It is a field, not a status (ADR 0043 section 15.13). A state
	// from an older CLI has no such field, and it reads as false.
	OpenAPIPending bool `json:"openapi_pending,omitempty"`
}

func statePath(root string) string                 { return filepath.Join(root, ".spinup", "upgrade.json") }
func saveState(root string, state *runState) error { return writeUpgradeJSON(statePath(root), state) }

func loadState(root string) (*runState, error) {
	data, err := os.ReadFile(statePath(root))
	if err != nil {
		return nil, fmt.Errorf("load upgrade state: %w\nTry: start spinup upgrade", err)
	}
	var state runState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("load upgrade state: %w\nTry: restore .spinup/upgrade.json from a valid copy", err)
	}
	if err := state.validate(root); err != nil {
		return nil, err
	}
	return &state, nil
}

func (s *runState) validate(root string) error {
	invalid := func() error {
		return fmt.Errorf("load upgrade state: invalid or unsafe state\nTry: restore .spinup/upgrade.json from a valid copy")
	}
	if s.Schema != 1 || len(s.Chain) == 0 || s.Index < 0 || s.Index >= len(s.Chain) || s.Lock == nil {
		return invalid()
	}
	for _, v := range s.Chain {
		if _, err := chainVersion(v); err != nil {
			return invalid()
		}
	}
	to := s.Chain[len(s.Chain)-1]
	branch := "spinup/upgrade-" + to
	if s.Module != nil {
		if !s.Module.valid() || len(s.Chain) != 1 {
			return invalid()
		}
		branch = s.Module.branch()
	}
	if s.Worktree != filepath.Join(root, ".spinup", "upgrade", to) || s.Branch != branch {
		return invalid()
	}
	switch s.Status {
	case "step", "conflicts", "gofix", "after", "after-conflicts", "lock", sqlcStatus, "verify":
	default:
		return invalid()
	}
	if err := s.Lock.Validate(); err != nil {
		return err
	}
	for _, name := range append(slices.Clone(s.Conflicts), s.CommittedConflicts...) {
		clean, err := vfs.CleanPath(name)
		if err != nil || clean != name {
			return invalid()
		}
	}
	for name := range s.Pristine {
		clean, err := vfs.CleanPath(name)
		if err != nil || clean != name {
			return invalid()
		}
	}
	if s.Status != "step" && (s.Plan == nil || s.Plan.To != s.Chain[s.Index]) {
		return invalid()
	}
	return nil
}

func writeUpgradeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("encode upgrade state: %w\nTry: use valid upgrade metadata", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("create upgrade storage: %w\nTry: check .spinup/ permissions", err)
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".upgrade-*")
	if err != nil {
		return fmt.Errorf("create upgrade state: %w\nTry: check .spinup/ permissions", err)
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err = file.Chmod(0600); err == nil {
		_, err = file.Write(append(data, '\n'))
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(file.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("save upgrade state: %w\nTry: check .spinup/ permissions", err)
	}
	return nil
}

func unresolved(work string, paths []string) ([]string, error) {
	root, err := os.OpenRoot(work)
	if err != nil {
		return nil, fmt.Errorf("open conflict files: %w\nTry: restore the upgrade worktree", err)
	}
	defer root.Close()
	var result []string
	for _, name := range paths {
		data, err := root.ReadFile(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read conflict %q: %w\nTry: restore and resolve the file in %s", name, err, work)
		}
		open := false
		for _, line := range bytes.Split(data, []byte{'\n'}) {
			if bytes.HasPrefix(line, []byte("<<<<<<<")) {
				open = true
			}
			if open && bytes.HasPrefix(line, []byte(">>>>>>>")) {
				result = append(result, name)
				break
			}
		}
	}
	slices.Sort(result)
	return slices.Compact(result), nil
}

func conflictError(work string, paths []string) error {
	hint := "resolve the markers in " + work + ", then run spinup upgrade --continue"
	for _, file := range generatedFiles {
		if slices.Contains(paths, file.path) {
			hint += ". For " + file.path + ", run " + generatorCommand(file.pack) + " in the worktree, or restart with spinup upgrade --force-managed"
		}
	}
	return &ui.Error{What: "Upgrade has conflicts", Why: strings.Join(paths, ", "), Try: hint, Code: ui.ExitConflicts}
}

// resolvePlanConflicts records the user's resolved content for subsequent phases.
// Plan conflicts must no longer make GoFix and Verify skip the resolved step.
func (s *runState) resolvePlanConflicts() error {
	root, err := os.OpenRoot(s.Worktree)
	if err != nil {
		return fmt.Errorf("open resolved files: %w\nTry: restore the upgrade worktree", err)
	}
	defer root.Close()
	for i := range s.Plan.Files {
		file := &s.Plan.Files[i]
		if file.Action != ActionConflict || !slices.Contains(s.Conflicts, file.Path) {
			continue
		}
		data, err := root.ReadFile(file.Path)
		if errors.Is(err, os.ErrNotExist) {
			file.Action, file.Data = ActionDelete, nil
			continue
		}
		if err != nil {
			return fmt.Errorf("read resolved file %q: %w\nTry: check the file permissions and run spinup upgrade --continue", file.Path, err)
		}
		file.Action, file.Data = ActionMerge, data
	}
	return nil
}
