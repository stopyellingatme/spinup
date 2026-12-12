package templates_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

// The files that the apikeys module renders for the browser (ADR 0039, section 11.3.2).
var apikeysEmbedOnly = []string{
	"web/src/lib/apikeys.ts",
	"web/src/lib/apikeys.test.ts",
	"web/src/routes/settings/api-keys/+page.ts",
	"web/src/routes/admin/apikeys/+page.ts",
}

// The files that the pages read.
var apikeysEmbedShared = []string{
	"web/src/routes/settings/api-keys/schema.ts",
	"web/src/routes/admin/apikeys/schema.ts",
	"web/src/lib/apikeys.gen.ts",
}

var apikeysEmbedPages = []string{
	"web/src/routes/settings/api-keys/+page.svelte",
	"web/src/routes/admin/apikeys/+page.svelte",
}

const (
	apikeysEmbedSettings = "web/src/routes/settings/api-keys/+page.svelte"
	apikeysEmbedMCPCard  = "Connect an AI client"
)

func apikeysEmbedRender(t *testing.T, modules string) fs.FS {
	t.Helper()
	packs := []string{"base", "api", "web", "auth", "apikeys"}
	if strings.Contains(","+modules+",", ",mcp,") {
		packs = append(packs, "mcp")
	}
	return testutil.RenderPack(t, packs, webAppAnswers(modules))
}

// moduleNoServerFiles fails when the web tree of a render holds a SvelteKit server file.
func moduleNoServerFiles(t *testing.T, tree fs.FS) {
	t.Helper()
	if err := fs.WalkDir(tree, "web", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		base := name[strings.LastIndex(name, "/")+1:]
		if strings.HasSuffix(base, ".server.ts") || base == "+server.ts" || strings.HasPrefix(name, "web/src/lib/server/") {
			t.Errorf("render holds the server file %s", name)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestEmbedApikeys checks the browser pages of the apikeys module (ADR 0039, sections 11.3 and
// 11.10). The module renders the pages, their loads, and the browser helpers, and no server file.
func TestEmbedApikeys(t *testing.T) {
	t.Parallel()
	embed := apikeysEmbedRender(t, "auth,apikeys")
	withMCP := apikeysEmbedRender(t, "auth,apikeys,mcp")

	t.Run("embed files", func(t *testing.T) {
		for _, tree := range []fs.FS{embed, withMCP} {
			moduleNoServerFiles(t, tree)
			for _, name := range append(append(append([]string{}, apikeysEmbedOnly...), apikeysEmbedPages...), apikeysEmbedShared...) {
				embedFile(t, tree, name)
			}
		}
	})

	t.Run("sources", func(t *testing.T) {
		sources := append(append([]string{"web/src/lib/apikeys.ts"}, apikeysEmbedPages...),
			"web/src/routes/settings/api-keys/+page.ts", "web/src/routes/admin/apikeys/+page.ts")
		for _, tree := range []fs.FS{embed, withMCP} {
			for _, name := range sources {
				data := embedFile(t, tree, name)
				for _, banned := range []string{"localStorage", "sessionStorage", "console.", "__PUBLIC_ORIGIN__", "{@html", "$lib/", "superforms", "invalidateAll"} {
					if strings.Contains(data, banned) {
						t.Errorf("%s contains %q", name, banned)
					}
				}
			}
		}
		apikeysEmbedContains(t, embed, map[string][]string{
			"web/src/lib/apikeys.ts": {
				"export const APIKEYS_DEP = 'app:apikeys';",
				"export const ADMIN_APIKEYS_DEP = 'app:admin-apikeys';",
				"import { observedFetch } from '#lib/session-watch.js';",
				"observedFetch(fetch)(path",
				"export function rawCreateInput(",
				"export function pendingKey(",
				"`/api/admin/apikeys/tenants/${tenantId}/plan`",
				"if (input.role) body.role = input.role;",
				"assignable_roles: result.data.assignable_roles ?? []",
				"'The server is not available. Try again later.'",
			},
			"web/src/routes/settings/api-keys/+page.ts": {
				"depends(APIKEYS_DEP);",
				"const { user } = await parent();",
				"requireUser(user, url);",
				"return { overview: result.data };",
			},
			"web/src/routes/admin/apikeys/+page.ts": {
				"depends(ADMIN_APIKEYS_DEP);",
				// Only an operator opens a page under /admin/ (ADR 0043 section 14.3).
				"const { user } = await parent();",
				"requireOperator(user, url);",
				"import { requireOperator } from '#lib/auth.js';",
			},
			apikeysEmbedSettings: {
				"onDestroy(",
				"onpagehide",
				"session.generation",
				"createSchema.safeParse(rawCreateInput(name, scope, days, role))",
				"{#each overview.assignable_roles as option (option)}",
				`<option value="">My role</option>`,
				"{key.role}",
				"key.maker_email",
				"invalidate(APIKEYS_DEP)",
				"'Key revoked.'",
				"'Key copied.'",
				"'The browser blocked the copy. Select the key and copy it by hand.'",
				`data-testid="new-key-token"`,
				`data-testid="plan-name"`,
				`data-testid="used-today"`,
				"You have no keys. Create one below.",
				"'revoked key'",
				`role="alert"`,
			},
			"web/src/routes/admin/apikeys/+page.svelte": {
				"planSchema.safeParse({ tenant_id: Number(tenant), plan })",
				"pendingKey('plan', parsed.data.tenant_id)",
				"setPlan(fetch, parsed.data.tenant_id, parsed.data.plan)",
				"invalidate(ADMIN_APIKEYS_DEP)",
				"'Plan saved.'",
				"'Key revoked.'",
				`id="plan-tenant"`,
				"{#each admin.accounts as account (account.tenant_id)}",
				"{key.role}",
			},
		})
		// The token never reaches a toast: each toast has a fixed text.
		settings := embedFile(t, embed, apikeysEmbedSettings)
		for _, line := range strings.Split(settings, "\n") {
			if strings.Contains(line, "toast.") && strings.Contains(line, "token") {
				t.Errorf("%s shows the token in a toast: %s", apikeysEmbedSettings, strings.TrimSpace(line))
			}
		}
	})

	t.Run("mcp card", func(t *testing.T) {
		if data := embedFile(t, embed, apikeysEmbedSettings); strings.Contains(data, apikeysEmbedMCPCard) || strings.Contains(data, "/api/mcp") {
			t.Errorf("%s has the MCP card without the mcp module", apikeysEmbedSettings)
		}
		apikeysEmbedContains(t, withMCP, map[string][]string{
			apikeysEmbedSettings: {
				apikeysEmbedMCPCard,
				"const mcpEndpoint = `${location.origin}/api/mcp`;",
				"Use a key with an AI client. Do not share this key.",
				"Cursor mcp.json",
			},
		})
	})
}

func apikeysEmbedContains(t *testing.T, tree fs.FS, wants map[string][]string) {
	t.Helper()
	for name, texts := range wants {
		data := embedFile(t, tree, name)
		for _, want := range texts {
			if !strings.Contains(data, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
	}
}
