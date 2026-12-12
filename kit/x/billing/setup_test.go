package billing

import (
	"strings"
	"testing"
)

// TestConfigValidateSetupPriceAndMeters checks the rules of ADR 0052 section 7.1.
func TestConfigValidateSetupPriceAndMeters(t *testing.T) {
	many := make([]string, 17)
	for i := range many {
		many[i] = "meter_" + strings.Repeat("x", i+1)
	}
	for name, tc := range map[string]struct {
		change func(*Config)
		want   string
	}{
		"setup bad pattern":      {func(c *Config) { c.Plans[1].SetupPrice = "a b" }, `the setup_price lookup key "a b" does not match`},
		"setup own price":        {func(c *Config) { c.Plans[1].SetupPrice = "pro_yearly" }, `the setup_price "pro_yearly" is also a price of plan "pro"`},
		"setup other price":      {func(c *Config) { c.Plans[1].SetupPrice = "team_monthly" }, `the setup_price "team_monthly" is also a price of plan "team"`},
		"setup on default":       {func(c *Config) { c.Plans[0].SetupPrice = "free_setup" }, "is the default plan, so it must have no setup_price"},
		"meters too many":        {func(c *Config) { c.Meters = many }, "Meters has 17 names, and the limit is 16"},
		"meters repeat":          {func(c *Config) { c.Meters = []string{"report_pages", "report_pages"} }, `Meters lists "report_pages" more than once`},
		"meters bad pattern":     {func(c *Config) { c.Meters = []string{"Report"} }, `Meters: the name "Report" does not match`},
		"meters is a plan meter": {func(c *Config) { c.Meters = []string{"api_calls"} }, `Meters: "api_calls" is also the meter of plan "pro"`},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := testConfig()
			tc.change(&cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "Try: correct [billing]") {
				t.Fatalf("err = %v, want %q and a Try line", err, tc.want)
			}
		})
	}
	cfg := testConfig()
	cfg.Plans[1].SetupPrice, cfg.Plans[2].SetupPrice = "setup_fee", "setup_fee"
	cfg.Meters = many[:16]
	if err := cfg.Validate(); err != nil {
		t.Fatalf("two plans with one setup price and 16 meters: %v", err)
	}
	// New keeps its own copy of the meters.
	f := cfg.clone()
	cfg.Meters[0] = "changed"
	if f.Meters[0] == "changed" {
		t.Fatal("clone shares the meters")
	}
}
