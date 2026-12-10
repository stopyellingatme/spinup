package sms

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/audit"
)

const commandUsage = "sms list [--tenant <id>] [--status <status>] [--limit <n>] | sms consent --tenant <id> --number <number> | sms prune --before <duration> | sms numbers [--tenant <id>] | sms numbers fail <order id> [--owned]"

// The limits of the list.
const (
	defaultListLimit = 50
	maxListLimit     = 1000
)

var listStatuses = []string{statusSending, statusSent, statusFailed, statusUnknown}

// Command returns the app command sms (section 12).
//
//	sms list [--tenant <id>] [--status <status>] [--limit <n>]
//	sms consent --tenant <id> --number <number>
//	sms prune --before <duration>
//	sms numbers [--tenant <id>]
//	sms numbers fail <order id> [--owned]
//
// No output holds a number of a person or a body. The lines of sms numbers hold
// the sender numbers of the tenants and never an order key (ADR 0054 section 9.1).
func (s *Service) Command() func(ctx context.Context, args []string) error {
	return func(ctx context.Context, args []string) error { return s.runCommand(ctx, args, os.Stdout) }
}

func commandError(action, why string) error {
	return fmt.Errorf("%s: %s.\nTry: %s", action, why, commandUsage)
}

func (s *Service) runCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return commandError("sms", "no action was given")
	}
	name, rest := args[0], args[1:]
	if name == "numbers" {
		return s.runNumbers(ctx, rest, out)
	}
	action := "sms " + name
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var (
		tenant         int64
		status, number string
		limit          int
		before         time.Duration
	)
	switch name {
	case "list":
		f.Int64Var(&tenant, "tenant", 0, "tenant ID")
		f.StringVar(&status, "status", "", "status")
		f.IntVar(&limit, "limit", defaultListLimit, "number of lines")
	case "consent":
		f.Int64Var(&tenant, "tenant", 0, "tenant ID")
		f.StringVar(&number, "number", "", "number")
	case "prune":
		f.DurationVar(&before, "before", 0, "age")
	default:
		return commandError("sms", "the action is not list, consent, prune, or numbers")
	}
	if err := f.Parse(rest); err != nil {
		return commandError(action, parseError(f, err))
	}
	if f.NArg() > 0 {
		return commandError(action, "an argument follows the flags, and the action takes flags only")
	}
	ctx = audit.WithActor(ctx, audit.Operator())
	switch name {
	case "list":
		switch {
		case tenant < 0:
			return commandError(action, "--tenant must be a positive tenant ID")
		case status != "" && !slices.Contains(listStatuses, status):
			return commandError(action, "--status is not one of "+strings.Join(listStatuses, ", "))
		case limit < 1 || limit > maxListLimit:
			return commandError(action, fmt.Sprintf("--limit is outside the range 1 to %d", maxListLimit))
		}
		return s.list(ctx, out, tenant, status, limit)
	case "consent":
		switch {
		case tenant <= 0:
			return commandError(action, "--tenant <id> is required and must be a positive tenant ID")
		case !numberPattern.MatchString(number):
			return commandError(action, "--number is required and must be a number in E.164 form, for example +15555550123")
		}
		return s.consentReport(ctx, out, tenant, number)
	default:
		if before <= 0 {
			return commandError(action, "--before <duration> is required and must be a positive age, for example 720h")
		}
		n, err := s.Prune(ctx, s.now().Add(-before))
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "pruned %d texts\n", n)
		return err
	}
}

// parseError names the flag of a parse error of f. It never holds the value or
// the text of an argument, because an argument can be a number of a person (4.3).
func parseError(f *flag.FlagSet, err error) string {
	text := err.Error()
	why := ""
	var names []string
	f.VisitAll(func(fl *flag.Flag) {
		names = append(names, "--"+fl.Name)
		switch {
		case text == "flag needs an argument: -"+fl.Name:
			why = "--" + fl.Name + " needs a value"
		case strings.HasSuffix(text, "for flag -"+fl.Name) || strings.Contains(text, " for flag -"+fl.Name+": "):
			why = "the value of --" + fl.Name + " does not parse"
		}
	})
	if why == "" {
		why = "a flag is not known, and the flags of this action are " + strings.Join(names, ", ")
	}
	return why
}

// timeText prints a time in UTC, or "-" for no time.
func timeText(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

// list prints one line for each text, newest first. With no tenant it lists the
// texts of each tenant, for an operator.
func (s *Service) list(ctx context.Context, out io.Writer, tenant int64, status string, limit int) error {
	rows, err := s.pool.Query(ctx, `SELECT id, tenant_id, status, error_code, provider_id, created_at, finished_at, pruned_at
FROM sms_messages WHERE ($1 = 0 OR tenant_id = $1) AND ($2 = '' OR status = $2) ORDER BY id DESC LIMIT $3`, tenant, status, limit)
	if err != nil {
		return dbError("list the texts", err)
	}
	var (
		id, tenantID         int64
		st, code, providerID string
		created              time.Time
		finished, pruned     *time.Time
	)
	_, err = pgx.ForEachRow(rows, []any{&id, &tenantID, &st, &code, &providerID, &created, &finished, &pruned}, func() error {
		if code == "" {
			code = "-"
		}
		if providerID == "" {
			providerID = "-"
		}
		_, err := fmt.Fprintf(out, "%d tenant=%d status=%s code=%s provider_id=%s created=%s finished=%s pruned=%s\n",
			id, tenantID, st, code, providerID, timeText(&created), timeText(finished), timeText(pruned))
		return err
	})
	if err != nil {
		return dbError("list the texts", err)
	}
	return nil
}

// consentReport prints the state and each ledger row of a number. It does not print the number.
func (s *Service) consentReport(ctx context.Context, out io.Writer, tenant int64, number string) error {
	st, err := s.Consent(ctx, s.pool, tenant, number)
	if err != nil {
		return err
	}
	entries, err := s.Ledger(ctx, s.pool, tenant, number)
	if err != nil {
		return err
	}
	state := "not allowed"
	if st.Allowed {
		state = "allowed"
	}
	last := "no row"
	if st.Kind != "" {
		last = st.Kind + " at " + timeText(&st.At)
	}
	if _, err := fmt.Fprintf(out, "state: %s (%s)\n", state, last); err != nil {
		return err
	}
	for _, e := range entries {
		ref := e.SourceRef
		if ref == "" {
			ref = "-"
		}
		if _, err := fmt.Fprintf(out, "%d %s source=%s ref=%s at=%s\n", e.ID, e.Kind, e.Source, ref, timeText(&e.At)); err != nil {
			return err
		}
	}
	return nil
}

// runNumbers runs sms numbers and sms numbers fail (ADR 0054 section 9.1).
func (s *Service) runNumbers(ctx context.Context, args []string, out io.Writer) error {
	ctx = audit.WithActor(ctx, audit.Operator())
	if len(args) > 0 && args[0] == "fail" {
		return s.runNumbersFail(ctx, args[1:], out)
	}
	const action = "sms numbers"
	f := flag.NewFlagSet("numbers", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var tenant int64
	f.Int64Var(&tenant, "tenant", 0, "tenant ID")
	if err := f.Parse(args); err != nil {
		return commandError(action, parseError(f, err))
	}
	if f.NArg() > 0 {
		return commandError(action, "an argument follows the flags, and the action takes flags only, or the word fail")
	}
	if tenant < 0 {
		return commandError(action, "--tenant must be a positive tenant ID")
	}
	list, err := s.listOrders(ctx, s.pool, tenant)
	if err != nil {
		return err
	}
	dash := func(v string) string {
		if v == "" {
			return "-"
		}
		return v
	}
	for _, o := range list {
		var routed *time.Time
		if !o.CallsRoutedAt.IsZero() {
			routed = &o.CallsRoutedAt
		}
		if _, err := fmt.Fprintf(out, "%d tenant=%d number=%s status=%s code=%s provider_id=%s calls_routed=%s created=%s updated=%s\n",
			o.ID, o.TenantID, o.Number, o.Status, dash(o.Code), dash(o.ProviderID), timeText(routed), timeText(&o.CreatedAt), timeText(&o.UpdatedAt)); err != nil {
			return err
		}
	}
	return nil
}

// runNumbersFail runs sms numbers fail <order id> [--owned] (ADR 0054 section 4.7).
func (s *Service) runNumbersFail(ctx context.Context, args []string, out io.Writer) error {
	const action = "sms numbers fail"
	f := flag.NewFlagSet("fail", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var owned bool
	f.BoolVar(&owned, "owned", false, "a person takes care of the number")
	var ids []string
	for {
		if err := f.Parse(args); err != nil {
			return commandError(action, parseError(f, err))
		}
		if f.NArg() == 0 {
			break
		}
		ids = append(ids, f.Arg(0))
		args = f.Args()[1:]
	}
	if len(ids) != 1 {
		return commandError(action, "the action needs one order ID")
	}
	id, err := strconv.ParseInt(ids[0], 10, 64)
	if err != nil || id <= 0 {
		return commandError(action, "the order ID is not a positive number")
	}
	if err := s.FailNumberOrder(ctx, id, owned); err != nil {
		// The error holds no value of the vendor (ADR 0050 section 4.3). The operator
		// reads the tag and the address of the number here (ADR 0054 section 4.7).
		var held *ownedNumberError
		if errors.As(err, &held) {
			if _, werr := fmt.Fprintf(out, "order %d: the account at the vendor has the number with tag=%q inbound_url=%q\n", id, held.tag, held.inboundURL); werr != nil {
				return werr
			}
		}
		return err
	}
	if _, err := fmt.Fprintf(out, "order %d: %s (%s)\n", id, OrderFailed, codeClosedByOperator); err != nil {
		return err
	}
	if owned {
		_, err = fmt.Fprintln(out, "A person takes care of the number: release the number in the console of the vendor, or give it to a tenant with SetNumber.")
	}
	return err
}
