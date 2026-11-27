package templates_test

import (
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

// The files that only embed mode renders for the apikeys module (ADR 0039, section 11.3.2).
var apikeysEmbedOnly = []string{
	"web/src/lib/apikeys.ts",
	"web/src/lib/apikeys.test.ts",
	"web/src/routes/settings/api-keys/+page.ts",
	"web/src/routes/admin/apikeys/+page.ts",
}

// The files that only node mode renders for the apikeys module.
var apikeysEmbedNodeOnly = []string{
	"web/src/lib/server/apikeys.ts",
	"web/src/routes/settings/api-keys/+page.server.ts",
	"web/src/routes/admin/apikeys/+page.server.ts",
}

// The files that both modes render. The two pages differ, the other files are the same.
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
	return testutil.RenderPack(t, packs, embedAuthAnswers(modules, false))
}

func apikeysEmbedNodeRender(t *testing.T) fs.FS {
	t.Helper()
	answers := embedAuthAnswers("auth,apikeys", false)
	answers["frontend_mode"] = "node"
	return testutil.RenderPack(t, []string{"base", "api", "web", "auth", "apikeys"}, answers)
}

func apikeysEmbedAbsent(t *testing.T, tree fs.FS, mode, name string) {
	t.Helper()
	if _, err := fs.Stat(tree, name); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s render holds %s: %v", mode, name, err)
	}
}

// TestEmbedApikeys checks the browser pages of the apikeys module in embed mode (ADR 0039,
// sections 11.3 and 11.10). Embed mode renders the pages, their loads, and the browser helpers,
// and no server file. Node mode keeps its files and gets none of the embed files.
func TestEmbedApikeys(t *testing.T) {
	t.Parallel()
	embed := apikeysEmbedRender(t, "auth,apikeys")
	withMCP := apikeysEmbedRender(t, "auth,apikeys,mcp")
	node := apikeysEmbedNodeRender(t)

	t.Run("embed files", func(t *testing.T) {
		checkEmbedRender(t, embed)
		checkEmbedRender(t, withMCP)
		for _, tree := range []fs.FS{embed, withMCP} {
			for _, name := range append(append(append([]string{}, apikeysEmbedOnly...), apikeysEmbedPages...), apikeysEmbedShared...) {
				embedFile(t, tree, name)
			}
			for _, name := range apikeysEmbedNodeOnly {
				apikeysEmbedAbsent(t, tree, "embed", name)
			}
		}
	})

	t.Run("node files", func(t *testing.T) {
		for _, name := range append(append(append([]string{}, apikeysEmbedNodeOnly...), apikeysEmbedPages...), apikeysEmbedShared...) {
			embedFile(t, node, name)
		}
		for _, name := range apikeysEmbedOnly {
			apikeysEmbedAbsent(t, node, "node", name)
		}
		for _, name := range apikeysEmbedShared {
			if embedFile(t, embed, name) != embedFile(t, node, name) {
				t.Errorf("%s differs between embed mode and node mode", name)
			}
		}
		for _, name := range apikeysEmbedPages {
			if embedFile(t, embed, name) == embedFile(t, node, name) {
				t.Errorf("%s is the node page in embed mode", name)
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
				"encodeURIComponent(email)",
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
				"const { user } = await parent();",
				"requireRole(user, url, adminRole);",
				"import { adminRole } from '#lib/apikeys.gen.js';",
			},
			apikeysEmbedSettings: {
				"onDestroy(",
				"onpagehide",
				"session.generation",
				"createSchema.safeParse(rawCreateInput(name, scope, days))",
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
				"planSchema.safeParse({ email, plan })",
				"pendingKey('plan', parsed.data.email)",
				"invalidate(ADMIN_APIKEYS_DEP)",
				"'Plan saved.'",
				"'Key revoked.'",
				`<datalist id="plan-emails">`,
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
