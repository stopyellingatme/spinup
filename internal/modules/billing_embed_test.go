package modules

import (
	"strings"
	"testing"
)

func TestBillingNextStepsBrowser(t *testing.T) {
	t.Parallel()
	steps := BillingNextSteps()
	for _, line := range []string{
		"Next: link the user menu to /settings/billing and the public navigation to /pricing.",
		"Next: load GET /api/me/billing in the root layout for signed-in users.",
	} {
		if strings.Contains(steps, line) {
			t.Errorf("advice contains the removed server line %q", line)
		}
	}
	for _, line := range []string{
		"Next: link the public navigation to /pricing. The user menu of the root layout has the Billing link.",
		"Next: in web/src/routes/+layout.ts, check that the load calls loadBilling from #lib/billing.js for a signed-in user and returns it as billing.",
	} {
		if !strings.Contains(steps, line) {
			t.Errorf("advice lacks %q", line)
		}
	}
}
