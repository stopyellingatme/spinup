package billing

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/billing/stripe"
)

func (f *fixture) command(args ...string) (string, error) {
	f.t.Helper()
	var out bytes.Buffer
	err := f.svc.runCommand(f.t.Context(), args, &out)
	return out.String(), err
}

func TestCommandCheck(t *testing.T) {
	cfg := testConfig()
	cfg.Plans[1].Prices = []string{"pro_monthly", "pro_yearly", "pro_overage"}
	f := newFixture(t, fixtureOptions{cfg: &cfg})
	out, err := f.command("check")
	if err != nil {
		t.Fatalf("check: %v\n%s", err, out)
	}
	want := "ok    Stripe key\n" +
		"ok    price pro_monthly (price_pro_m, every 1 month, licensed)\n" +
		"ok    price pro_yearly (price_pro_y, every 1 year, licensed)\n" +
		"ok    price pro_overage (price_pro_o, every 1 month, metered)\n" +
		"ok    price team_monthly (price_team_m, every 1 month, metered)\n" +
		"warn  plan pro: no metered price has the interval and currency of pro_yearly, so Checkout refuses pro_yearly\n" +
		"warn  plan team: has a metered price but no meter, so no usage is reported\n" +
		"ok    meter api_calls (mtr_1)\n" +
		"ok    webhook secret (1 set)\n"
	if out != want {
		t.Fatalf("output =\n%s\nwant\n%s", out, want)
	}
}

func TestCommandCheckPlanWithMeterNeedsMeteredPrice(t *testing.T) {
	cfg := testConfig()
	cfg.Plans[1].Prices = []string{"pro_monthly", "pro_yearly"}
	f := newFixture(t, fixtureOptions{cfg: &cfg})
	out, err := f.command("check")
	if err == nil || !strings.Contains(err.Error(), "1 checks failed") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if want := "FAIL  plan pro: has the meter api_calls but no metered price. Add a metered price on that meter and declare its lookup key in prices\n"; !strings.Contains(out, want) {
		t.Fatalf("output has no %q:\n%s", want, out)
	}
}

func TestCommandCheckFailures(t *testing.T) {
	cfg := testConfig()
	cfg.Plans[2].Meter = "gone_meter"
	cfg.Plans[1].Prices = append(cfg.Plans[1].Prices, "pro_overage")
	f := newFixture(t, fixtureOptions{cfg: &cfg, opts: []Option{}})
	f.svc.secrets = nil
	f.fake.FailNext("/v1/balance", 401, "false")
	out, err := f.command("check")
	if err == nil || !strings.Contains(err.Error(), "4 checks failed") || !strings.Contains(err.Error(), "Try:") {
		t.Fatalf("err = %v", err)
	}
	for _, line := range []string{"FAIL  Stripe key: stripe GET /v1/balance failed (status 401)", "FAIL  price pro_gone: no active price has this lookup key",
		"FAIL  meter gone_meter: no meter has this event name", "FAIL  webhook secret: not set", "ok    price pro_monthly"} {
		if !strings.Contains(out, line) {
			t.Errorf("output has no %q:\n%s", line, out)
		}
	}
	if strings.Contains(out, "sk_test_billing") {
		t.Fatal("the output prints the key")
	}
}

func TestCommandStatusSyncReport(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	uid := f.user("ops@example.com", "")
	tenant := f.tenant(uid)
	id := strconv.FormatInt(tenant, 10)
	out, err := f.command("status", "--tenant", id)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("tenant\t%d\tops@example.com\ncustomer\tnone\nentitlement\tfree\tstatus=-\tfeatures=basic\n", tenant); out != want {
		t.Fatalf("status =\n%s\nwant\n%s", out, want)
	}
	if _, err := f.command("sync", "--tenant", id); err == nil || !strings.Contains(err.Error(), "no Stripe customer") || !strings.Contains(err.Error(), "Try:") {
		t.Fatalf("sync without a customer: %v", err)
	}
	sub := f.subscribe(tenant, "pro_monthly")
	customer := f.customer(tenant)
	out, err = f.command("sync", "--tenant="+id)
	if err != nil {
		t.Fatal(err)
	}
	if want := "synced tenant " + id + "\t" + customer + "\tplan=pro\n"; out != want {
		t.Fatalf("sync = %q, want %q", out, want)
	}
	out, err = f.command("status", "--tenant", id)
	if err != nil {
		t.Fatal(err)
	}
	end := testStart.Add(30 * 24 * time.Hour).Format(time.RFC3339)
	want := fmt.Sprintf("tenant\t%d\tops@example.com\ncustomer\t%s\nsubscription\t%s\tactive\tpro\tpro_monthly\tperiod_end=%s\tcancel_at_period_end=false\nentitlement\tpro\tstatus=active\tfeatures=basic,export\n", tenant, customer, sub, end)
	if out != want {
		t.Fatalf("status =\n%s\nwant\n%s", out, want)
	}
	k, _, _ := f.keys.Create(t.Context(), uid, apikeysInput())
	f.addUsage(k.ID, time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC), 2)
	f.addUsage(k.ID, time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC), 2)
	if out, err = f.command("report-usage"); err != nil || out != "sent 2 meter events\n" {
		t.Fatalf("report-usage = %q, %v", out, err)
	}
	if out, err = f.command("report-usage"); err != nil || out != "sent 0 meter events\n" {
		t.Fatalf("report-usage = %q, %v", out, err)
	}
}

func TestCommandUsage(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	for _, args := range [][]string{{}, {"nope"}, {"status"}, {"sync"}, {"status", "--tenant"}, {"status", "--tenant", "0"}, {"status", "--tenant", "x"},
		{"status", "--tenant", "5", "extra"}, {"status", "a@b.c"}, {"check", "extra"}, {"check", "--tenant", "5"}, {"report-usage", "--tenant", "5"}} {
		if _, err := f.command(args...); err == nil || !strings.Contains(err.Error(), "Try: "+commandUsage) {
			t.Errorf("%v: %v", args, err)
		}
	}
	// The old email argument names the new flag.
	if _, err := f.command("sync", "ops@example.com"); err == nil || !strings.Contains(err.Error(), "--tenant <id> in place of an email") {
		t.Errorf("sync with an email: %v", err)
	}
	for _, action := range []string{"status", "sync"} {
		if _, err := f.command(action, "--tenant", "999999"); !errors.Is(err, ErrTenantNotFound) || !strings.Contains(err.Error(), "Try:") {
			t.Errorf("%s of a missing tenant: %v", action, err)
		}
	}
	if f.svc.Command() == nil {
		t.Fatal("Command returned nil")
	}
}

func TestCommandCheckMeteredCycleMustMatchALicensedPrice(t *testing.T) {
	cfg := testConfig()
	cfg.Plans[1].Prices = []string{"pro_yearly", "pro_overage"}
	f := newFixture(t, fixtureOptions{cfg: &cfg})
	out, err := f.command("check")
	if err == nil {
		t.Fatalf("check passed:\n%s", out)
	}
	if want := "FAIL  plan pro: no metered price has the interval and currency of a licensed price."; !strings.Contains(out, want) {
		t.Fatalf("output has no %q:\n%s", want, out)
	}
}

// TestCommandCheckSetupPriceAndMeters checks the lines of ADR 0052 section 7.5.
func TestCommandCheckSetupPriceAndMeters(t *testing.T) {
	pages := stripe.Price{ID: "price_team_pages", LookupKey: "team_pages", Currency: "usd", UnitAmount: 2, Active: true, Type: "recurring",
		Recurring: &stripe.Recurring{Interval: "month", IntervalCount: 1, UsageType: "metered", Meter: "mtr_pages"}, Product: stripe.Product{ID: "prod_team", Name: "Team"}}
	meters := []stripe.Meter{{ID: "mtr_pages", EventName: "report_pages", DisplayName: "Pages", Status: "active"}, {ID: "mtr_exports", EventName: "exports", DisplayName: "Exports", Status: "active"}}
	config := func(meterNames ...string) *Config {
		cfg := setupConfig()
		cfg.Plans[1].Prices = []string{"pro_monthly", "pro_yearly", "pro_overage"}
		cfg.Plans[2].Prices = []string{"team_monthly", "team_pages"}
		cfg.Meters = meterNames
		return cfg
	}
	t.Run("pass", func(t *testing.T) {
		f := newFixture(t, fixtureOptions{cfg: config("report_pages", "exports"), prices: []stripe.Price{setupStripePrice(nil), pages}, meters: meters})
		out, err := f.command("check")
		if err != nil {
			t.Fatalf("check: %v\n%s", err, out)
		}
		for _, line := range []string{
			"ok    setup price pro_setup of plan pro (price_pro_setup, one_time, usd)\n",
			"ok    meter report_pages (mtr_pages)\n",
			"ok    meter exports (mtr_exports)\n",
			"warn  meter exports: no plan has a metered price on this meter, so Stripe counts the usage and bills nothing\n",
		} {
			if !strings.Contains(out, line) {
				t.Errorf("output has no %q:\n%s", line, out)
			}
		}
		if strings.Contains(out, "warn  meter report_pages") {
			t.Errorf("a meter with a metered price got a warn line:\n%s", out)
		}
	})
	for name, tc := range map[string]struct {
		prices []stripe.Price
		meters []stripe.Meter
		names  []string
		want   string
	}{
		"setup missing":  {nil, meters, nil, "FAIL  setup price pro_setup of plan pro: no active price has this lookup key"},
		"setup inactive": {[]stripe.Price{setupStripePrice(func(p *stripe.Price) { p.Active = false })}, meters, nil, "FAIL  setup price pro_setup of plan pro: no active price has this lookup key"},
		"setup recurring": {[]stripe.Price{setupStripePrice(func(p *stripe.Price) {
			p.Type, p.Recurring = "recurring", &stripe.Recurring{Interval: "month", IntervalCount: 1, UsageType: "licensed"}
		})}, meters, nil, "FAIL  setup price pro_setup of plan pro: the price has the type recurring, and a setup price must be one_time"},
		"setup currency": {[]stripe.Price{setupStripePrice(func(p *stripe.Price) { p.Currency = "eur" })}, meters, nil, "FAIL  setup price pro_setup of plan pro: the currency eur is not the currency usd of the price pro_monthly"},
		"meter missing":  {[]stripe.Price{setupStripePrice(nil)}, meters, []string{"gone_meter"}, "FAIL  meter gone_meter: no meter has this event name"},
		"meter inactive": {[]stripe.Price{setupStripePrice(nil)}, []stripe.Meter{{ID: "mtr_pages", EventName: "report_pages", Status: "inactive"}}, []string{"report_pages"}, "FAIL  meter report_pages: the meter is inactive, not active"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, fixtureOptions{cfg: config(tc.names...), prices: append(tc.prices, pages), meters: tc.meters})
			out, err := f.command("check")
			if err == nil || !strings.Contains(err.Error(), "1 checks failed") || !strings.Contains(err.Error(), "Try:") {
				t.Fatalf("err = %v\n%s", err, out)
			}
			if !strings.Contains(out, tc.want+"\n") {
				t.Fatalf("output has no %q:\n%s", tc.want, out)
			}
		})
	}
}
