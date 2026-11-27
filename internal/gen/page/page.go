// Package page is the `spinup g page <route>` generator. It writes
// web/src/routes/<route>/+page.svelte, and with --server also +page.server.ts
// with a load function. The app needs the web pack. In an app with the auth
// module, the load function requires a signed-in user (ADR 0015 §5).
package page

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/pflag"

	"github.com/stopyellingatme/spinup/internal/gen"
	"github.com/stopyellingatme/spinup/internal/gen/registry"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/vfs"
	"github.com/stopyellingatme/spinup/internal/webtool"
)

func init() {
	registry.Register(gen.Generator{
		Name:  "page",
		Short: "Generate a SvelteKit page in web/src/routes",
		Example: `  # Add a page at /about
  spinup g page about

  # Add a page with a server load function, for admins only
  spinup g page admin/reports --server --role admin`,
		Usage: "<route>",
		Flags: func(fs *pflag.FlagSet) {
			fs.Bool("server", false, "also write +page.server.ts (node) or +page.ts (embed) with a load function")
			fs.String("role", "", "comma-separated roles that can use the server page")
		},
		Run: plan,
	})
}

var (
	staticSegment = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	paramSegment  = regexp.MustCompile(`^\[[a-zA-Z_][a-zA-Z0-9_]*\]$`)
	groupSegment  = regexp.MustCompile(`^\([a-z0-9]+(-[a-z0-9]+)*\)$`)
)

// ParseRoute validates a route such as "about", "settings/profile", or
// "posts/[slug]", and returns its segments. A segment is lower-case kebab
// case, a parameter such as [id], or a group such as (marketing). Leading and
// trailing slashes are ignored. Routes under /api belong to the Go API.
func ParseRoute(route string) ([]string, error) {
	trimmed := strings.Trim(route, "/")
	if trimmed == "" {
		return nil, fmt.Errorf("route %q is empty: the home page is web/src/routes/+page.svelte\nTry: spinup g page about", route)
	}
	segments := strings.Split(trimmed, "/")
	for _, s := range segments {
		if !staticSegment.MatchString(s) && !paramSegment.MatchString(s) && !groupSegment.MatchString(s) {
			return nil, fmt.Errorf("route %q has the invalid segment %q: use lower-case letters, digits, and hyphens, a parameter such as [id], or a group such as (app)\nTry: spinup g page settings/profile", route, s)
		}
	}
	first := segments[0]
	for _, s := range segments {
		if !groupSegment.MatchString(s) {
			first = s
			break
		}
	}
	if first == "api" {
		return nil, fmt.Errorf("route %q is under /api, which goes to the Go API\nTry: choose another route, or add an API operation in api/openapi/", route)
	}
	return segments, nil
}

// title returns the page title: the last plain segment in words, with an
// upper-case first letter.
func title(segments []string) string {
	for i := len(segments) - 1; i >= 0; i-- {
		if staticSegment.MatchString(segments[i]) {
			words := strings.ReplaceAll(segments[i], "-", " ")
			return strings.ToUpper(words[:1]) + words[1:]
		}
	}
	return "Page"
}

func plan(_ context.Context, in gen.Input) (*gen.Output, error) {
	if len(in.Args) != 1 {
		return nil, fmt.Errorf("expected one route\nTry: spinup g page <route> (for example: spinup g page settings/profile)")
	}
	if in.Lock == nil || !slices.Contains(in.Lock.Packs, "web") {
		return nil, fmt.Errorf("the app has no web pack, so it has no web/src/routes\nTry: generate pages in an app made without --api-only")
	}
	segments, err := ParseRoute(in.Args[0])
	if err != nil {
		return nil, err
	}
	server := false
	roleValue := ""
	roleSet := false
	if in.Flags != nil {
		server, _ = in.Flags.GetBool("server")
		roleValue, _ = in.Flags.GetString("role")
		roleSet = in.Flags.Changed("role")
	}
	roles, err := pageRoles(in.Root, roleValue, roleSet)
	if err != nil {
		return nil, err
	}
	embed := in.Lock.Answers["frontend_mode"] == "embed"
	if len(roles) > 0 && !server {
		if embed {
			return nil, fmt.Errorf("cannot generate a role-guarded page without a load function\nTry: add --server")
		}
		return nil, fmt.Errorf("cannot generate a role-guarded page without --server, because only a server load can guard a page\nTry: add --server")
	}
	if len(roles) > 0 && !slices.Contains(in.Lock.Packs, "auth") {
		return nil, fmt.Errorf("cannot generate a role-guarded page because the auth module is missing\nTry: spinup module add auth")
	}
	header, err := hasPageHeader(in.Root)
	if err != nil {
		return nil, err
	}
	dir := "web/src/routes/" + strings.Join(segments, "/")
	name := title(segments)
	files := []vfs.File{{Path: dir + "/+page.svelte", Data: pageSvelte(dir, name, server, header, embed), Class: string(manifest.Scaffold)}}
	if server {
		auth := slices.Contains(in.Lock.Packs, "auth")
		if embed {
			files = append(files, vfs.File{Path: dir + "/+page.ts", Data: pageLoadTS(name, auth, roles), Class: string(manifest.Scaffold)})
		} else {
			files = append(files, vfs.File{Path: dir + "/+page.server.ts", Data: pageServerTS(name, auth, roles), Class: string(manifest.Scaffold)})
		}
	}
	var p vfs.Plan
	for _, f := range files {
		if err := p.Add(f); err != nil {
			return nil, err
		}
	}
	return &gen.Output{Plan: p, Next: []string{"cd web && " + webtool.FromLock(in.Lock).Run("check").String()}}, nil
}

// pageHeaderPath is the page header component of the web pack. Apps made
// before M12 lack it, and their pages use a plain heading.
const pageHeaderPath = "web/src/lib/components/app/page-header.svelte"

func hasPageHeader(root string) (bool, error) {
	_, err := os.Stat(filepath.Join(root, filepath.FromSlash(pageHeaderPath)))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check %s: %w\nTry: check the file permissions", pageHeaderPath, err)
	}
	return true, nil
}

// pageSvelte returns the page. With a page header component, the page uses
// it. Otherwise the page has a plain heading.
func pageSvelte(dir, name string, server, header, embed bool) []byte {
	var b strings.Builder
	edit := "<code>" + dir + "/+page.svelte</code>"
	heading := name
	if server {
		if embed {
			edit += " and <code>+page.ts</code>"
		} else {
			edit += " and <code>+page.server.ts</code>"
		}
		heading = "{data.title}"
	}
	if server || header {
		b.WriteString("<script lang=\"ts\">\n")
		if header {
			b.WriteString("\timport PageHeader from '#lib/components/app/page-header.svelte';\n")
		}
		if server {
			b.WriteString("\timport type { PageProps } from './$types';\n\n\tlet { data }: PageProps = $props();\n")
		}
		b.WriteString("</script>\n\n")
	}
	fmt.Fprintf(&b, "<svelte:head>\n\t<title>%s</title>\n</svelte:head>\n\n", name)
	switch {
	case header && server:
		b.WriteString("<PageHeader title={data.title} />\n")
	case header:
		fmt.Fprintf(&b, "<PageHeader title=\"%s\" />\n", name)
	default:
		fmt.Fprintf(&b, "<h1 class=\"mb-2 text-2xl font-semibold\">%s</h1>\n", heading)
	}
	fmt.Fprintf(&b, "<p class=\"text-muted-foreground text-sm\">\n\tEdit %s to change this page.\n</p>\n", edit)
	return []byte(b.String())
}

func pageServerTS(name string, auth bool, roles []string) []byte {
	imports, args, guard := "", "", ""
	if len(roles) > 0 {
		imports = "import { requireRole } from '#lib/server/auth.js';\n"
		args = "{ locals, url }"
		quoted := make([]string, 0, len(roles))
		for _, role := range roles {
			quoted = append(quoted, fmt.Sprintf("'%s'", role))
		}
		guard = "\trequireRole(locals, url, " + strings.Join(quoted, ", ") + ");\n"
	} else if auth {
		imports = "import { requireUser } from '#lib/server/auth.js';\n"
		args = "{ locals, url }"
		guard = "\trequireUser(locals, url);\n"
	}
	return []byte(imports + `import type { PageServerLoad } from './$types';

// load runs on the server for each request of this page. To read from the Go API, use the
// typed client with the fetch of the load function:
//
//     const { data } = await api.GET('/api/...', { fetch, baseUrl: __PUBLIC_ORIGIN__ });
export const load: PageServerLoad = (` + args + `) => {
` + guard + `	return { title: '` + name + `' };
};
`)
}

func pageLoadTS(name string, auth bool, roles []string) []byte {
	imports, args, guard := "", "", ""
	if len(roles) > 0 || auth {
		guardName := "requireUser"
		guardArgs := "user, url"
		if len(roles) > 0 {
			guardName = "requireRole"
			for _, role := range roles {
				guardArgs += ", '" + role + "'"
			}
		}
		imports = "import { " + guardName + " } from '#lib/auth.js';\n"
		args = "async ({ parent, url })"
		guard = "\tconst { user } = await parent();\n\t" + guardName + "(" + guardArgs + ");\n"
	} else {
		args = "()"
	}
	return []byte(imports + "import type { PageLoad } from './$types';\n\nexport const load: PageLoad = " + args + " => {\n" + guard + "\treturn { title: '" + name + "' };\n};\n")
}

func pageRoles(root, value string, set bool) ([]string, error) {
	if !set {
		return nil, nil
	}
	config, err := project.Load(root)
	if errors.Is(err, os.ErrNotExist) {
		config = &project.Config{}
	} else if err != nil {
		return nil, fmt.Errorf("load %s: %w\nTry: fix %s", project.ConfigFile, err, project.ConfigFile)
	}
	declared := config.AuthRoles()
	if err := declared.Validate(); err != nil {
		return nil, err
	}
	var roles []string
	for _, role := range strings.Split(value, ",") {
		role = strings.TrimSpace(role)
		if role == "" {
			continue
		}
		if !slices.Contains(declared.Names, role) {
			return nil, fmt.Errorf("cannot generate a role-guarded page because role %q is not declared\nTry: use one of: %s, or add the role to [auth] and run spinup g roles", role, strings.Join(declared.Names, ", "))
		}
		roles = append(roles, role)
	}
	if len(roles) == 0 {
		return nil, fmt.Errorf("cannot generate a role-guarded page because the --role list is empty\nTry: pass --role manager")
	}
	return roles, nil
}
