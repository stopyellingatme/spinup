package upgrade

import (
	"errors"
	"fmt"
	"os"

	"github.com/stopyellingatme/spinup/internal/manifest"
)

// A generator file is a lock entry whose template is a generator ID, such as gen/resource.
// spinup destroy deletes such a file only when its bytes match the lock hash. The codemods,
// go fix, and the generators of a step can rewrite a generator file that the user never
// edited. The engine takes the pristine set at the start of each step and refreshes those
// hashes before it writes the lock of the step, so each rewrite by the step keeps the file
// pristine. The rule is simple: every change of a pristine file in the upgrade worktree
// before the lock commit belongs to the step, also an edit that resolves a conflict.

// pristineFiles returns the generator files of lock whose bytes in root match their lock
// hash, as a map from the path to that hash. A missing file, a path that is not a regular
// file, and an edited file are not in the set. A lock with no generator file gives nil.
func pristineFiles(root string, lock *manifest.Lock) (map[string]string, error) {
	if lock == nil || len(lock.Files) == 0 {
		return nil, nil
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open the upgrade worktree: %w\nTry: restore the upgrade worktree, then run spinup upgrade --continue", err)
	}
	defer dir.Close()
	var set map[string]string
	for path, entry := range lock.Files {
		if !generatorTemplate(entry.Template) || entry.Hash == "" {
			continue
		}
		data, ok, err := readPristine(dir, path)
		if err != nil {
			return nil, err
		}
		if !ok || manifest.Hash(data) != entry.Hash {
			continue
		}
		if set == nil {
			set = make(map[string]string)
		}
		set[path] = entry.Hash
	}
	return set, nil
}

// refreshPristine sets the lock hash of each file of the pristine set whose bytes changed
// since the set was taken. It changes no other field and never adds an entry. It skips a
// path that the lock no longer holds, a path whose template is no longer a generator ID,
// and a file that no longer exists. Running it twice gives the same lock.
func refreshPristine(root string, lock *manifest.Lock, set map[string]string) error {
	if lock == nil || len(set) == 0 {
		return nil
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("open the upgrade worktree: %w\nTry: restore the upgrade worktree, then run spinup upgrade --continue", err)
	}
	defer dir.Close()
	for path, before := range set {
		entry, ok := lock.Files[path]
		if !ok || !generatorTemplate(entry.Template) {
			continue
		}
		data, ok, err := readPristine(dir, path)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if hash := manifest.Hash(data); hash != before {
			entry.Hash = hash
			lock.Files[path] = entry
		}
	}
	return nil
}

// readPristine reads a regular file under dir. It reports false for a missing path and for
// a path that is not a regular file.
func readPristine(dir *os.Root, path string) ([]byte, bool, error) {
	info, err := dir.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("check generator file %s: %w\nTry: check the file permissions in the upgrade worktree, then run spinup upgrade --continue", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, false, nil
	}
	data, err := dir.ReadFile(path)
	if err != nil {
		return nil, false, fmt.Errorf("read generator file %s: %w\nTry: check the file permissions in the upgrade worktree, then run spinup upgrade --continue", path, err)
	}
	return data, true, nil
}
