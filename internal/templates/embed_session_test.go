package templates_test

import (
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

// plainEmbedLayoutTS is the root load of embed mode without auth, as the base commit renders it.
const plainEmbedLayoutTS = "// The embed app is a single-page app: the Go binary serves index.html for every page path.\n" +
	"export const ssr = false;\n"

// TestEmbedSession checks the root layout, the home load, the user menu, and the session helpers
// of embed mode (ADR 0039, sections 10.1 and 10.2) with auth and flags, with auth alone, and
// without auth. Without auth, the layouts keep the bytes of the plain single-page app.
func TestEmbedSession(t *testing.T) {
	t.Parallel()
	session := []string{
		"web/src/lib/auth.ts",
		"web/src/lib/session.svelte.ts",
		"web/src/lib/session-watch.ts",
		"web/src/lib/sign-out.ts",
		"web/src/lib/auth.test.ts",
		"web/src/lib/session-watch.test.ts",
		"web/src/lib/sign-out.test.ts",
	}
	authFiles := append([]string{"web/src/routes/+page.ts", "web/src/lib/components/app/user-menu.svelte"}, session...)
	removedServerFiles := []string{"web/src/routes/+layout.server.ts", "web/src/routes/+page.server.ts", "web/src/hooks.server.ts"}

	type contains map[string][]string
	for _, tc := range []struct {
		name    string
		packs   []string
		modules string
		present []string
		absent  []string
		has     contains
		lacks   contains
	}{
		{
			name:    "auth and flags",
			packs:   []string{"base", "api", "web", "auth", "flags"},
			modules: "ci,auth,flags",
			present: authFiles,
			absent:  removedServerFiles,
			has: contains{
				"web/src/routes/+layout.ts": {
					"export const ssr = false;",
					"depends(SESSION_DEP, FLAGS_DEP);",
					"await readSession(fetch)",
					"import '#lib/session-watch.js';",
					"sessionError: message",
				},
				"web/src/routes/+layout.svelte": {
					"onMount(watchSession);",
					"navigation.complete.finally(flushSessionCheck)",
					"session.changingUser",
					"data.sessionError === null",
					"onclick={recheckSession}",
					// Only an operator gets the admin link (ADR 0043 section 14.3).
					"if (data.user?.operator) links.push({ href: '/admin/flags', label: 'Feature flags' });",
					"<title>todo</title>",
				},
				"web/src/routes/+page.ts":                     {"await parent()", "requireVerified();\n\tif (user && home !== '/') redirect(303, home);"},
				"web/src/lib/components/app/user-menu.svelte": {"void signOut()", "disabled={session.signingOut}", "links = []"},
				"web/src/lib/session.svelte.ts": {
					"loadFlags(fetch)",
					"if (unverified !== null) error(503, unverified);",
					// The session data holds the active tenant and the memberships (ADR 0043 section 14.1).
					"export type SessionData = {\n\tuser: App.User | null;\n\ttenant: App.Tenant | null;\n\ttenants: App.TenantChoice[];\n\tflags: Record<string, boolean>;\n\tentry: OperatorEntry | null;\n};",
					// A change of the tenant or of the operator mark is a change of identity (ADR 0043 section 11.4).
					"a.id === b.id &&\n\t\ta.role === b.role &&\n\t\ta.email === b.email &&\n\t\ta.tenant_id === b.tenant_id &&\n\t\ta.operator === b.operator",
				},
				// A guard decides only on a verified session (ADR 0039, section 10.10).
				"web/src/lib/auth.ts": {
					"requireVerified();\n\tif (!user) redirect(303, loginHref(url));",
					"requireVerified();\n\tif (user) redirect(303, home);",
					"export function requireOperator(user: App.User | null, url: URL): App.User {",
					"'Only an operator can open this page. Try: ask an operator of this app.'",
					"export async function switchTenant(fetch: typeof globalThis.fetch, tenantID: number): Promise<SwitchResult> {",
					"JSON.stringify({ tenant_id: tenantID })",
				},
				"web/src/app.d.ts": {"tenant_id: number;", "operator: boolean;", "interface Tenant {", "interface TenantChoice extends Tenant {"},
			},
			lacks: contains{
				"web/src/routes/+layout.svelte":               {"apikeys", "billing", "adminRole", "data.user.role", "TenantSwitcher", "followInviteVisit", "#lib/team.js"},
				"web/src/routes/+layout.ts":                   {"#lib/team.js"},
				"web/src/lib/components/app/user-menu.svelte": {"/logout", "requestSubmit", "TenantSwitcher"},
			},
		},
		{
			name:    "auth",
			packs:   []string{"base", "api", "web", "auth"},
			modules: "ci,auth",
			present: authFiles,
			absent:  removedServerFiles,
			has: contains{
				"web/src/routes/+layout.ts":     {"depends(SESSION_DEP, FLAGS_DEP);", "await readSession(fetch)"},
				"web/src/routes/+layout.svelte": {"onMount(watchSession);", "<UserMenu email={data.user.email} links={menuLinks} />"},
				"web/src/lib/session.svelte.ts": {"flags: {} });"},
			},
			lacks: contains{
				"web/src/routes/+layout.svelte": {"adminRole", "/admin/flags"},
				"web/src/lib/session.svelte.ts": {"loadFlags"},
			},
		},
		{
			name:    "no auth",
			packs:   []string{"base", "api", "web"},
			modules: "ci",
			absent:  append(append([]string{}, authFiles...), removedServerFiles...),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tree := testutil.RenderPack(t, tc.packs, map[string]any{
				"app_name": "todo", "module": "example.com/todo", "modules": tc.modules,
			})
			for _, name := range tc.present {
				if _, err := fs.Stat(tree, name); err != nil {
					t.Errorf("missing %s: %v", name, err)
				}
			}
			for _, name := range tc.absent {
				if _, err := fs.Stat(tree, name); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("unexpected %s: %v", name, err)
				}
			}
			for name, wants := range tc.has {
				data := embedFile(t, tree, name)
				for _, want := range wants {
					if !strings.Contains(data, want) {
						t.Errorf("%s lacks %q", name, want)
					}
				}
			}
			for name, wants := range tc.lacks {
				data := embedFile(t, tree, name)
				for _, want := range wants {
					if strings.Contains(data, want) {
						t.Errorf("%s contains %q", name, want)
					}
				}
			}
		})
	}

	// Without auth, app.d.ts keeps the bytes of the web golden tree: no tenant and no operator mark.
	t.Run("no auth types", func(t *testing.T) {
		t.Parallel()
		tree := testutil.RenderPack(t, []string{"base", "api", "web"}, map[string]any{"app_name": "todo", "module": "example.com/todo", "modules": "ci"})
		const name = "web/src/app.d.ts"
		if got, want := embedFile(t, tree, name), shellEmbedGolden(t, "web", name); got != want {
			t.Errorf("%s differs from the web golden tree:\n%s", name, got)
		}
	})

	// Without auth, the layouts keep the bytes of the plain single-page app: the plain root load,
	// and the layout of the web golden tree.
	t.Run("no auth bytes", func(t *testing.T) {
		t.Parallel()
		for _, appName := range []string{"todo", "ledger"} {
			tree := testutil.RenderPack(t, []string{"base", "api", "web"}, map[string]any{"app_name": appName, "module": "example.com/x", "modules": "ci"})
			if got := embedFile(t, tree, "web/src/routes/+layout.ts"); got != plainEmbedLayoutTS {
				t.Errorf("%s: +layout.ts = %q, want %q", appName, got, plainEmbedLayoutTS)
			}
			want := strings.ReplaceAll(shellEmbedGolden(t, "web", "web/src/routes/+layout.svelte"), `"todo"`, `"`+appName+`"`)
			want = strings.ReplaceAll(want, "<title>todo</title>", "<title>"+appName+"</title>")
			if got := embedFile(t, tree, "web/src/routes/+layout.svelte"); got != want {
				t.Errorf("%s: +layout.svelte differs from the plain layout:\n%s\nwant:\n%s", appName, got, want)
			}
		}
	})
}

func embedFile(t *testing.T, tree fs.FS, name string) string {
	t.Helper()
	data, err := fs.ReadFile(tree, name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
