package webtool

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The server files of a web app (ADR 0041 section 10). The web app is an
// adapter-static SPA that the Go binary serves, so a SvelteKit server file
// never runs. This file finds these files and the quarantine directory
// web/node-removed/ that the remove-Node codemod writes. The doctor check
// web-server-files and spinup build use it. It registers nothing, so a package
// that imports it gets no doctor check.

// ServerFilesTry is the Try line of every failure of the check and of spinup build.
const ServerFilesTry = "follow docs/upgrade/remove-node.md"

// QuarantineDir is the quarantine directory under web/.
const QuarantineDir = "node-removed"

// serverFilePaths are the fixed paths under web/ that spinup refuses.
var serverFilePaths = []string{
	"src/hooks.server.ts",
	"src/hooks.server.js",
	"src/instrumentation.server.ts",
	"src/instrumentation.server.js",
	"src/lib/server",
	QuarantineDir,
}

// serverRoutePrefixes are the route file names under web/src/routes/ that
// spinup refuses, with any extension.
var serverRoutePrefixes = []string{"+page.server.", "+layout.server.", "+server."}

// serverFilesWhy explains a failure. It says what spinup refuses and why. It
// makes no claim about a prerendered +server.* file: spinup refuses every one.
const serverFilesWhy = ". The Go binary serves only the static build of web/, so spinup refuses every SvelteKit server file, also a +server.* file with export const prerender = true. Move the server code to the Go API"

// WithoutQuarantine removes the quarantine directory from found and reports whether it was there.
func WithoutQuarantine(found []string) ([]string, bool) {
	kept := found[:0:0]
	quarantine := false
	for _, path := range found {
		if path == "web/"+QuarantineDir {
			quarantine = true
			continue
		}
		kept = append(kept, path)
	}
	return kept, quarantine
}

// ServerFiles returns the sorted slash paths, relative to root, of the
// SvelteKit server files under root/web/src that the static web app cannot
// run. It does not list the quarantine directory, because the web build never
// reads it. spinup build calls it before the web build.
func ServerFiles(root string) ([]string, error) {
	found, err := FindServerFiles(filepath.Join(root, "web"))
	if err != nil {
		return nil, err
	}
	found, _ = WithoutQuarantine(found)
	return found, nil
}

// ServerFilesMessage is the message of a failure for the paths that ServerFiles returns.
func ServerFilesMessage(found []string) string {
	return "web/ has server files that the static web app cannot run: " + strings.Join(found, ", ") + serverFilesWhy
}

// FindServerFiles returns the sorted slash paths, relative to the project
// root, of the server files under web, with the quarantine directory. A missing
// web directory has none.
func FindServerFiles(web string) ([]string, error) {
	var found []string
	for _, rel := range serverFilePaths {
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
		for _, prefix := range serverRoutePrefixes {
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
