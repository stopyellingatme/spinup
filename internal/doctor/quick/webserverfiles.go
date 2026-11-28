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

const webServerFilesTry = "follow docs/upgrade/remove-node.md"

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
	"node-removed",
}

// webServerRoutePrefixes are the route file names under web/src/routes/ that
// the check refuses, with any extension.
var webServerRoutePrefixes = []string{"+page.server.", "+layout.server.", "+server."}

func webServerFiles(_ context.Context, c *doctor.Context) doctor.Result {
	if c.Root == "" || !web(c) {
		return skip()
	}
	found, err := findWebServerFiles(filepath.Join(c.Root, "web"))
	if err != nil {
		return fail(fmt.Sprintf("cannot inspect web/ for server files: %v", err), "check the permissions of web/ and repeat spinup doctor")
	}
	if len(found) == 0 {
		return doctor.Result{Status: doctor.OK, Message: "web/ has no server files"}
	}
	return fail(
		"web/ has server files that the static web app cannot run: "+strings.Join(found, ", ")+
			". adapter-static cannot run a +server.* file, even with export const prerender = true",
		webServerFilesTry)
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
