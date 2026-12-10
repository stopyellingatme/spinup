package templates_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

// The packs of the billing render cases. The render does not check the requires list of a pack.
var billingEmbedPacks = []string{"base", "api", "web", "auth", "apikeys", "billing"}

// The files that the billing module renders for the browser (ADR 0039, section 11.4.2).
var billingEmbedOnly = []string{
	"web/src/lib/billing.ts",
	"web/src/lib/billing.test.ts",
	"web/src/routes/pricing/+page.ts",
	"web/src/routes/settings/billing/+page.ts",
}

// The pages of the billing module.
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

func billingEmbedRender(t *testing.T) fs.FS {
	t.Helper()
	return testutil.RenderPack(t, billingEmbedPacks, webAppAnswers("auth,apikeys,billing"))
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

// TestEmbedBilling checks the browser pages of the billing module (ADR 0039, sections 11.4 and
// 11.10). The module renders the pages, their loads, and the browser helpers, and no server file.
func TestEmbedBilling(t *testing.T) {
	t.Parallel()
	embed := billingEmbedRender(t)

	t.Run("embed files", func(t *testing.T) {
		moduleNoServerFiles(t, embed)
		for _, name := range append(append([]string{billingEmbedGen}, billingEmbedOnly...), billingEmbedPages...) {
			embedFile(t, embed, name)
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
				// Only the admin role of the active tenant manages the billing (ADR 0043 section 12.3).
				"can_manage: boolean;",
				"can_manage: summary.can_manage === true",
			},
			"web/src/lib/billing.test.ts": {
				"can_manage: true",
				"shows no billing action without can_manage",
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
				"{:else if data.user && data.billing && !data.billing.can_manage}",
				"Ask an admin of the team to subscribe.",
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
				"{#if billing.can_manage}",
				"Ask an admin of the team to change it.",
				"sync(billing.can_manage ? id : '')",
				`role="alert"`,
			},
		})
	})
}
