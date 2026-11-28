package migrate

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
)

// RemoveNodeID identifies the codemod that drops the answers of Node mode and pnpm
// (ADR 0041 section 13.2).
const RemoveNodeID = "0007_remove_node"

// RemoveNodeSince is the template version that removes Node mode, pnpm, and the web
// container. The codemods 0007 and 0008 run when an upgrade crosses it. The value is a
// placeholder until the main loop sets the commit count of the release (ADR 0041 section 13.1).
const RemoveNodeSince = "0.1.0-alpha.1300"

// removedNodeAnswers are the answers that ADR 0041 removed, in the order of the printed lines.
var removedNodeAnswers = []string{"frontend_mode", "package_manager"}

// pnpmSeeds are the pnpm seed files of the web pack. The engine never removes a seed, so
// the codemod deletes them. The engine then drops their lock entries.
var pnpmSeeds = []string{"web/pnpm-lock.yaml", "web/pnpm-workspace.yaml"}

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
				if slices.Contains(pnpmSeeds, change.Path) {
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

// planRemoveNode lists the actions of 0007 in order: the removed answers, then the pnpm seeds.
func planRemoveNode(c *Ctx) ([]Change, error) {
	var changes []Change
	for _, key := range removedNodeAnswers {
		if _, ok := c.Answers[key]; ok {
			changes = append(changes, Change{Path: "spinup.lock", Desc: "drop the answer " + key})
		}
	}
	kind := removeNodeKindOf(c)
	if kind != removeNodeNode && kind != removeNodePnpmEmbed {
		return changes, nil
	}
	root, err := os.OpenRoot(c.Root)
	if err != nil {
		return nil, removeNodeError(".", err)
	}
	defer root.Close()
	for _, path := range pnpmSeeds {
		info, err := root.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, removeNodeError(path, err)
		}
		if info.IsDir() {
			return nil, fmt.Errorf("remove the pnpm seed %s: the path is a directory\nTry: move %s out of web/, then run spinup upgrade again", path, path)
		}
		changes = append(changes, Change{Path: path, Desc: "delete the seed " + path + " (bun writes web/bun.lock)"})
	}
	return changes, nil
}

// removeNodeKindOf reads the kind of app from the answers and the packs of the lock.
func removeNodeKindOf(c *Ctx) removeNodeKind {
	switch {
	case c.Lock == nil || !slices.Contains(c.Lock.Packs, "web"):
		return removeNodeAPIOnly
	case c.Answers["frontend_mode"] == "node":
		return removeNodeNode
	case c.Answers["package_manager"] == "pnpm":
		return removeNodePnpmEmbed
	default:
		return removeNodeBunEmbed
	}
}

func removeNodeError(path string, err error) error {
	return fmt.Errorf("remove Node mode at %s: %w\nTry: check the permissions of the upgrade worktree and run spinup upgrade --continue", path, err)
}
