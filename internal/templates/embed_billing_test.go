package templates_test

import (
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

// The packs of the billing render cases. The render does not check the requires list of a pack.
var billingEmbedPacks = []string{"base", "api", "web", "auth", "apikeys", "billing"}

// The files that only embed mode renders for the billing module (ADR 0039, section 11.4.2).
var billingEmbedOnly = []string{
	"web/src/lib/billing.ts",
	"web/src/lib/billing.test.ts",
	"web/src/routes/pricing/+page.ts",
	"web/src/routes/settings/billing/+page.ts",
}

// The files that only node mode renders for the billing module.
var billingEmbedNodeOnly = []string{
	"web/src/lib/server/billing.ts",
	"web/src/lib/server/billing.test.ts",
	"web/src/routes/pricing/+page.server.ts",
	"web/src/routes/settings/billing/+page.server.ts",
}

// The pages that both modes render with different sources.
var billingEmbedPages = []string{
	"web/src/routes/pricing/+page.svelte",
	"web/src/routes/settings/billing/+page.svelte",
}

const (
	billingEmbedLib      = "web/src/lib/billing.ts"
	billingEmbedPricing  = "web/src/routes/pricing/+page.svelte"
	billingEmbedSettings = "web/src/routes/settings/billing/+page.svelte"
	billingEmbedGen      = "web/src/lib/billing.gen.ts"
	billingEmbedWarn     = "console.warn('billing: the account cannot be read')"
)

func billingEmbedRender(t *testing.T, mode string) fs.FS {
	t.Helper()
	answers := embedAuthAnswers("auth,apikeys,billing", false)
	answers["frontend_mode"] = mode
	return testutil.RenderPack(t, billingEmbedPacks, answers)
}

func billingEmbedAbsent(t *testing.T, tree fs.FS, mode, name string) {
	t.Helper()
	if _, err := fs.Stat(tree, name); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s render holds %s: %v", mode, name, err)
	}
}

func billingEmbedContains(t *testing.T, tree fs.FS, wants map[string][]string) {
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

// TestEmbedBilling checks the browser pages of the billing module in embed mode (ADR 0039,
// sections 11.4 and 11.10). Embed mode renders the pages, their loads, and the browser helpers,
// and no server file. Node mode keeps its files and gets none of the embed files.
func TestEmbedBilling(t *testing.T) {
	t.Parallel()
	embed := billingEmbedRender(t, "embed")
	node := billingEmbedRender(t, "node")

	t.Run("embed files", func(t *testing.T) {
		// The walk of checkEmbedRender also sees the files of the apikeys pack. Before the embed pages
		// of apikeys (unit M1.1) are in the tree, that pack still renders its server files.
		if _, err := fs.Stat(embed, "web/src/lib/apikeys.ts"); err == nil {
			checkEmbedRender(t, embed)
		}
		for _, name := range append(append([]string{billingEmbedGen}, billingEmbedOnly...), billingEmbedPages...) {
			embedFile(t, embed, name)
		}
		for _, name := range billingEmbedNodeOnly {
			billingEmbedAbsent(t, embed, "embed", name)
		}
	})

	t.Run("node files", func(t *testing.T) {
		for _, name := range append(append([]string{billingEmbedGen}, billingEmbedNodeOnly...), billingEmbedPages...) {
			embedFile(t, node, name)
		}
		for _, name := range billingEmbedOnly {
			billingEmbedAbsent(t, node, "node", name)
		}
		if embedFile(t, embed, billingEmbedGen) != embedFile(t, node, billingEmbedGen) {
			t.Errorf("%s differs between embed mode and node mode", billingEmbedGen)
		}
		for _, name := range billingEmbedPages {
			if embedFile(t, embed, name) == embedFile(t, node, name) {
				t.Errorf("%s is the node page in embed mode", name)
			}
		}
	})

	t.Run("sources", func(t *testing.T) {
		sources := append(append([]string{}, billingEmbedOnly...), billingEmbedPages...)
		warns := 0
		for _, name := range sources {
			data := embedFile(t, embed, name)
			warns += strings.Count(data, billingEmbedWarn)
			for _, banned := range []string{"localStorage", "sessionStorage", "__PUBLIC_ORIGIN__", "{@html", "$lib/", "superforms", "invalidateAll", "history.replaceState"} {
				if strings.Contains(data, banned) {
					t.Errorf("%s contains %q", name, banned)
				}
			}
			// The only console call of the pack is the warning of loadBilling. The test file spies on the console.
			if name != "web/src/lib/billing.test.ts" && strings.Count(data, "console.") != strings.Count(data, billingEmbedWarn) {
				t.Errorf("%s calls the console beyond the loadBilling warning", name)
			}
		}
		if warns != 1 {
			t.Errorf("the embed sources hold %q %d times, want 1", billingEmbedWarn, warns)
		}
		for _, name := range billingEmbedPages {
			if data := embedFile(t, embed, name); strings.Contains(data, "<form") {
				t.Errorf("%s posts a native form", name)
			}
		}
		billingEmbedContains(t, embed, map[string][]string{
			billingEmbedLib: {
				"export const BILLING_DEP = 'app:billing';",
				"import { observedFetch } from '#lib/session-watch.js';",
				"observedFetch(fetch)(path",
				"export async function getBilling(",
				"export async function listPlans(",
				"export function checkout(",
				"export function portal(",
				"export async function syncBilling(",
				"export async function loadBilling(",
				"export function redirectTo(",
				"'/api/me/billing/checkout', { price }",
				"{ session_id: sessionID }",
				"window.location.assign(parsed.href)",
				"parsed.protocol !== 'https:' && parsed.protocol !== 'http:'",
			},
			"web/src/routes/pricing/+page.ts": {
				"listPlans(fetch)",
				"return { plans: result.data.plans };",
			},
			"web/src/routes/settings/billing/+page.ts": {
				"depends(BILLING_DEP);",
				"const { user } = await parent();",
				"requireUser(user, url);",
				"return { billing: result.data };",
			},
			billingEmbedPricing: {
				"checkout(fetch, lookupKey)",
				"redirectTo(result.data.url)",
				`type="button"`,
				"onpageshow",
				"event.persisted",
				"session.generation",
				"The payment page address is not valid.",
				"This charge is included when you subscribe to the plan.",
				"No paid price is available for this plan.",
				"Subscribe to {plan.name}",
				`href="/login?redirectTo=%2Fpricing"`,
				"Sign in to subscribe",
				`<a href="/settings/billing" class="text-sm underline">Manage billing</a>`,
				`role="alert"`,
			},
			billingEmbedSettings: {
				"const processed = new Set<string>();",
				"untrack(",
				"page.url.searchParams.get('session_id')",
				"goto(url, { replace: true, shallow: true, state: page.state })",
				"invalidate(BILLING_DEP)",
				"session.generation",
				"result.status >= 500",
				"Try again",
				"redirectTo(result.data.url)",
				"onpageshow",
				"event.persisted",
				"The current period ends on",
				"(UTC).",
				`<Button href="/pricing" variant="outline">Upgrade</Button>`,
				"{#if billing.has_customer}",
				"Manage billing",
				`role="alert"`,
			},
		})
	})
}
