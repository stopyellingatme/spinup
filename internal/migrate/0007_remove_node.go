package migrate

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"

	"github.com/stopyellingatme/spinup/internal/compat"
	"github.com/stopyellingatme/spinup/internal/manifest"
)

// RemoveNodeID identifies the codemod that drops the answers of Node mode and pnpm
// (ADR 0041 section 13.2).
const RemoveNodeID = "0007_remove_node"

// RemoveNodeSince is the template version that removes Node mode, pnpm, and the web
// container. The codemods 0007 and 0008 run when an upgrade crosses it. The value is the
// commit count of the change that set it (ADR 0041 section 13.1).
const RemoveNodeSince = "0.1.0-alpha.1207"

// removedNodeAnswers are the answers that ADR 0041 removed, in the order of the printed lines.
var removedNodeAnswers = []string{"frontend_mode", "package_manager"}

// pnpmSeed is the pnpm seed file of the web pack. The engine never removes a seed, so the
// codemod deletes it. The engine then drops its lock entry. The old web pack also rendered
// web/pnpm-workspace.yaml, but as a managed file: the engine deletes a pristine copy and
// orphans an edited one, and 0008 moves the orphan to web/node-removed/.
const pnpmSeed = "web/pnpm-lock.yaml"

// removeNodeAnswersSince is the first template version that records the answers
// frontend_mode and package_manager. Before it, every web app used Node mode and pnpm.
const removeNodeAnswersSince = "0.1.0-alpha.302"

// removeNodeFirstRelease is the first released template version. The lower versions
// (0.0.x and 0.0.0-dev) come from dev builds and tests, so their missing answers mean nothing.
const removeNodeFirstRelease = "0.1.0-alpha.0"

// removeNodeKind is the kind of app that the lock answers describe.
type removeNodeKind string

const (
	removeNodeNode      removeNodeKind = "node"
	removeNodePnpmEmbed removeNodeKind = "pnpm-embed"
	removeNodeBunEmbed  removeNodeKind = "bun-embed"
	removeNodeAPIOnly   removeNodeKind = "api-only"
)

func init() { Register(removeNode(os.Stdout)) }

// removeNode returns the Before codemod 0007. It writes one line for each action to out.
func removeNode(out io.Writer) Migration {
	return Migration{
		ID: RemoveNodeID, Since: RemoveNodeSince, Desc: "Remove Node mode and pnpm", Stage: Before,
		Plan: planRemoveNode,
		Apply: func(c *Ctx) error {
			changes, err := planRemoveNode(c)
			if err != nil {
				return err
			}
			if len(changes) == 0 {
				return nil
			}
			root, err := os.OpenRoot(c.Root)
			if err != nil {
				return removeNodeError(".", err)
			}
			defer root.Close()
			for _, change := range changes {
				if change.Path == pnpmSeed {
					if err := root.Remove(change.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
						return removeNodeError(change.Path, err)
					}
				}
			}
			for _, key := range removedNodeAnswers {
				delete(c.Answers, key)
			}
			for _, change := range changes {
				_, _ = fmt.Fprintf(out, "Migration %s: %s\n", RemoveNodeID, change.Desc)
			}
			return nil
		},
	}
}

// planRemoveNode lists the actions of 0007 in order: the removed answers, then the pnpm seed.
func planRemoveNode(c *Ctx) ([]Change, error) {
	var changes []Change
	for _, key := range removedNodeAnswers {
		if _, ok := c.Answers[key]; ok {
			changes = append(changes, Change{Path: "spinup.lock", Desc: "drop the answer " + key})
		}
	}
	kind := removeNodeKindOf(c.Lock, c.Answers)
	if kind != removeNodeNode && kind != removeNodePnpmEmbed {
		return changes, nil
	}
	root, err := os.OpenRoot(c.Root)
	if err != nil {
		return nil, removeNodeError(".", err)
	}
	defer root.Close()
	info, err := root.Lstat(pnpmSeed)
	if errors.Is(err, fs.ErrNotExist) {
		return changes, nil
	}
	if err != nil {
		return nil, removeNodeError(pnpmSeed, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("remove the pnpm seed %s: the path is a directory\nTry: move %s out of web/, then run spinup upgrade again", pnpmSeed, pnpmSeed)
	}
	return append(changes, Change{Path: pnpmSeed, Desc: "delete the seed " + pnpmSeed + " (bun writes web/bun.lock)"}), nil
}

// LegacyNodeLock reports whether lock belongs to an app that still uses Node mode or pnpm.
// The legacy guard of the CLI uses it (ADR 0041 section 4.2).
func LegacyNodeLock(lock *manifest.Lock) bool {
	if lock == nil {
		return false
	}
	kind := removeNodeKindOf(lock, lock.Answers)
	return kind == removeNodeNode || kind == removeNodePnpmEmbed
}

// removeNodeKindOf reads the kind of app from the packs and the version of the lock and from
// the answers. An answer that answers does not hold comes from the lock answers. A web app
// before removeNodeAnswersSince has no answers: it used Node mode and pnpm. A lock at or
// after RemoveNodeSince is never a Node or pnpm app.
func removeNodeKindOf(lock *manifest.Lock, answers map[string]any) removeNodeKind {
	if lock == nil || !slices.Contains(lock.Packs, "web") {
		return removeNodeAPIOnly
	}
	version, err := compat.ParseVersion(lock.TemplateVersion)
	known := err == nil
	if known && version.Compare(mustVersion(RemoveNodeSince)) >= 0 {
		return removeNodeBunEmbed
	}
	beforeAnswers := known && version.Compare(mustVersion(removeNodeFirstRelease)) >= 0 && version.Compare(mustVersion(removeNodeAnswersSince)) < 0
	answer := func(key, old string) any {
		if value, ok := answers[key]; ok {
			return value
		}
		if value, ok := lock.Answers[key]; ok {
			return value
		}
		if beforeAnswers {
			return old
		}
		return nil
	}
	switch {
	case answer("frontend_mode", "node") == "node":
		return removeNodeNode
	case answer("package_manager", "pnpm") == "pnpm":
		return removeNodePnpmEmbed
	default:
		return removeNodeBunEmbed
	}
}

// mustVersion parses a version constant of this package.
func mustVersion(s string) compat.Version {
	version, err := compat.ParseVersion(s)
	if err != nil {
		panic(err)
	}
	return version
}

func removeNodeError(path string, err error) error {
	return fmt.Errorf("remove Node mode at %s: %w\nTry: check the permissions of the upgrade worktree and run spinup upgrade --continue", path, err)
}
