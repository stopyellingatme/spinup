package tenancy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeList(t *testing.T, data string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ListPath), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestReadMissing(t *testing.T) {
	t.Parallel()
	list, found, err := Read(t.TempDir())
	if err != nil || found {
		t.Fatalf("Read = %+v, %v, %v, want no file and no error", list, found, err)
	}
}

func TestReadRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, data, want string }{
		{"unknown key", "schema = 1\nconfirmed = true\nowner = \"x\"\n", "owner"},
		{"unknown table key", "schema = 1\n\n[[tables]]\nname = \"notes\"\nscope = \"tenant\"\ncolor = \"red\"\n", "color"},
		{"unknown scope", "schema = 1\n\n[[tables]]\nname = \"notes\"\nscope = \"global\"\n", `scope "global"`},
		{"schema 2", "schema = 2\n", "schema 2"},
		{"no schema", "confirmed = true\n", "schema 0"},
		{"shared without reason", "schema = 1\n\n[[tables]]\nname = \"plans\"\nscope = \"shared\"\n", "reason"},
		{"manual without reason", "schema = 1\n\n[[tables]]\nname = \"plans\"\nscope = \"manual\"\n", "reason"},
		{"no name", "schema = 1\n\n[[tables]]\nscope = \"tenant\"\n", "name"},
		{"duplicate name", "schema = 1\n\n[[tables]]\nname = \"notes\"\nscope = \"tenant\"\n\n[[tables]]\nname = \"notes\"\nscope = \"tenant\"\n", "two entries"},
		{"not TOML", "schema = \n", ListPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, found, err := Read(writeList(t, tc.data))
			if err == nil {
				t.Fatal("Read accepted the file")
			}
			if !found {
				t.Error("found = false for a file that exists")
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.want) {
				t.Errorf("error %q does not name %q", msg, tc.want)
			}
			lines := strings.Split(strings.TrimSpace(msg), "\n")
			if !strings.HasPrefix(lines[len(lines)-1], "Try: ") {
				t.Errorf("error does not end with a Try: line:\n%s", msg)
			}
		})
	}
}

const adrExample = `# The tables of this app and their tenant scope (ADR 0043).
# ` + "`spinup g resource`" + ` adds an entry. Edit ` + "`scope`" + ` and ` + "`reason`" + ` by hand for a handwritten table.
schema = 1
confirmed = true

[[tables]]
name = "notes"
scope = "tenant"
generated = true

[[tables]]
name = "plans"
scope = "shared"
reason = "generated with --shared"
generated = true
`

func TestMarshal(t *testing.T) {
	t.Parallel()
	list := List{Schema: 1, Confirmed: true, Tables: []Table{
		{Name: "plans", Scope: ScopeShared, Reason: "generated with --shared", Generated: true},
		{Name: "notes", Scope: ScopeTenant, Generated: true},
	}}
	if got := string(list.Marshal()); got != adrExample {
		t.Fatalf("Marshal:\n%s\nwant:\n%s", got, adrExample)
	}
	// Marshal does not sort the list of the caller.
	if list.Tables[0].Name != "plans" {
		t.Error("Marshal changed the order of the caller's tables")
	}
}

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	list := List{Schema: 1, Tables: []Table{
		{Name: "imports", Scope: ScopeManual, Reason: "a \"quoted\" reason \\ with a backslash"},
		{Name: "notes", Scope: ScopeTenant, Generated: true},
	}}
	data := list.Marshal()
	root := writeList(t, string(data))
	read, found, err := Read(root)
	if err != nil || !found {
		t.Fatalf("Read = %v, %v", found, err)
	}
	if got := read.Marshal(); string(got) != string(data) {
		t.Fatalf("round trip:\n%s\nwant:\n%s", got, data)
	}
	if read.Confirmed {
		t.Error("confirmed = true, want false")
	}
	example, found, err := Read(writeList(t, adrExample))
	if err != nil || !found {
		t.Fatalf("Read the ADR example = %v, %v", found, err)
	}
	if got := string(example.Marshal()); got != adrExample {
		t.Fatalf("round trip of the ADR example:\n%s", got)
	}
}

func TestPutFind(t *testing.T) {
	t.Parallel()
	var list List
	if _, ok := list.Find("notes"); ok {
		t.Fatal("Find found a table in an empty list")
	}
	list.Put(Table{Name: "notes", Scope: ScopeTenant, Generated: true})
	list.Put(Table{Name: "plans", Scope: ScopeShared, Reason: "generated with --shared", Generated: true})
	list.Put(Table{Name: "notes", Scope: ScopeManual, Reason: "the owner moves it by hand"})
	if len(list.Tables) != 2 {
		t.Fatalf("tables = %+v, want two entries", list.Tables)
	}
	got, ok := list.Find("notes")
	if !ok || got.Scope != ScopeManual || got.Reason != "the owner moves it by hand" || got.Generated {
		t.Fatalf("Find(notes) = %+v, %v", got, ok)
	}
	if !list.Remove("notes") || list.Remove("notes") {
		t.Fatal("Remove must remove the entry one time")
	}
	if _, ok := list.Find("notes"); ok {
		t.Fatal("Find found a removed entry")
	}
	if _, ok := list.Find("plans"); !ok {
		t.Fatal("Remove removed another entry")
	}
}
