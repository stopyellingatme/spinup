package page

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/stopyellingatme/spinup/internal/gen"
	"github.com/stopyellingatme/spinup/internal/gen/registry"
	"github.com/stopyellingatme/spinup/internal/manifest"
)

func navFlags(t *testing.T, args ...string) *pflag.FlagSet {
	t.Helper()
	g, ok := registry.Lookup("page")
	if !ok {
		t.Fatal("page is not registered")
	}
	fs := pflag.NewFlagSet("page", pflag.ContinueOnError)
	g.Flags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return fs
}

func navApp(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := webLock().Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestPageNav(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		args          []string
		marker, entry string
	}{
		{"default", []string{"--nav"}, "<!-- spinup:nav -->\n", "href: '/calls', label: 'Calls'"},
		{"options", []string{"--nav", "--nav-label", "Call log", "--nav-order", "20"}, "<!-- spinup:nav label=\"Call log\" order=20 -->\n", "href: '/calls', label: 'Call log'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := navApp(t)
			out, err := plan(t.Context(), gen.Input{Root: root, Lock: webLock(), Args: []string{"calls"}, Flags: navFlags(t, tc.args...)})
			if err != nil {
				t.Fatal(err)
			}
			page, ok := out.Plan.Get("web/src/routes/calls/+page.svelte")
			if !ok || !strings.HasPrefix(string(page.Data), tc.marker) {
				t.Fatalf("page = %s", page.Data)
			}
			nav, ok := out.Plan.Get("web/src/lib/nav.gen.ts")
			if !ok || nav.Class != string(manifest.Managed) || !strings.Contains(string(nav.Data), tc.entry) {
				t.Fatalf("nav = %s", nav.Data)
			}
			if len(out.Plan.Files) != 2 {
				t.Fatalf("paths = %v", out.Plan.Paths())
			}
			if _, err := os.Stat(filepath.Join(root, "web")); !os.IsNotExist(err) {
				t.Fatalf("generator wrote files: %v", err)
			}
		})
	}
}

func TestPageNavRefusals(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"--nav-label", "Call log"}, {"--nav-order", "20"},
		{"--nav", "--nav-label", ""}, {"--nav", "--nav-label", "Call's"},
		{"--nav", "--nav-label", strings.Repeat("a", 41)},
		{"--nav", "--nav-label", "Call\nlog"},
		{"--nav", "--nav-label", `Call"log`},
		{"--nav", "--nav-order", "10000"}, {"--nav", "--nav-order", "-1"},
	} {
		_, err := plan(t.Context(), gen.Input{Root: navApp(t), Lock: webLock(), Args: []string{"calls"}, Flags: navFlags(t, args...)})
		if err == nil || !strings.Contains(err.Error(), "\nTry: ") {
			t.Fatalf("flags %v: error = %v", args, err)
		}
	}
}

func TestPageWithoutNavUnchanged(t *testing.T) {
	t.Parallel()
	out, err := plan(t.Context(), gen.Input{Root: navApp(t), Lock: webLock(), Args: []string{"calls"}, Flags: navFlags(t)})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out.Plan.Paths(), []string{"web/src/routes/calls/+page.svelte"}) {
		t.Fatalf("paths = %v", out.Plan.Paths())
	}
	file, _ := out.Plan.Get("web/src/routes/calls/+page.svelte")
	want := "<svelte:head>\n\t<title>Calls</title>\n</svelte:head>\n\n<h1 class=\"mb-2 text-2xl font-semibold\">Calls</h1>\n<p class=\"text-muted-foreground text-sm\">\n\tEdit <code>web/src/routes/calls/+page.svelte</code> to change this page.\n</p>\n"
	if string(file.Data) != want {
		t.Fatalf("page = %s", file.Data)
	}
}

func TestNavGenerator(t *testing.T) {
	t.Parallel()
	g, ok := registry.Lookup("nav")
	if !ok {
		t.Fatal("nav is not registered")
	}
	out, err := g.Run(t.Context(), gen.Input{Root: navApp(t), Lock: webLock()})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out.Plan.Paths(), []string{"web/src/lib/nav.gen.ts"}) || len(out.PostSteps) != 0 || len(out.Commands) != 0 {
		t.Fatalf("output = %+v", out)
	}
	_, err = g.Run(t.Context(), gen.Input{Lock: webLock(), Args: []string{"calls"}})
	if err == nil || !strings.Contains(err.Error(), "\nTry: ") {
		t.Fatalf("error = %v", err)
	}
	_, err = g.Run(t.Context(), gen.Input{Lock: manifest.New()})
	_, pageErr := plan(t.Context(), gen.Input{Lock: manifest.New(), Args: []string{"calls"}})
	if err == nil || err.Error() != pageErr.Error() {
		t.Fatalf("error = %v, want %v", err, pageErr)
	}
}
