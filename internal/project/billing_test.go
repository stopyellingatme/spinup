package project

import (
	"strings"
	"testing"
)

const billingTOML = `modules = ["auth", "jobs", "apikeys", "billing"]

[app]
name = "shop"
module = "example.com/shop"

[auth]
roles = ["owner", "member", "pro"]
admin_role = "owner"
default_role = "member"

[apikeys.plans.free]
per_minute = 10
per_day = 100

[apikeys.plans.pro]
per_minute = 100
per_day = 10000

[billing]
trial_days = 14
automatic_tax = true

[[billing.plans]]
name = "free"
features = ["basic"]
apikeys_plan = "free"

[[billing.plans]]
name = "pro"
prices = ["pro_monthly", "pro_yearly"]
features = ["basic", "export"]
apikeys_plan = "pro"
role = "pro"
meter = "api_calls"
`

func parseBilling(t *testing.T, doc string) *Config {
	t.Helper()
	c, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestBillingDefaults(t *testing.T) {
	var c Config
	d := c.BillingConfig()
	if d.DefaultPlan != "free" || len(d.Plans) != 1 || d.Plans[0].Name != "free" {
		t.Fatalf("defaults = %#v", d)
	}
	if err := d.Validate(c.BillingContext()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(RenderBillingFile(d)), "Feature") {
		t.Fatal("default render has feature constants")
	}
	if !strings.Contains(string(RenderBillingTSFile(d)), "export type Feature = never;") {
		t.Fatalf("default TS:\n%s", RenderBillingTSFile(d))
	}
}

func TestBillingParseAndRender(t *testing.T) {
	c := parseBilling(t, billingTOML)
	if _, ok := c.Extra["billing"]; ok {
		t.Fatal("billing kept in Extra")
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	d := c.BillingConfig()
	if got := strings.Join(d.Features(), ","); got != "basic,export" {
		t.Fatalf("features = %s", got)
	}
	goSrc := string(RenderBillingFile(d))
	for _, want := range []string{
		`PlanFree = "free"`, `PlanPro  = "pro"`, `FeatureExport = "export"`, `TrialDays:    14`, `AutomaticTax: true`,
		`{Name: "pro", Prices: []string{"pro_monthly", "pro_yearly"}, Features: []string{"basic", "export"}, APIKeysPlan: "pro", Meter: "api_calls"}`,
	} {
		if !strings.Contains(goSrc, want) {
			t.Errorf("Go render lacks %q:\n%s", want, goSrc)
		}
	}
	ts := string(RenderBillingTSFile(d))
	for _, want := range []string{"export const plans = ['free', 'pro'] as const;", "export type Feature = 'basic' | 'export';", "export const defaultPlan: Plan = 'free';"} {
		if !strings.Contains(ts, want) {
			t.Errorf("TS render lacks %q:\n%s", want, ts)
		}
	}
	if string(RenderBillingFile(d)) != goSrc {
		t.Fatal("render is not deterministic")
	}
}

func TestBillingValidation(t *testing.T) {
	ctx := BillingContext{APIKeys: true, APIKeyPlans: []string{"free", "pro"}, Roles: AuthRoles{Names: []string{"owner", "member", "pro"}, Admin: "owner", Default: "member"}}
	free := BillingPlan{Name: "free"}
	pro := func(change func(*BillingPlan)) BillingPlan {
		p := BillingPlan{Name: "pro", Prices: []string{"pro_monthly"}}
		change(&p)
		return p
	}
	for name, tc := range map[string]struct {
		d    BillingDecl
		ctx  BillingContext
		want string
	}{
		"no default":        {BillingDecl{DefaultPlan: "basic", Plans: []BillingPlan{free}}, ctx, `default_plan "basic" is not a declared plan`},
		"bad name":          {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{free, {Name: "Pro", Prices: []string{"x"}}}}, ctx, `the name "Pro" does not match`},
		"repeat name":       {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{free, free}}, ctx, "declared more than once"},
		"default prices":    {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{{Name: "free", Prices: []string{"x"}}}}, ctx, "must have no prices"},
		"paid no prices":    {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{free, pro(func(p *BillingPlan) { p.Prices = nil })}}, ctx, "must have 1 to 8 prices"},
		"bad price":         {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{free, pro(func(p *BillingPlan) { p.Prices = []string{"a b"} })}}, ctx, "price lookup key"},
		"shared price":      {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{free, pro(func(*BillingPlan) {}), {Name: "max", Prices: []string{"pro_monthly"}}}}, ctx, `is also on plan "pro"`},
		"bad feature":       {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{{Name: "free", Features: []string{"Export"}}}}, ctx, `the feature "Export"`},
		"repeat feature":    {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{{Name: "free", Features: []string{"a", "a"}}}}, ctx, "more than once"},
		"apikeys missing":   {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{{Name: "free", APIKeysPlan: "free"}}}, BillingContext{Roles: ctx.Roles}, "does not have the apikeys module"},
		"apikeys unknown":   {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{{Name: "free", APIKeysPlan: "gold"}}}, ctx, `apikeys_plan "gold" is not an [apikeys] plan`},
		"role unknown":      {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{free, pro(func(p *BillingPlan) { p.Role = "vip" })}}, ctx, `the role "vip" is not an [auth] role`},
		"role admin":        {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{free, pro(func(p *BillingPlan) { p.Role = "owner" })}}, ctx, "is the admin role"},
		"role default":      {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{free, pro(func(p *BillingPlan) { p.Role = "member" })}}, ctx, "is the default role"},
		"role on default":   {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{{Name: "free", Role: "pro"}}}, ctx, "must have no role"},
		"meter on default":  {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{{Name: "free", Meter: "calls"}}}, ctx, "must have no meter"},
		"meter bad":         {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{free, pro(func(p *BillingPlan) { p.Meter = "API" })}}, ctx, `the meter "API"`},
		"meter no apikeys":  {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{free, pro(func(p *BillingPlan) { p.Meter = "calls" })}}, BillingContext{Roles: ctx.Roles}, "remove meter"},
		"trial too long":    {BillingDecl{DefaultPlan: "free", TrialDays: 731, Plans: []BillingPlan{free}}, ctx, "trial_days 731"},
		"too many features": {BillingDecl{DefaultPlan: "free", Plans: []BillingPlan{{Name: "free", Features: manyFeatures(33)}}}, ctx, "the limit is 32"},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.d.Validate(tc.ctx)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "Try: correct [billing]") {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func manyFeatures(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "f" + strings.Repeat("x", i)
	}
	return out
}

func TestBillingUnknownFields(t *testing.T) {
	head := "[app]\nname = \"shop\"\nmodule = \"example.com/shop\"\n"
	for doc, want := range map[string]string{
		head + "[billing]\ncurrency = \"usd\"\n":                     `unknown key "currency"`,
		head + "[billing.plans.free]\nfeatures = []\n":               "must be an array of tables",
		head + "[[billing.plans]]\nname = \"free\"\nprice = \"x\"\n": `plan 1: unknown key "price"`,
	} {
		if _, err := Parse([]byte(doc)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(%q) = %v, want %q", doc, err, want)
		}
	}
}

// TestBillingSetupPriceAndMeters checks the rules of ADR 0052 section 7.1 for
// the keys setup_price and meters.
func TestBillingSetupPriceAndMeters(t *testing.T) {
	ctx := BillingContext{APIKeys: true, APIKeyPlans: []string{"free", "pro"}, Roles: AuthRoles{Names: []string{"owner", "member"}, Admin: "owner", Default: "member"}}
	noKeys := BillingContext{Roles: ctx.Roles}
	free := BillingPlan{Name: "free"}
	pro := func(change func(*BillingPlan)) BillingPlan {
		p := BillingPlan{Name: "pro", Prices: []string{"pro_monthly"}}
		change(&p)
		return p
	}
	team := BillingPlan{Name: "team", Prices: []string{"team_monthly"}}
	decl := func(plans ...BillingPlan) BillingDecl { return BillingDecl{DefaultPlan: "free", Plans: plans} }
	withMeters := func(d BillingDecl, meters ...string) BillingDecl { d.Meters = meters; return d }
	many := make([]string, 17)
	for i := range many {
		many[i] = "meter_" + strings.Repeat("x", i+1)
	}
	for name, tc := range map[string]struct {
		d    BillingDecl
		ctx  BillingContext
		want string
	}{
		"setup bad pattern":      {decl(free, pro(func(p *BillingPlan) { p.SetupPrice = "a b" })), ctx, `the setup_price lookup key "a b" does not match`},
		"setup own price":        {decl(free, pro(func(p *BillingPlan) { p.SetupPrice = "pro_monthly" })), ctx, `the setup_price "pro_monthly" is also a price of plan "pro"`},
		"setup other price":      {decl(free, pro(func(p *BillingPlan) { p.SetupPrice = "team_monthly" }), team), ctx, `the setup_price "team_monthly" is also a price of plan "team"`},
		"setup on default":       {decl(BillingPlan{Name: "free", SetupPrice: "free_setup"}), ctx, "is the default plan, so it must have no setup_price"},
		"meters too many":        {withMeters(decl(free), many...), ctx, "meters has 17 names, and the limit is 16"},
		"meters repeat":          {withMeters(decl(free), "report_pages", "report_pages"), ctx, `meters lists "report_pages" more than once`},
		"meters bad pattern":     {withMeters(decl(free), "Report"), ctx, `meters: the name "Report" does not match`},
		"meters is a plan meter": {withMeters(decl(free, pro(func(p *BillingPlan) { p.Meter = "api_calls" })), "api_calls"), ctx, `meters: "api_calls" is also the meter of plan "pro"`},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.d.Validate(tc.ctx)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "Try: correct [billing]") {
				t.Fatalf("err = %v, want %q and a Try line", err, tc.want)
			}
		})
	}
	for name, tc := range map[string]struct {
		d   BillingDecl
		ctx BillingContext
	}{
		"two plans with one setup price": {decl(free, pro(func(p *BillingPlan) { p.SetupPrice = "setup_fee" }), BillingPlan{Name: "team", Prices: []string{"team_monthly"}, SetupPrice: "setup_fee"}), ctx},
		"meters with no apikeys module":  {withMeters(decl(free, pro(func(*BillingPlan) {})), "report_pages", "exports"), noKeys},
		"16 meters":                      {withMeters(decl(free), many[:16]...), ctx},
	} {
		t.Run(name, func(t *testing.T) {
			if err := tc.d.Validate(tc.ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBillingUnknownFieldsNameTheNewKeys(t *testing.T) {
	head := "[app]\nname = \"shop\"\nmodule = \"example.com/shop\"\n"
	for doc, want := range map[string]string{
		head + "[billing]\ncolor = \"blue\"\n":                       "(allowed: default_plan, trial_days, automatic_tax, allow_promotion_codes, meters, plans)",
		head + "[[billing.plans]]\nname = \"free\"\ncolor = \"x\"\n": "(allowed: name, prices, features, apikeys_plan, role, meter, setup_price)",
	} {
		_, err := Parse([]byte(doc))
		if err == nil || !strings.Contains(err.Error(), `unknown key "color"`) || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "Try:") {
			t.Errorf("Parse(%q) = %v, want %q", doc, err, want)
		}
	}
	doc := head + "[billing]\nmeters = [\"report_pages\"]\n[[billing.plans]]\nname = \"free\"\n[[billing.plans]]\nname = \"pro\"\nprices = [\"pro_monthly\"]\nsetup_price = \"pro_setup\"\n"
	c, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	d := c.BillingConfig()
	if strings.Join(d.Meters, ",") != "report_pages" || d.Plans[1].SetupPrice != "pro_setup" {
		t.Fatalf("decl = %#v", d)
	}
}

// billingRenderToday is the render of billingTOML before ADR 0052. A table
// with no new key keeps it byte for byte (section 7.4).
const billingRenderToday = `// Code generated by spinup. DO NOT EDIT.

package billing

import kitbilling "github.com/stopyellingatme/spinup/kit/x/billing"

// The plan names of [billing] in spinup.toml, lowest rank first.
const (
	PlanFree = "free"
	PlanPro  = "pro"
)

// The feature names of [billing] in spinup.toml. Pass them to Require and Has.
const (
	FeatureBasic  = "basic"
	FeatureExport = "export"
)

// Config is the [billing] table of spinup.toml. Change the table and run spinup g billing.
var Config = kitbilling.Config{
	DefaultPlan:  "free",
	TrialDays:    14,
	AutomaticTax: true,
	Plans: []kitbilling.Plan{
		{Name: "free", Features: []string{"basic"}, APIKeysPlan: "free"},
		{Name: "pro", Prices: []string{"pro_monthly", "pro_yearly"}, Features: []string{"basic", "export"}, APIKeysPlan: "pro", Meter: "api_calls"},
	},
}
`

func TestBillingRenderNewKeys(t *testing.T) {
	c := parseBilling(t, billingTOML)
	if got := string(RenderBillingFile(c.BillingConfig())); got != billingRenderToday {
		t.Fatalf("a table with no new key changed its render:\n%s", got)
	}
	doc := strings.Replace(billingTOML, "automatic_tax = true\n", "automatic_tax = true\nmeters = [\"report_pages\", \"exports\"]\n", 1) + "setup_price = \"pro_setup\"\n"
	c = parseBilling(t, doc)
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := string(RenderBillingFile(c.BillingConfig()))
	for _, want := range []string{
		`Meters:       []string{"report_pages", "exports"},`,
		`{Name: "pro", Prices: []string{"pro_monthly", "pro_yearly"}, Features: []string{"basic", "export"}, APIKeysPlan: "pro", Meter: "api_calls", SetupPrice: "pro_setup"}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("render lacks %q:\n%s", want, got)
		}
	}
}
