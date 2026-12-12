package llm_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/llm"
)

func TestError(t *testing.T) {
	tries := map[llm.Kind]string{
		llm.KindAuth: "key", llm.KindCredit: "billing", llm.KindRequest: "request",
		llm.KindRateLimit: "wait", llm.KindOverloaded: "wait", llm.KindNetwork: "connection",
	}
	for kind, hint := range tries {
		e := &llm.Error{Provider: "test-provider", Kind: kind, Status: 429, VendorType: "test_type", RequestID: "req_test"}
		text := e.Error()
		for _, value := range []string{e.Provider, string(kind), strconv.Itoa(e.Status), e.VendorType, e.RequestID} {
			if !strings.Contains(text, value) {
				t.Errorf("%q omits %q", text, value)
			}
		}
		lines := strings.Split(text, "\n")
		if !strings.HasPrefix(lines[len(lines)-1], "Try: ") || !strings.Contains(lines[len(lines)-1], hint) {
			t.Errorf("bad hint: %q", text)
		}
	}
	for _, err := range []error{llm.ErrNotConfigured, llm.ErrDailyLimit, llm.ErrTenantNotFound} {
		if !strings.Contains(err.Error(), "\nTry: ") {
			t.Fatal(err)
		}
	}
}
