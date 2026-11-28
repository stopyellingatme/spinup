package migrate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/stopyellingatme/spinup/internal/manifest"
)

// RemoveNodeReportID identifies the codemod that moves the Node server files of an app to
// web/node-removed/ and prints the manual steps (ADR 0041 section 13.2).
const RemoveNodeReportID = "0008_remove_node_report"

// nodeRemovedDir holds the moved files. The doctor check web-server-files reports it.
const nodeRemovedDir = "web/node-removed"

// webServerFiles are the fixed candidate paths outside web/src/routes and web/src/lib/server.
var webServerFiles = []string{
	"web/src/hooks.server.ts", "web/src/hooks.server.js",
	"web/src/instrumentation.server.ts", "web/src/instrumentation.server.js",
	"deploy/Dockerfile.web",
}

// webServerRouteFiles are the route file names, with any extension, that need a server.
var webServerRouteFiles = []string{"+page.server.", "+layout.server.", "+server."}

// pnpmWorkspace is the managed pnpm file of the old web pack. The engine deletes a pristine
// copy. 0008 moves an edited copy, because it can hold overrides and allowBuilds entries.
const pnpmWorkspace = "web/pnpm-workspace.yaml"

// removedWebPackages are the names that web/package.json must not hold after the upgrade.
var removedWebPackages = []string{"@sveltejs/adapter-node", "@opentelemetry/sdk-node", "pnpm", "packageManager"}

// nodeReportMove is one planned move of a candidate file.
type nodeReportMove struct{ from, to string }

func init() { Register(removeNodeReport(os.Stdout)) }

// removeNodeReport returns the After codemod 0008. It writes its lines to out. It never
// fails the upgrade: a problem becomes a "Manual step:" line.
func removeNodeReport(out io.Writer) Migration {
	return Migration{
		ID: RemoveNodeReportID, Since: RemoveNodeSince, Desc: "Report the Node files that need a manual step", Stage: After,
		Plan: func(c *Ctx) ([]Change, error) {
			changes, _ := planNodeReport(c)
			return changes, nil
		},
		Apply: func(c *Ctx) error {
			changes, moves := planNodeReport(c)
			defer dropMovedOrphans(c)
			if len(changes) == 0 {
				return nil
			}
			failed := map[string]error{}
			if len(moves) > 0 {
				root, err := os.OpenRoot(c.Root)
				if err != nil {
					_, _ = fmt.Fprintf(out, "Manual step: move the Node server files to %s/ by hand (%v)\n", nodeRemovedDir, err)
					return nil
				}
				defer root.Close()
				for _, move := range moves {
					if err := moveNodeFile(root, move); err != nil {
						failed[move.from] = err
					}
				}
			}
			for _, change := range changes {
				switch {
				case strings.HasPrefix(change.Desc, "Manual step: "):
					_, _ = fmt.Fprintln(out, change.Desc)
				case failed[change.Path] != nil:
					_, _ = fmt.Fprintf(out, "Manual step: %s by hand (%v)\n", change.Desc, failed[change.Path])
				default:
					_, _ = fmt.Fprintf(out, "Migration %s: %s\n", RemoveNodeReportID, change.Desc)
				}
			}
			return nil
		},
	}
}

// planNodeReport returns the changes of 0008 in print order and the moves that they name.
// The moves come first, then the manual steps.
func planNodeReport(c *Ctx) ([]Change, []nodeReportMove) {
	root, err := os.OpenRoot(c.Root)
	if err != nil {
		return []Change{{Path: ".", Desc: fmt.Sprintf("Manual step: check the app for Node server files by hand (%v)", err)}}, nil
	}
	defer root.Close()
	var changes, manual []Change
	candidates, problems := nodeCandidates(root, c.Lock)
	manual = append(manual, problems...)
	moves := make([]nodeReportMove, 0, len(candidates))
	routeFiles := map[string][]string{}
	changedRoute := map[string]bool{}
	var ported []Change
	for _, from := range candidates {
		to, err := nodeRemovedTarget(root, from)
		if err != nil {
			manual = append(manual, Change{Path: from, Desc: fmt.Sprintf("Manual step: move %s to %s/ by hand (%v)", from, nodeRemovedDir, err)})
			continue
		}
		moves = append(moves, nodeReportMove{from: from, to: to})
		changes = append(changes, Change{Path: from, Desc: "move " + from + " to " + to})
		if route := generatorRoute(c.Lock, from); route != "" {
			routeFiles[route] = append(routeFiles[route], from)
			if !generatedFileUnchanged(root, c.Lock, from) {
				changedRoute[route] = true
				ported = append(ported, Change{Path: to, Desc: portByHand(root, from, to)})
			}
			continue
		}
		if from == "deploy/Dockerfile.web" {
			ported = append(ported, Change{Path: to, Desc: "Manual step: move your changes of " + to + " to deploy/Dockerfile.api (see docs/upgrade/remove-node.md, \"deploy\")"})
			continue
		}
		if from == pnpmWorkspace {
			ported = append(ported, Change{Path: to, Desc: "Manual step: move the overrides of " + to + " to the overrides key of web/package.json. bun reads trustedDependencies in web/package.json in place of allowBuilds."})
			continue
		}
		ported = append(ported, Change{Path: to, Desc: portByHand(root, from, to)})
	}
	routes := make([]string, 0, len(routeFiles))
	for route := range routeFiles {
		routes = append(routes, route)
	}
	slices.Sort(routes)
	for _, route := range routes {
		name := strings.TrimPrefix(route, "web/src/routes/")
		switch {
		case changedRoute[route]:
			manual = append(manual, Change{Path: route, Desc: "Manual step: do not regenerate the pages of " + route + " with --force. A regenerate replaces your changes with the default pages."})
		case generatorTemplate(c.Lock, route) == "gen/page":
			manual = append(manual, Change{Path: route, Desc: "Manual step: regenerate the pages of " + route + ": spinup g page ... --force"})
		default:
			manual = append(manual, Change{Path: route, Desc: "Manual step: regenerate the pages of " + route + ": spinup g resource " + name + " <fields> --pages-only --force"})
		}
	}
	manual = append(manual, ported...)
	if len(moves) > 0 {
		manual = append(manual, Change{Path: nodeRemovedDir, Desc: "Manual step: delete " + nodeRemovedDir + "/ when the app works. The doctor check web-server-files reports it until then."})
	}
	for _, name := range packageNames(root) {
		manual = append(manual, Change{Path: "web/package.json", Desc: "Manual step: remove " + name + " from web/package.json"})
	}
	manual = append(manual, environmentWeb(root)...)
	return append(changes, manual...), moves
}

// nodeCandidates returns the sorted candidate files and a manual step for each path that
// it cannot inspect. web/pnpm-workspace.yaml is a candidate when lock does not track it with
// its current hash: the engine orphaned it, or the planned delete has not happened yet.
func nodeCandidates(root *os.Root, lock *manifest.Lock) ([]string, []Change) {
	var found []string
	var problems []Change
	if data, err := root.ReadFile(pnpmWorkspace); err == nil {
		if lock == nil || lock.Files[pnpmWorkspace].Hash != manifest.Hash(data) {
			found = append(found, pnpmWorkspace)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		problems = append(problems, Change{Path: pnpmWorkspace, Desc: fmt.Sprintf("Manual step: check %s by hand (%v)", pnpmWorkspace, err)})
	}
	for _, name := range webServerFiles {
		info, err := root.Lstat(name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			problems = append(problems, Change{Path: name, Desc: fmt.Sprintf("Manual step: check %s by hand (%v)", name, err)})
		case !info.IsDir():
			found = append(found, name)
		}
	}
	walk := func(dir string, match func(string) bool) {
		err := fs.WalkDir(root.FS(), dir, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				if name == dir && errors.Is(err, fs.ErrNotExist) {
					return fs.SkipDir
				}
				return err
			}
			if entry.IsDir() {
				if entry.Name() == "node_modules" {
					return fs.SkipDir
				}
				return nil
			}
			if match(entry.Name()) {
				found = append(found, name)
			}
			return nil
		})
		if err != nil {
			problems = append(problems, Change{Path: dir, Desc: fmt.Sprintf("Manual step: check %s for Node server files by hand (%v)", dir, err)})
		}
	}
	walk("web/src/lib/server", func(string) bool { return true })
	walk("web/src/routes", func(name string) bool {
		return slices.ContainsFunc(webServerRouteFiles, func(prefix string) bool { return strings.HasPrefix(name, prefix) })
	})
	slices.Sort(found)
	return slices.Compact(found), problems
}

// nodeCandidatePath reports whether name is a path that 0008 moves.
func nodeCandidatePath(name string) bool {
	if name == pnpmWorkspace || slices.Contains(webServerFiles, name) || strings.HasPrefix(name, "web/src/lib/server/") {
		return true
	}
	return strings.HasPrefix(name, "web/src/routes/") && slices.ContainsFunc(webServerRouteFiles, func(prefix string) bool {
		return strings.HasPrefix(path.Base(name), prefix)
	})
}

// dropMovedOrphans removes from the lock each orphan and each file entry that is a candidate
// path and that is gone from the tree, so the next lock names no moved file. The engine
// records an orphan for each edited file that the new templates drop, before 0008 moves the
// file. A generator-owned server page (class scaffold, template gen/resource) keeps its file
// entry through the plan, and no generator writes that path again.
func dropMovedOrphans(c *Ctx) {
	if c.Lock == nil || (len(c.Lock.Orphans) == 0 && len(c.Lock.Files) == 0) {
		return
	}
	root, err := os.OpenRoot(c.Root)
	if err != nil {
		return
	}
	defer root.Close()
	gone := func(name string) bool {
		if !nodeCandidatePath(name) {
			return false
		}
		_, err := root.Lstat(name)
		return errors.Is(err, fs.ErrNotExist)
	}
	if len(c.Lock.Orphans) > 0 {
		c.Lock.Orphans = slices.DeleteFunc(slices.Clone(c.Lock.Orphans), gone)
	}
	for name := range c.Lock.Files {
		if gone(name) {
			delete(c.Lock.Files, name)
		}
	}
}

// RemoveNodeReportInputs returns the sorted regular files under dir that 0008 reads: the
// candidates, web/pnpm-workspace.yaml, and the files under web/node-removed/ that decide the
// free targets. The upgrade preview copies them, so its plan names the same moves as the run.
func RemoveNodeReportInputs(dir string) ([]string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	candidates, _ := nodeCandidates(root, nil)
	var inputs []string
	for _, name := range candidates {
		if info, err := root.Lstat(name); err == nil && info.Mode().IsRegular() {
			inputs = append(inputs, name)
		}
	}
	err = fs.WalkDir(root.FS(), nodeRemovedDir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			if name == nodeRemovedDir && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipDir
			}
			return err
		}
		if entry.Type().IsRegular() {
			inputs = append(inputs, name)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(inputs)
	return slices.Compact(inputs), nil
}

// nodeRemovedTarget returns the free path under web/node-removed/ for from. A path that
// exists is never overwritten: the target gets the first free suffix .1, .2, and so on.
func nodeRemovedTarget(root *os.Root, from string) (string, error) {
	base := nodeRemovedDir + "/" + strings.TrimPrefix(from, "web/")
	// A parent that is a file blocks the move. Lstat of the target reports that only on some
	// systems: Windows answers "not found" for a path below a file. Check each parent here.
	for dir := path.Dir(base); dir != "." && dir != "/"; dir = path.Dir(dir) {
		if info, err := root.Stat(dir); err == nil && !info.IsDir() {
			return "", fmt.Errorf("%s is not a directory", dir)
		}
	}
	for n := range 1000 {
		target := base
		if n > 0 {
			target += "." + strconv.Itoa(n)
		}
		_, err := root.Lstat(target)
		if errors.Is(err, fs.ErrNotExist) {
			return target, nil
		}
		if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("%s and its suffixes .1 to .999 exist", base)
}

// moveNodeFile moves one candidate and removes the directories that the move empties.
// It never overwrites a path.
func moveNodeFile(root *os.Root, move nodeReportMove) error {
	if _, err := root.Lstat(move.to); err == nil {
		return fmt.Errorf("%s exists", move.to)
	}
	if err := root.MkdirAll(path.Dir(move.to), 0o755); err != nil {
		return err
	}
	if err := root.Rename(move.from, move.to); err != nil {
		return err
	}
	removeEmptyParents(root, path.Dir(move.from))
	return nil
}

// removeEmptyParents removes dir and its parents while they are empty. It keeps web,
// web/src, web/src/lib, web/src/routes, and deploy. An empty directory holds no content, and
// the doctor check web-server-files reports an empty web/src/lib/server.
func removeEmptyParents(root *os.Root, dir string) {
	for ; dir != "." && !slices.Contains([]string{"web", "web/src", "web/src/lib", "web/src/routes", "deploy"}, dir); dir = path.Dir(dir) {
		if entries, err := fs.ReadDir(root.FS(), dir); err != nil || len(entries) > 0 {
			return
		}
		if root.Remove(dir) != nil {
			return
		}
	}
}

// generatorRoute returns the top route directory of from when a lock entry under that
// directory names the generator resource or page. It returns "" otherwise.
func generatorRoute(lock *manifest.Lock, from string) string {
	rest, ok := strings.CutPrefix(from, "web/src/routes/")
	if !ok || lock == nil {
		return ""
	}
	segment, _, nested := strings.Cut(rest, "/")
	if !nested {
		return ""
	}
	route := "web/src/routes/" + segment
	for name, entry := range lock.Files {
		if strings.HasPrefix(name, route+"/") && (entry.Template == "gen/resource" || entry.Template == "gen/page") {
			return route
		}
	}
	return ""
}

// portByHand returns the manual step for a moved file that the user must port.
func portByHand(root *os.Root, from, to string) string {
	return "Manual step: port " + to + " to a +page.ts load or a client call (see docs/upgrade/remove-node.md, \"" + nodePattern(root, from) + "\")"
}

// generatedFileUnchanged reports whether from still has the hash of its lock entry. A file
// with no entry, or a file that cannot be read, counts as changed.
func generatedFileUnchanged(root *os.Root, lock *manifest.Lock, from string) bool {
	entry, ok := lock.Files[from]
	if !ok {
		return false
	}
	data, err := root.ReadFile(from)
	return err == nil && entry.Hash == manifest.Hash(data)
}

// generatorTemplate returns gen/page when the lock entries below route name no gen/resource
// entry and at least one gen/page entry. It returns gen/resource otherwise.
func generatorTemplate(lock *manifest.Lock, route string) string {
	template := "gen/resource"
	for name, entry := range lock.Files {
		if strings.HasPrefix(name, route+"/") {
			switch entry.Template {
			case "gen/resource":
				return "gen/resource"
			case "gen/page":
				template = "gen/page"
			}
		}
	}
	return template
}

// nodePattern names the section of docs/upgrade/remove-node.md for a moved file.
func nodePattern(root *os.Root, from string) string {
	name := path.Base(from)
	switch {
	case strings.HasPrefix(from, "web/src/lib/server/"):
		return "server-only module"
	case strings.HasPrefix(name, "hooks.server.") || strings.HasPrefix(name, "instrumentation.server."):
		return "hooks"
	case strings.HasPrefix(name, "+server."):
		return "endpoint"
	}
	data, err := root.ReadFile(from)
	if err == nil && bytes.Contains(data, []byte("export const actions")) {
		return "actions"
	}
	return "load"
}

// packageNames returns the removed names that web/package.json still holds. It reads the
// JSON keys. When the file is not valid JSON (for example, it has conflict markers), it
// searches for each name as a quoted string.
func packageNames(root *os.Root) []string {
	data, err := root.ReadFile("web/package.json")
	if err != nil {
		return nil
	}
	var pkg map[string]any
	if err := json.Unmarshal(data, &pkg); err != nil {
		var names []string
		for _, name := range removedWebPackages {
			if bytes.Contains(data, []byte(strconv.Quote(name))) {
				names = append(names, name)
			}
		}
		return names
	}
	var names []string
	for _, name := range removedWebPackages {
		_, top := pkg[name]
		held := top
		for _, field := range []string{"dependencies", "devDependencies", "optionalDependencies", "peerDependencies", "engines"} {
			if table, ok := pkg[field].(map[string]any); ok {
				if _, ok := table[name]; ok {
					held = true
				}
			}
		}
		if held {
			names = append(names, name)
		}
	}
	return names
}

// environmentWeb returns a manual step for each environment file that still configures the
// web container. It reads the files with the TOML reader and never writes them.
func environmentWeb(root *os.Root) []Change {
	names, err := fs.Glob(root.FS(), "deploy/environments/*.toml")
	if err != nil {
		return nil
	}
	var changes []Change
	for _, name := range names {
		data, err := root.ReadFile(name)
		if err != nil {
			changes = append(changes, Change{Path: name, Desc: fmt.Sprintf("Manual step: check %s for replicas.web and [resources.web] by hand (%v)", name, err)})
			continue
		}
		var env map[string]any
		if err := toml.Unmarshal(data, &env); err != nil {
			changes = append(changes, Change{Path: name, Desc: fmt.Sprintf("Manual step: check %s for replicas.web and [resources.web] by hand (the file is not valid TOML)", name)})
			continue
		}
		web := false
		for _, table := range []string{"replicas", "resources"} {
			if values, ok := env[table].(map[string]any); ok {
				if _, ok := values["web"]; ok {
					web = true
				}
			}
		}
		if web {
			changes = append(changes, Change{Path: name, Desc: "Manual step: remove web from " + name + " (the web container is gone)"})
		}
	}
	return changes
}
