// Package packsql gives the tests of the kit the kit migrations of the template
// packs (ADR 0043 section 3.8). A test loads every kit migration of a pack, so a
// new kit migration needs no edit of the test helpers.
package packsql

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// packsDir is the directory of the template packs, relative to the repository root.
const packsDir = "internal/templates/packs"

// Kit returns each *.sql file of internal/templates/packs/<pack>/files/api/db/kit/
// for the named packs, with the file name as the key. A pack with no kit
// directory adds no file. A pack that does not exist fails the test.
func Kit(t testing.TB, packs ...string) fstest.MapFS {
	t.Helper()
	root, err := packsRoot()
	if err != nil {
		t.Fatalf("packsql: %v", err)
	}
	out := fstest.MapFS{}
	for _, pack := range packs {
		dir := filepath.Join(root, pack)
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			t.Fatalf("packsql: the pack %q does not exist in %s\nTry: use the name of a directory under %s", pack, root, packsDir)
		}
		names, err := filepath.Glob(filepath.Join(dir, "files", "api", "db", "kit", "*.sql"))
		if err != nil {
			t.Fatalf("packsql: list the kit migrations of %s: %v\nTry: check the pack name", pack, err)
		}
		for _, name := range names {
			data, err := os.ReadFile(name)
			if err != nil {
				t.Fatalf("packsql: read %s: %v\nTry: check the file permissions", name, err)
			}
			base := filepath.Base(name)
			if _, dup := out[base]; dup {
				t.Fatalf("packsql: two packs have the kit migration %s\nTry: give each kit migration its own number", base)
			}
			out[base] = &fstest.MapFile{Data: data, Mode: 0o644}
		}
	}
	return out
}

// packsRoot finds the packs directory in the working directory or in a parent.
func packsRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		candidate := filepath.Join(dir, filepath.FromSlash(packsDir))
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate, nil
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no parent directory holds " + packsDir + "\nTry: run the test inside the spinup repository")
		}
		dir = parent
	}
}

// Before returns the files of fsys whose version number is lower than version.
// A test uses it to build the schema before a kit migration.
func Before(fsys fstest.MapFS, version string) fstest.MapFS {
	out := fstest.MapFS{}
	for name, file := range fsys {
		number, _, _ := strings.Cut(name, "_")
		if number < version {
			out[name] = file
		}
	}
	return out
}
