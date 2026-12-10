package billing

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/x/billing/stripe"
)

const commandUsage = "billing check | billing status --tenant <id> | billing sync --tenant <id> | billing report-usage"

// Command returns the noninteractive operator command "billing" (ADR 0032
// section 14). The actions status and sync take --tenant <id> (ADR 0043 section 12.4).
func (s *Service) Command() func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error { return s.runCommand(ctx, args, os.Stdout) }
}

func commandError(action, why string) error {
	return fmt.Errorf("%s: %s.\nTry: %s", action, why, commandUsage)
}

func (s *Service) runCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return commandError("billing", "no action was given")
	}
	name, rest := args[0], args[1:]
	action := "billing " + name
	switch name {
	case "check", "report-usage", "status", "sync":
	default:
		return commandError("billing", fmt.Sprintf("unknown action %q", name))
	}
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var tenant int64
	if name == "status" || name == "sync" {
		f.Int64Var(&tenant, "tenant", 0, "tenant ID")
	}
	if err := f.Parse(rest); err != nil {
		return commandError(action, err.Error())
	}
	if f.NArg() > 0 {
		why := "unexpected argument " + f.Arg(0)
		if strings.Contains(f.Arg(0), "@") {
			why += ": the action takes --tenant <id> in place of an email, and user list shows the tenant IDs"
		}
		return commandError(action, why)
	}
	if name == "status" || name == "sync" {
		if tenant <= 0 {
			return commandError(action, "--tenant <id> is required and must be a positive tenant ID")
		}
	}
	ctx = audit.WithActor(ctx, audit.Operator())
	var text string
	var err error
	switch name {
	case "check":
		return s.check(ctx, out)
	case "status":
		text, err = s.status(ctx, tenant)
	case "sync":
		text, err = s.syncTenant(ctx, tenant)
	case "report-usage":
		var n int
		n, err = s.reportUsage(ctx)
		text = fmt.Sprintf("sent %d meter events\n", n)
		if err != nil {
			_, _ = io.WriteString(out, text)
		}
	}
	if err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	if _, err := io.WriteString(out, text); err != nil {
		return commandError(action, "cannot write the output: "+err.Error())
	}
	return nil
}

// firstLine returns the first line of an error, without its Try: line.
func firstLine(err error) string {
	line, _, _ := strings.Cut(err.Error(), "\n")
	return line
}

// check prints one line for each check and fails when a check fails.
func (s *Service) check(ctx context.Context, out io.Writer) error {
	failed := 0
	line := func(ok bool, format string, args ...any) {
		state := "ok  "
		if !ok {
			state = "FAIL"
			failed++
		}
		_, _ = fmt.Fprintf(out, "%s  %s\n", state, fmt.Sprintf(format, args...))
	}
	if s.client == nil {
		line(false, "Stripe key: STRIPE_SECRET_KEY is not set")
		return fmt.Errorf("billing check: %d checks failed.\nTry: set STRIPE_SECRET_KEY, then run billing check again", failed)
	}
	if err := s.client.CheckKey(ctx); err != nil {
		line(false, "Stripe key: %s", firstLine(err))
	} else {
		line(true, "Stripe key")
	}
	keys := s.cfg.lookupKeys()
	// The plan prices and the setup prices come from one price list.
	var prices []stripe.Price
	pricesRead := false
	if all := s.cfg.catalogKeys(); len(all) > 0 {
		var err error
		prices, err = s.listPrices(ctx, all)
		if err != nil {
			line(false, "prices: %s", firstLine(err))
		} else {
			pricesRead = true
			for _, key := range keys {
				i := slices.IndexFunc(prices, func(p stripe.Price) bool { return p.LookupKey == key })
				switch {
				case i < 0:
					line(false, "price %s: no active price has this lookup key", key)
				case prices[i].Recurring == nil:
					line(false, "price %s: the price is not recurring", key)
				default:
					line(true, "price %s (%s, every %d %s, %s)", key, prices[i].ID, prices[i].Recurring.IntervalCount, prices[i].Recurring.Interval, usageType(prices[i].Recurring.UsageType))
				}
			}
			for _, p := range s.cfg.Plans {
				hasMetered := slices.ContainsFunc(prices, func(price stripe.Price) bool {
					return slices.Contains(p.Prices, price.LookupKey) && isMetered(price)
				})
				var metered, licensed []stripe.Price
				for _, price := range prices {
					switch {
					case !slices.Contains(p.Prices, price.LookupKey) || price.Recurring == nil:
					case isMetered(price):
						metered = append(metered, price)
					default:
						licensed = append(licensed, price)
					}
				}
				matches := func(l stripe.Price) bool {
					return slices.ContainsFunc(metered, func(m stripe.Price) bool { return sameCycle(l, m) })
				}
				if len(metered) > 0 && len(licensed) > 0 {
					if !slices.ContainsFunc(licensed, matches) {
						line(false, "plan %s: no metered price has the interval and currency of a licensed price. Checkout refuses the plan. Add a metered price with the same interval and currency", p.Name)
					} else {
						for _, l := range licensed {
							if !matches(l) {
								_, _ = fmt.Fprintf(out, "warn  plan %s: no metered price has the interval and currency of %s, so Checkout refuses %s\n", p.Name, l.LookupKey, l.LookupKey)
							}
						}
					}
				}
				switch {
				case p.Meter != "" && !hasMetered:
					line(false, "plan %s: has the meter %s but no metered price. Add a metered price on that meter and declare its lookup key in prices", p.Name, p.Meter)
				case p.Meter == "" && hasMetered:
					_, _ = fmt.Fprintf(out, "warn  plan %s: has a metered price but no meter, so no usage is reported\n", p.Name)
				}
			}
			s.checkSetupPrices(prices, line)
		}
	}
	var meters []string
	for _, p := range s.cfg.Plans {
		if p.Meter != "" && !slices.Contains(meters, p.Meter) {
			meters = append(meters, p.Meter)
		}
	}
	meters = append(meters, s.cfg.Meters...)
	if len(meters) > 0 {
		list, err := s.client.ListMeters(ctx)
		if err != nil {
			line(false, "meters: %s", firstLine(err))
		} else {
			for _, name := range meters {
				i := slices.IndexFunc(list, func(m stripe.Meter) bool { return m.EventName == name })
				switch {
				case i < 0:
					line(false, "meter %s: no meter has this event name", name)
				case list[i].Status != "active":
					line(false, "meter %s: the meter is %s, not active", name, list[i].Status)
				default:
					line(true, "meter %s (%s)", name, list[i].ID)
					// A meter of the app with no metered price bills nothing (ADR 0052 section 7.5).
					if pricesRead && slices.Contains(s.cfg.Meters, name) && !s.meterHasPrice(prices, list[i].ID) {
						_, _ = fmt.Fprintf(out, "warn  meter %s: no plan has a metered price on this meter, so Stripe counts the usage and bills nothing\n", name)
					}
				}
			}
		}
	}
	if len(s.secrets) == 0 {
		line(false, "webhook secret: not set")
	} else {
		line(true, "webhook secret (%d set)", len(s.secrets))
	}
	if failed > 0 {
		return fmt.Errorf("billing check: %d checks failed.\nTry: fix the failed items in the Stripe Dashboard or the secrets, then run billing check again", failed)
	}
	return nil
}

// checkSetupPrices prints one line for each plan with a setup price (ADR 0052
// section 7.5). The price must be active and one-time, and it must have the
// currency of each price of the plan.
func (s *Service) checkSetupPrices(prices []stripe.Price, line func(bool, string, ...any)) {
	byKey := func(key string) (stripe.Price, bool) {
		i := slices.IndexFunc(prices, func(p stripe.Price) bool { return p.LookupKey == key })
		if i < 0 {
			return stripe.Price{}, false
		}
		return prices[i], true
	}
	for _, p := range s.cfg.Plans {
		if p.SetupPrice == "" {
			continue
		}
		label := fmt.Sprintf("setup price %s of plan %s", p.SetupPrice, p.Name)
		setup, ok := byKey(p.SetupPrice)
		switch {
		case !ok || !setup.Active:
			line(false, "%s: no active price has this lookup key", label)
			continue
		case setup.Type != "one_time" || setup.Recurring != nil:
			kind := setup.Type
			if kind == "" {
				kind = "recurring"
			}
			line(false, "%s: the price has the type %s, and a setup price must be one_time", label, kind)
			continue
		}
		other := ""
		for _, key := range p.Prices {
			if price, ok := byKey(key); ok && price.Currency != setup.Currency {
				other = fmt.Sprintf("the currency %s is not the currency %s of the price %s", setup.Currency, price.Currency, key)
				break
			}
		}
		if other != "" {
			line(false, "%s: %s", label, other)
			continue
		}
		line(true, "%s (%s, one_time, %s)", label, setup.ID, setup.Currency)
	}
}

// meterHasPrice reports whether a declared plan price is a metered price on the meter.
func (s *Service) meterHasPrice(prices []stripe.Price, meterID string) bool {
	declared := s.cfg.lookupKeys()
	return slices.ContainsFunc(prices, func(p stripe.Price) bool {
		return isMetered(p) && p.Recurring.Meter == meterID && slices.Contains(declared, p.LookupKey)
	})
}

func usageType(t string) string {
	if t == "" {
		return "licensed"
	}
	return t
}

// tenantName returns the name of the tenant, or ErrTenantNotFound.
func (s *Service) tenantName(ctx context.Context, id int64) (string, error) {
	var name string
	err := s.pool.QueryRow(ctx, `SELECT name FROM tenants WHERE id=$1`, id).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrTenantNotFound
	}
	if err != nil {
		return "", fmt.Errorf("billing: cannot find the tenant: %w\nTry: check the database connection", err)
	}
	return name, nil
}

func formatTime(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

// status prints the customer, the subscriptions, and the entitlement of the tenant.
func (s *Service) status(ctx context.Context, id int64) (string, error) {
	name, err := s.tenantName(ctx, id)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	customer, err := s.customerOf(ctx, id)
	if err != nil {
		return "", fmt.Errorf("billing: cannot read the customer: %w\nTry: check the database connection", err)
	}
	if customer == "" {
		customer = "none"
	}
	fmt.Fprintf(&b, "tenant\t%d\t%s\n", id, name)
	fmt.Fprintf(&b, "customer\t%s\n", customer)
	rows, err := s.pool.Query(ctx, `SELECT id, status, plan, price_lookup_key, current_period_end, cancel_at_period_end FROM billing_subscriptions WHERE tenant_id=$1 ORDER BY id`, id)
	if err != nil {
		return "", fmt.Errorf("billing: cannot read the subscriptions: %w\nTry: check the database connection", err)
	}
	type subRow struct {
		id, status, plan, key string
		end                   *time.Time
		cancel                bool
	}
	subs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (subRow, error) {
		var r subRow
		err := row.Scan(&r.id, &r.status, &r.plan, &r.key, &r.end, &r.cancel)
		return r, err
	})
	if err != nil {
		return "", fmt.Errorf("billing: cannot read the subscriptions: %w\nTry: check the database connection", err)
	}
	for _, r := range subs {
		plan := r.plan
		if plan == "" {
			plan = "-"
		}
		fmt.Fprintf(&b, "subscription\t%s\t%s\t%s\t%s\tperiod_end=%s\tcancel_at_period_end=%t\n", r.id, r.status, plan, r.key, formatTime(r.end), r.cancel)
	}
	e, err := s.Entitlement(ctx, id)
	if err != nil {
		return "", err
	}
	status := e.Status
	if status == "" {
		status = "-"
	}
	fmt.Fprintf(&b, "entitlement\t%s\tstatus=%s\tfeatures=%s\n", e.Plan, status, strings.Join(e.Features, ","))
	return b.String(), nil
}

// syncTenant runs Sync for the customer of the tenant.
func (s *Service) syncTenant(ctx context.Context, id int64) (string, error) {
	if _, err := s.tenantName(ctx, id); err != nil {
		return "", err
	}
	customer, err := s.customerOf(ctx, id)
	if err != nil {
		return "", fmt.Errorf("billing: cannot read the customer: %w\nTry: check the database connection", err)
	}
	if customer == "" {
		return "", errors.New("billing: the tenant has no Stripe customer.\nTry: subscribe on /pricing first, or check the tenant ID with user list")
	}
	if err := s.Sync(ctx, customer); err != nil {
		return "", err
	}
	e, err := s.Entitlement(ctx, id)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("synced tenant %d\t%s\tplan=%s\n", id, customer, e.Plan), nil
}
