package resource

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/gen"
	genrun "github.com/stopyellingatme/spinup/internal/gen/run"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/vfs"
)

func TestBuildAddsManagedNav(t *testing.T) {
	t.Parallel()
	root := webApp(t)
	pages := Part{Name: "pages", Plan: func(context.Context, Spec) (vfs.Plan, []gen.PostStep, error) {
		return vfs.Plan{Files: []vfs.File{
			{Path: "web/src/routes/todos/+page.svelte", Data: []byte("<h1 />\n"), Class: string(manifest.Scaffold)},
			{Path: "web/src/routes/todos/form.ts", Data: []byte("export {};\n"), Class: string(manifest.Scaffold)},
		}}, nil, nil
	}}
	out, err := build(context.Background(), gen.Input{Root: root, Args: []string{"todo", "title:string"}, Flags: flagSet(t)}, []Part{pages})
	if err != nil {
		t.Fatal(err)
	}
	file, ok := out.Plan.Get(navPath)
	if !ok || file.Class != string(manifest.Managed) {
		t.Fatalf("navigation file = %#v, present = %v", file, ok)
	}
	if !strings.Contains(string(file.Data), "href: '/todos'") {
		t.Fatalf("navigation = %s", file.Data)
	}
}

func TestNavIsGeneratorOwnedAfterEdit(t *testing.T) {
	t.Parallel()
	root := webApp(t)
	lock, err := manifest.Load(filepath.Join(root, "spinup.lock"))
	if err != nil {
		t.Fatal(err)
	}
	initial, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(navPath)))
	if err != nil {
		t.Fatal(err)
	}
	lock.Files[navPath] = manifest.FileEntry{Class: manifest.Managed, Template: "web/files/web/src/lib/nav.gen.ts", Hash: manifest.Hash(initial), Mode: "0644"}
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	write(t, root, map[string]string{
		"web/src/routes/todos/+page.svelte": "<h1 />\n",
		"web/src/routes/todos/form.ts":      "export {};\n",
	})
	g := gen.Generator{Name: "resource", Run: func(context.Context, gen.Input) (*gen.Output, error) {
		plan, err := PlanNav(root, vfs.Plan{}, nil)
		return &gen.Output{Plan: plan}, err
	}}
	if _, err := genrun.Run(context.Background(), g, nil, nil, genrun.Options{Root: root}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(navPath)), []byte("user change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := genrun.Run(context.Background(), g, nil, nil, genrun.Options{Root: root}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(navPath)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "user change") {
		t.Fatalf("navigation was not rebuilt: %s", data)
	}
	lock, err = manifest.Load(filepath.Join(root, "spinup.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if lock.Files[navPath].Template != "gen/resource" {
		t.Fatalf("template = %q, want gen/resource", lock.Files[navPath].Template)
	}
}

func TestParseNavMarker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text, label string
		order             int
		present, invalid  bool
	}{
		{name: "bare", text: "<!-- spinup:nav -->", order: 100, present: true},
		{name: "label", text: `<!-- spinup:nav label="Call log" -->`, label: "Call log", order: 100, present: true},
		{name: "order", text: "<!-- spinup:nav order=20 -->", order: 20, present: true},
		{name: "both", text: `<!-- spinup:nav label="Call log" order=20 -->`, label: "Call log", order: 20, present: true},
		{name: "reverse", text: `<!-- spinup:nav order=20 label="Call log" -->`, label: "Call log", order: 20, present: true},
		{name: "spaces", text: " \t<!--  spinup:nav  label = \"Call log\"  order = 20  --> \t", label: "Call log", order: 20, present: true},
		{name: "zero", text: "<!-- spinup:nav order=0 -->", present: true},
		{name: "maximum", text: `<!-- spinup:nav label="` + strings.Repeat("é", 40) + `" order=9999 -->`, label: strings.Repeat("é", 40), order: 9999, present: true},
		{name: "inline", text: "<div><!-- spinup:nav --></div>"},
		{name: "prefix", text: "text <!-- spinup:nav -->"},
		{name: "suffix", text: "<!-- spinup:nav --> text"},
		{name: "unknown", text: "<!-- spinup:nav icon=box -->", invalid: true},
		{name: "long label", text: `<!-- spinup:nav label="` + strings.Repeat("a", 41) + `" -->`, invalid: true},
		{name: "apostrophe", text: `<!-- spinup:nav label="Call's" -->`, invalid: true},
		{name: "empty label", text: `<!-- spinup:nav label="" -->`, invalid: true},
		{name: "double quote", text: `<!-- spinup:nav label="Call"log" -->`, invalid: true},
		{name: "line break", text: "<!-- spinup:nav label=\"Call\nlog\" -->", invalid: true},
		{name: "missing end", text: "<!-- spinup:nav order=20", invalid: true},
		{name: "slash", text: `<!-- spinup:nav label="Call\log" -->`, invalid: true},
		{name: "angle", text: `<!-- spinup:nav label="<Call>" -->`, invalid: true},
		{name: "large order", text: "<!-- spinup:nav order=10000 -->", invalid: true},
		{name: "negative order", text: "<!-- spinup:nav order=-1 -->", invalid: true},
		{name: "text order", text: "<!-- spinup:nav order=first -->", invalid: true},
		{name: "duplicate key", text: "<!-- spinup:nav order=1 order=2 -->", invalid: true},
		{name: "two markers", text: "<!-- spinup:nav -->\n<!-- spinup:nav -->", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const path = "web/src/routes/calls/+page.svelte"
			marker, err := parseNavMarker(path, []byte("<h1 />\n"+tc.text+"\n"))
			if tc.invalid {
				line := ":2:"
				if tc.name == "two markers" {
					line = ":3:"
				}
				if err == nil || !strings.Contains(err.Error(), path+line) || !strings.Contains(err.Error(), "\nTry: ") {
					t.Fatalf("marker error = %v, want file, line, and Try", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (marker != nil) != tc.present {
				t.Fatalf("marker = %+v", marker)
			}
			if marker != nil && (marker.label != tc.label || marker.order != tc.order) {
				t.Fatalf("marker = %+v", marker)
			}
		})
	}
}

func TestPlanNavMarkedPages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, pageMarker, resourceMarker, want string }{
		{"href order", "<!-- spinup:nav -->", "", "\t{ href: '/apples', label: 'Apples' },\n\t{ href: '/calls', label: 'Calls' },\n"},
		{"page order", "<!-- spinup:nav order=20 -->", "", "\t{ href: '/calls', label: 'Calls' },\n\t{ href: '/apples', label: 'Apples' },\n"},
		{"resource override", "<!-- spinup:nav order=20 -->", `<!-- spinup:nav label="Fruit" order=10 -->`, "\t{ href: '/apples', label: 'Fruit' },\n\t{ href: '/calls', label: 'Calls' },\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := webApp(t)
			write(t, root, map[string]string{
				"web/src/routes/apples/+page.svelte": tc.resourceMarker + "\n<h1 />\n",
				"web/src/routes/apples/form.ts":      "export {};\n",
				"web/src/routes/calls/+page.svelte":  tc.pageMarker + "\n<h1 />\n",
			})
			got, err := PlanNav(root, vfs.Plan{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			file, _ := got.Get(navPath)
			home := "/apples"
			if tc.name == "page order" {
				home = "/calls"
			}
			want := "// Code generated by spinup. DO NOT EDIT.\nexport type NavItem = { href: string; label: string };\nexport const nav: NavItem[] = [\n" + tc.want + "];\nexport const home: string = '" + home + "';\n"
			if string(file.Data) != want {
				t.Fatalf("navigation =\n%s\nwant:\n%s", file.Data, want)
			}
		})
	}
}

func TestPlanNavNestedAndPlannedPages(t *testing.T) {
	t.Parallel()
	root := webApp(t)
	write(t, root, map[string]string{
		"web/src/routes/reports/monthly/+page.svelte": "<!-- spinup:nav -->\n",
		"web/src/routes/(app)/inbox/+page.svelte":     "<!-- spinup:nav -->\n",
		"web/src/routes/removed/+page.svelte":         "<!-- spinup:nav -->\n",
		"web/src/routes/deleted/+page.svelte":         "<!-- spinup:nav -->\n",
		"web/src/routes/replaced/+page.svelte":        "<!-- spinup:nav -->\n",
	})
	p := vfs.Plan{Files: []vfs.File{
		{Path: "web/src/routes/calls/+page.svelte", Data: []byte("<!-- spinup:nav -->\n")},
		{Path: "web/src/routes/deleted/+page.svelte", Delete: true},
		{Path: "web/src/routes/replaced/+page.svelte", Data: []byte("<h1 />\n")},
	}}
	got, err := PlanNav(root, p, []string{"web/src/routes/removed/+page.svelte"})
	if err != nil {
		t.Fatal(err)
	}
	file, _ := got.Get(navPath)
	want := "// Code generated by spinup. DO NOT EDIT.\nexport type NavItem = { href: string; label: string };\nexport const nav: NavItem[] = [\n\t{ href: '/calls', label: 'Calls' },\n\t{ href: '/inbox', label: 'Inbox' },\n\t{ href: '/reports/monthly', label: 'Monthly' },\n];\nexport const home: string = '/calls';\n"
	if string(file.Data) != want {
		t.Fatalf("navigation =\n%s\nwant:\n%s", file.Data, want)
	}
}

func TestPlanNavRefusesInvalidRoutes(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"", "calls/[id]", "calls/item-[id]", "admin", "admin/reports", "(app)/admin/reports", "(app)"} {
		t.Run(route, func(t *testing.T) {
			root := webApp(t)
			path := "web/src/routes/"
			if route != "" {
				path += route + "/"
			}
			path += "+page.svelte"
			write(t, root, map[string]string{path: "<!-- spinup:nav -->\n"})
			_, err := PlanNav(root, vfs.Plan{}, nil)
			if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "\nTry: ") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestPlanNavRefusesDuplicateHref(t *testing.T) {
	t.Parallel()
	for _, resource := range []bool{false, true} {
		root := webApp(t)
		marker := "<!-- spinup:nav -->\n"
		files := map[string]string{
			"web/src/routes/inbox/+page.svelte":       marker,
			"web/src/routes/(app)/inbox/+page.svelte": marker,
		}
		if resource {
			files["web/src/routes/inbox/+page.svelte"] = "<h1 />\n"
			files["web/src/routes/inbox/form.ts"] = "export {};\n"
		}
		write(t, root, files)
		_, err := PlanNav(root, vfs.Plan{}, nil)
		if err == nil || !strings.Contains(err.Error(), "/inbox") || !strings.Contains(err.Error(), "\nTry: ") {
			t.Fatalf("error = %v", err)
		}
	}
}
