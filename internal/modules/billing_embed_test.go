package modules

import (
	"strings"
	"testing"
)

func TestBillingNextStepsFor(t *testing.T) {
	t.Parallel()
	for _, mode := range []any{"node", nil, "other"} {
		if BillingNextStepsFor(mode) != BillingNextSteps() {
			t.Errorf("mode %v: node advice changed", mode)
		}
	}
	embed := BillingNextStepsFor("embed")
	for _, line := range []string{
		"Next: link the user menu to /settings/billing and the public navigation to /pricing.",
		"Next: load GET /api/me/billing in the root layout for signed-in users.",
	} {
		if strings.Contains(embed, line) {
			t.Errorf("embed advice contains the node line %q", line)
		}
	}
	for _, line := range []string{
		"Next: link the public navigation to /pricing. The user menu of the root layout has the Billing link.",
		"Next: in web/src/routes/+layout.ts, check that the load calls loadBilling from #lib/billing.js for a signed-in user and returns it as billing.",
	} {
		if !strings.Contains(embed, line) {
			t.Errorf("embed advice lacks %q", line)
		}
	}
}
