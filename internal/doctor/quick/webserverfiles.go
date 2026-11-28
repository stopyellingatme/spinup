package quick

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/stopyellingatme/spinup/internal/doctor"
)

// The check web-server-files (ADR 0041 section 10). The web app is an
// adapter-static SPA that the Go binary serves, so a SvelteKit server file
// never runs. The check finds these files and the quarantine directory
// web/node-removed/ that the remove-Node codemod writes.
//
// The quick run (spinup dev) fails only on the server files under web/src,
// because they break the web app. Vite never reads web/node-removed/, so the
// quick run only warns about it. The user can then run spinup dev to check the
// ported app before the quarantine is deleted. The full run (spinup doctor)
// fails on both.

// ServerFilesTry is the Try line of every failure of the check and of spinup build.
const ServerFilesTry = "follow docs/upgrade/remove-node.md"

// nodeRemovedDir is the quarantine directory under web/.
const nodeRemovedDir = "node-removed"

func init() {
	doctor.Register(doctor.Check{ID: "web-server-files", Title: "Web server files", Scope: doctor.Local, Quick: true, Run: webServerFiles})
}

// webServerFilePaths are the fixed paths under web/ that the check refuses.
var webServerFilePaths = []string{
	"src/hooks.server.ts",
	"src/hooks.server.js",
	"src/instrumentation.server.ts",
	"src/instrumentation.server.js",
	"src/lib/server",
	nodeRemovedDir,
}

// webServerRoutePrefixes are the route file names under web/src/routes/ that
// the check refuses, with any extension.
var webServerRoutePrefixes = []string{"+page.server.", "+layout.server.", "+server."}

// webServerFilesWhy explains a failure. It says what spinup refuses and why. It
// makes no claim about a prerendered +server.* file: spinup refuses every one.
const webServerFilesWhy = ". The Go binary serves only the static build of web/, so spinup refuses every SvelteKit server file, also a +server.* file with export const prerender = true. Move the server code to the Go API"

func webServerFiles(_ context.Context, c *doctor.Context) doctor.Result {
	if c.Root == "" || !web(c) {
		return skip()
	}
	found, err := findWebServerFiles(filepath.Join(c.Root, "web"))
	if err != nil {
		return fail(fmt.Sprintf("cannot inspect web/ for server files: %v", err), "check the permissions of web/ and repeat spinup doctor")
	}
	quarantine := false
	if c.Quick {
		found, quarantine = withoutQuarantine(found)
	}
	if len(found) > 0 {
		return fail(ServerFilesMessage(found), ServerFilesTry)
	}
	if quarantine {
		return doctor.Result{Status: doctor.Warn, Message: "web/node-removed/ holds the server files of the old app. Vite does not read it. Delete it when the app works", Try: ServerFilesTry}
	}
	return doctor.Result{Status: doctor.OK, Message: "web/ has no server files"}
}

// withoutQuarantine removes web/node-removed from found and reports whether it was there.
func withoutQuarantine(found []string) ([]string, bool) {
	kept := found[:0:0]
	quarantine := false
	for _, path := range found {
		if path == "web/"+nodeRemovedDir {
			quarantine = true
			continue
		}
		kept = append(kept, path)
	}
	return kept, quarantine
}

// ServerFiles returns the sorted slash paths, relative to root, of the
// SvelteKit server files under root/web/src that the static web app cannot
// run. It does not list the quarantine web/node-removed/, because the web
// build never reads it. spinup build calls it before the web build.
func ServerFiles(root string) ([]string, error) {
	found, err := findWebServerFiles(filepath.Join(root, "web"))
	if err != nil {
		return nil, err
	}
	found, _ = withoutQuarantine(found)
	return found, nil
}

// ServerFilesMessage is the message of a failure for the paths that ServerFiles returns.
func ServerFilesMessage(found []string) string {
	return "web/ has server files that the static web app cannot run: " + strings.Join(found, ", ") + webServerFilesWhy
}

// findWebServerFiles returns the sorted slash paths, relative to the project
// root, of the server files under web. A missing web directory has none.
func findWebServerFiles(web string) ([]string, error) {
	var found []string
	for _, rel := range webServerFilePaths {
		_, err := os.Lstat(filepath.Join(web, filepath.FromSlash(rel)))
		if err == nil {
			found = append(found, "web/"+rel)
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	routes := filepath.Join(web, "src", "routes")
	err := filepath.WalkDir(routes, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if path == routes && errors.Is(err, fs.ErrNotExist) {
				return filepath.SkipDir
			}
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		for _, prefix := range webServerRoutePrefixes {
			if strings.HasPrefix(entry.Name(), prefix) {
				rel, err := filepath.Rel(web, path)
				if err != nil {
					return err
				}
				found = append(found, "web/"+filepath.ToSlash(rel))
				break
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(found)
	return found, nil
}
