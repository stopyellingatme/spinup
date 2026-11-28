package migrate

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/gen/resource/validation"
	"github.com/stopyellingatme/spinup/internal/manifest"
)

// todosRequiresHead and todosRequiresTail hold TestTodosRequiresFields as the generator of
// 0.1.0-alpha.435 wrote it (the app todo, api/internal/handlers/todos_test.go).
const todosRequiresHead = `package handlers_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/app"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/todo/api/internal/routes"
)

func TestTodosRequiresFields(t *testing.T) {
	t.Parallel()
	handler := app.New(app.WithRoutes(func(mux *http.ServeMux) {
		routes.Register(mux, routes.Deps{})
	})).Handler()
	handler = authtest.As(handler, 1)
	tests := []struct {
		name, body string
		want       []httpx.FieldError
	}{
		{"missing all", "{}", []httpx.FieldError{
			{Field: "done", Message: "is required"},
			{Field: "title", Message: "is required"},
		}},
`

const todosBodyNull = `		{"body null", "null", []httpx.FieldError{
			{Field: "done", Message: "is required"},
			{Field: "title", Message: "is required"},
		}},
`

const todosRequiresTail = `		{"missing done", "{\"title\": \"title 1\", \"due\": \"2026-01-02\"}", []httpx.FieldError{
			{Field: "done", Message: "is required"},
		}},
		{"null done", "{\"title\": \"title 1\", \"done\": null, \"due\": \"2026-01-02\"}", []httpx.FieldError{
			{Field: "done", Message: "is required"},
		}},
		{"missing title", "{\"done\": true, \"due\": \"2026-01-02\"}", []httpx.FieldError{
			{Field: "title", Message: "is required"},
		}},
		{"null title", "{\"title\": null, \"done\": true, \"due\": \"2026-01-02\"}", []httpx.FieldError{
			{Field: "title", Message: "is required"},
		}},
	}
	for _, method := range []string{http.MethodPost, http.MethodPut} {
		for _, tc := range tests {
			t.Run(method+tc.name, func(t *testing.T) {
				t.Parallel()
				path := "/api/todos"
				if method == http.MethodPut {
					path += "/1"
				}
				rec := testkit.Do(t, handler, method, path, strings.NewReader(tc.body))
				if rec.Code != http.StatusUnprocessableEntity {
					t.Fatalf("status %d, want 422: %s", rec.Code, rec.Body)
				}
				problem := testkit.DecodeJSON[httpx.Problem](t, rec)
				if !reflect.DeepEqual(problem.Errors, tc.want) {
					t.Fatalf("errors %+v, want %+v", problem.Errors, tc.want)
				}
			})
		}
	}
}
`

// notesRequires is a second resource with one required field.
const notesRequires = `
func TestNotesRequiresFields(t *testing.T) {
	tests := []struct {
		name, body string
		want       []httpx.FieldError
	}{
		{"missing all", "{}", []httpx.FieldError{
			{Field: "body", Message: "is required"},
		}},
		{"body null", "null", []httpx.FieldError{
			{Field: "body", Message: "is required"},
		}},
	}
	_ = tests
}
`

const notesFixed = `
func TestNotesRequiresFields(t *testing.T) {
	tests := []struct {
		name, body string
		want       []httpx.FieldError
	}{
		{"missing all", "{}", []httpx.FieldError{
			{Field: "body", Message: "is required"},
		}},
	}
	_ = tests
}
`

// currentRejects is the form of today: the null body case is in the status table.
const currentRejects = `package handlers_test

import "net/http"

func TestTodosRejectsBadInput(t *testing.T) {
	tests := []struct {
		name, method, path, body string
		status                   int
	}{
		{"not JSON", http.MethodPost, "/api/todos", ` + "`{`" + `, http.StatusBadRequest},
		{"body null", http.MethodPost, "/api/todos", ` + "`null`" + `, http.StatusUnprocessableEntity},
	}
	_ = tests
}
`

func writeBodyNullTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for path, data := range files {
		target := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func readBodyNullFile(t *testing.T, root, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestValidationKnownFieldsFixesBodyNullCase(t *testing.T) {
	t.Parallel()
	const todos = "api/internal/handlers/todos_test.go"
	old := todosRequiresHead + todosBodyNull + todosRequiresTail
	root := writeBodyNullTree(t, map[string]string{validation.Path: validation.LegacySource, todos: old})
	var out bytes.Buffer
	m := validationKnownFields(&out)
	c := &Ctx{Root: root}
	changes, err := m.Plan(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 2 || changes[0].Path != validation.Path || changes[1].Path != todos || changes[1].Desc != bodyNullDesc {
		t.Fatalf("plan = %+v", changes)
	}
	if got := readBodyNullFile(t, root, todos); got != old {
		t.Fatal("Plan changed the test file")
	}
	for run := range 2 {
		if err := m.Apply(c); err != nil {
			t.Fatalf("run %d: %v", run+1, err)
		}
		if got, want := readBodyNullFile(t, root, todos), todosRequiresHead+todosRequiresTail; got != want {
			t.Fatalf("run %d: test file =\n%s\nwant\n%s", run+1, got, want)
		}
	}
	// The second run changes nothing and prints nothing.
	if want := "Migration 0002_validation_known_fields: " + todos + ": remove the stale body null case\n"; out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
	if changes, err := m.Plan(c); err != nil || len(changes) != 0 {
		t.Fatalf("plan after apply = %+v, error = %v", changes, err)
	}
}

func TestValidationKnownFieldsBodyNullFiles(t *testing.T) {
	t.Parallel()
	two := todosRequiresHead + todosBodyNull + todosRequiresTail + notesRequires
	twoFixed := todosRequiresHead + todosRequiresTail + notesFixed
	// A user edit of the case: a comment, nil errors, another message, another table.
	one := todosRequiresHead + todosBodyNull + todosRequiresTail
	edited := []string{
		strings.Replace(one, `{"body null", "null", []httpx.FieldError{`+"\n\t\t\t{Field: \"done\"", `{"body null", "null", []httpx.FieldError{ // kept`+"\n\t\t\t{Field: \"done\"", 1),
		strings.Replace(one, todosBodyNull, "\t\t{\"body null\", \"null\", nil},\n", 1),
		strings.Replace(one, todosBodyNull, strings.Replace(todosBodyNull, `Message: "is required"}`, `Message: "must be set"}`, 1), 1),
		strings.Replace(one, "TestTodosRequiresFields", "TestTodosCustom", 1),
	}
	root := writeBodyNullTree(t, map[string]string{
		validation.Path:                         validation.Source,
		"api/internal/handlers/b_test.go":       two,
		"api/internal/handlers/a_test.go":       two,
		"api/internal/handlers/current_test.go": currentRejects,
		"api/internal/handlers/edit1_test.go":   edited[0],
		"api/internal/handlers/edit2_test.go":   edited[1],
		"api/internal/handlers/edit3_test.go":   edited[2],
		"api/internal/handlers/edit4_test.go":   edited[3],
		"api/internal/handlers/broken_test.go":  "package handlers_test\n\nfunc {\n" + todosBodyNull,
		"api/internal/handlers/notes.go":        "package handlers\n" + notesRequires,
	})
	var out bytes.Buffer
	m := validationKnownFields(&out)
	c := &Ctx{Root: root}
	changes, err := m.Plan(c)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, change := range changes {
		paths = append(paths, change.Path)
	}
	if got := strings.Join(paths, " "); got != "api/internal/handlers/a_test.go api/internal/handlers/b_test.go" {
		t.Fatalf("plan paths = %s", got)
	}
	if err := m.Apply(c); err != nil {
		t.Fatal(err)
	}
	want := "Migration 0002_validation_known_fields: api/internal/handlers/a_test.go: remove the stale body null case\n" +
		"Migration 0002_validation_known_fields: api/internal/handlers/b_test.go: remove the stale body null case\n"
	if out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
	for path, content := range map[string]string{
		"api/internal/handlers/a_test.go":       twoFixed,
		"api/internal/handlers/b_test.go":       twoFixed,
		"api/internal/handlers/current_test.go": currentRejects,
		"api/internal/handlers/edit1_test.go":   edited[0],
		"api/internal/handlers/edit2_test.go":   edited[1],
		"api/internal/handlers/edit3_test.go":   edited[2],
		"api/internal/handlers/edit4_test.go":   edited[3],
		"api/internal/handlers/notes.go":        "package handlers\n" + notesRequires,
		"api/internal/handlers/broken_test.go":  "package handlers_test\n\nfunc {\n" + todosBodyNull,
		validation.Path:                         validation.Source,
	} {
		if got := readBodyNullFile(t, root, path); got != content {
			t.Errorf("%s =\n%s\nwant\n%s", path, got, content)
		}
	}
}

func TestValidationKnownFieldsBodyNullNeedsValidation(t *testing.T) {
	t.Parallel()
	// With no validation.go, the null body still gets the field errors. Keep the case.
	const todos = "api/internal/handlers/todos_test.go"
	old := todosRequiresHead + todosBodyNull + todosRequiresTail
	root := writeBodyNullTree(t, map[string]string{todos: old})
	m := validationKnownFields(&bytes.Buffer{})
	c := &Ctx{Root: root}
	if changes, err := m.Plan(c); err != nil || len(changes) != 0 {
		t.Fatalf("plan = %+v, error = %v", changes, err)
	}
	if err := m.Apply(c); err != nil {
		t.Fatal(err)
	}
	if got := readBodyNullFile(t, root, todos); got != old {
		t.Fatal("Apply changed the test file")
	}
}

// TestValidationKnownFieldsBodyNullLockHash checks that the rewrite of a pristine generated
// test keeps the file pristine in the lock, so spinup destroy still deletes it with its
// handler. An edited entry, a missing entry, and a nil lock stay as they are.
func TestValidationKnownFieldsBodyNullLockHash(t *testing.T) {
	t.Parallel()
	const (
		pristine = "api/internal/handlers/todos_test.go"
		edited   = "api/internal/handlers/notes_test.go"
		untagged = "api/internal/handlers/other_test.go"
	)
	old := todosRequiresHead + todosBodyNull + todosRequiresTail
	fixed := todosRequiresHead + todosRequiresTail
	files := map[string]string{validation.Path: validation.Source, pristine: old, edited: old, untagged: old}
	t.Run("lock", func(t *testing.T) {
		t.Parallel()
		root := writeBodyNullTree(t, files)
		lock := manifest.New()
		lock.Files[pristine] = manifest.FileEntry{Class: manifest.Managed, Template: "gen/resource", Hash: manifest.Hash([]byte(old)), Mode: "0644"}
		editedEntry := manifest.FileEntry{Class: manifest.Managed, Template: "gen/resource", Hash: manifest.Hash([]byte("package handlers_test\n")), Mode: "0644"}
		lock.Files[edited] = editedEntry
		c := &Ctx{Root: root, Lock: lock}
		m := validationKnownFields(&bytes.Buffer{})
		if _, err := m.Plan(c); err != nil {
			t.Fatal(err)
		}
		if got := lock.Files[pristine].Hash; got != manifest.Hash([]byte(old)) {
			t.Fatalf("Plan changed the lock hash to %s", got)
		}
		want := manifest.FileEntry{Class: manifest.Managed, Template: "gen/resource", Hash: manifest.Hash([]byte(fixed)), Mode: "0644"}
		for run := range 2 {
			if err := m.Apply(c); err != nil {
				t.Fatalf("run %d: %v", run+1, err)
			}
			if got := lock.Files[pristine]; got != want {
				t.Fatalf("run %d: pristine entry = %+v, want %+v", run+1, got, want)
			}
			if got := lock.Files[edited]; got != editedEntry {
				t.Fatalf("run %d: edited entry = %+v, want %+v", run+1, got, editedEntry)
			}
			if _, ok := lock.Files[untagged]; ok || len(lock.Files) != 2 {
				t.Fatalf("run %d: lock files = %+v, want two entries", run+1, lock.Files)
			}
			for _, path := range []string{pristine, edited, untagged} {
				if got := readBodyNullFile(t, root, path); got != fixed {
					t.Fatalf("run %d: %s =\n%s\nwant\n%s", run+1, path, got, fixed)
				}
			}
		}
		// The saved lock holds the new hash, and the hash matches the bytes on disk.
		lockPath := filepath.Join(root, "spinup.lock")
		if err := lock.Save(lockPath); err != nil {
			t.Fatal(err)
		}
		saved, err := manifest.Load(lockPath)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(pristine)))
		if err != nil {
			t.Fatal(err)
		}
		if saved.Files[pristine].Hash != manifest.Hash(data) {
			t.Fatalf("saved hash %s does not match the file hash %s", saved.Files[pristine].Hash, manifest.Hash(data))
		}
	})
	t.Run("nil lock", func(t *testing.T) {
		t.Parallel()
		root := writeBodyNullTree(t, files)
		c := &Ctx{Root: root}
		if err := validationKnownFields(&bytes.Buffer{}).Apply(c); err != nil {
			t.Fatal(err)
		}
		if got := readBodyNullFile(t, root, pristine); got != fixed {
			t.Fatalf("%s =\n%s\nwant\n%s", pristine, got, fixed)
		}
	})
	t.Run("empty lock", func(t *testing.T) {
		t.Parallel()
		root := writeBodyNullTree(t, files)
		lock := &manifest.Lock{}
		if err := validationKnownFields(&bytes.Buffer{}).Apply(&Ctx{Root: root, Lock: lock}); err != nil {
			t.Fatal(err)
		}
		if lock.Files != nil {
			t.Fatalf("lock files = %+v, want nil", lock.Files)
		}
	})
}
