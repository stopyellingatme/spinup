package apikeys

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stopyellingatme/spinup/kit/audit"
)

const commandUsage = "apikeys list [--tenant <id>] [--json] | apikeys create <email> [--tenant <id>] --name <name> [--scope read|write] [--role <role>] [--expires-days n] | apikeys revoke <id> | apikeys plan <plan> --tenant <id> | apikeys usage --tenant <id> [--days 30] [--json] | apikeys prune --days <n> --yes"

// Command returns the noninteractive operator command. The actions that work on
// the plan or the usage of a tenant take --tenant <id> (ADR 0043 section 9.6).
// create makes a key of the user with the email. With no --tenant, the key is in
// the personal tenant of the user.
func (s *Store) Command() func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error { return s.runCommand(ctx, args, os.Stdout) }
}
func commandError(action, why string) error {
	return fmt.Errorf("%s: %s.\nTry: %s", action, why, commandUsage)
}
func (s *Store) commandUser(ctx context.Context, email string) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, "SELECT id FROM users WHERE email=$1", strings.ToLower(strings.TrimSpace(email))).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrUserNotFound
	}
	if err != nil {
		return 0, storeFailure("find the user", err)
	}
	return id, nil
}

// commandTenant checks that the tenant exists.
func (s *Store) commandTenant(ctx context.Context, id int64) error {
	var exists bool
	if err := s.pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM tenants WHERE id=$1)", id).Scan(&exists); err != nil {
		return storeFailure("find the tenant", err)
	}
	if !exists {
		return ErrTenantNotFound
	}
	return nil
}

// parseArgs parses the flags of f and returns the positional arguments. A flag
// can come before or after a positional argument.
func parseArgs(f *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := f.Parse(args); err != nil {
			return nil, err
		}
		if f.NArg() == 0 {
			return positional, nil
		}
		positional = append(positional, f.Arg(0))
		args = f.Args()[1:]
	}
}

func (s *Store) runCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return commandError("apikeys", "no action was given")
	}
	name := args[0]
	args = args[1:]
	action := "apikeys " + name
	want := 0
	switch name {
	case "list", "usage", "prune":
	case "create", "revoke", "plan":
		want = 1
	default:
		return commandError("apikeys", fmt.Sprintf("unknown action %q", name))
	}
	ctx = audit.WithActor(ctx, audit.Operator())
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var keyName, scope, role string
	var asJSON, yes bool
	var days, expires int
	var tenant int64
	switch name {
	case "list":
		f.Int64Var(&tenant, "tenant", 0, "tenant ID")
		f.BoolVar(&asJSON, "json", false, "JSON output")
	case "create":
		f.Int64Var(&tenant, "tenant", 0, "tenant ID")
		f.StringVar(&keyName, "name", "", "key name")
		f.StringVar(&scope, "scope", "read", "scope")
		f.StringVar(&role, "role", "", "key role")
		f.IntVar(&expires, "expires-days", 0, "expiry")
	case "plan":
		f.Int64Var(&tenant, "tenant", 0, "tenant ID")
	case "usage":
		f.Int64Var(&tenant, "tenant", 0, "tenant ID")
		f.IntVar(&days, "days", 30, "days")
		f.BoolVar(&asJSON, "json", false, "JSON output")
	case "prune":
		f.IntVar(&days, "days", 0, "days")
		f.BoolVar(&yes, "yes", false, "confirm")
	}
	positional, err := parseArgs(f, args)
	if err != nil {
		return commandError(action, err.Error())
	}
	if len(positional) < want {
		return commandError(action, "missing required argument")
	}
	if len(positional) > want {
		return commandError(action, "unexpected argument "+positional[want])
	}
	tenantSet := false
	f.Visit(func(fl *flag.Flag) { tenantSet = tenantSet || fl.Name == "tenant" })
	if (name == "plan" || name == "usage") && !tenantSet {
		return commandError(action, "--tenant is required")
	}
	if tenantSet && tenant <= 0 {
		return commandError(action, "--tenant must be a positive tenant ID")
	}
	if name == "create" {
		if keyName == "" {
			return commandError(action, "--name is required")
		}
		if expires < 0 || expires > 365 {
			return commandError(action, "--expires-days must be 0 to 365")
		}
		if err := validateCreate(CreateInput{Name: keyName, Scope: Scope(scope), ExpiresIn: time.Duration(expires) * 24 * time.Hour}); err != nil {
			return commandError(action, err.Error())
		}
	}
	if name == "prune" && !yes {
		return commandError(action, "--yes is required")
	}
	if (name == "prune" || name == "usage") && (days < 1 || days > 100000) {
		return commandError(action, "--days must be 1 to 100000")
	}
	var value any
	var text string
	switch name {
	case "list":
		var accounts []Account
		if tenant != 0 {
			var a Account
			a, err = s.account(ctx, tenant)
			accounts = []Account{a}
		} else {
			accounts, err = s.Accounts(ctx)
		}
		value = accounts
		for _, a := range accounts {
			text += fmt.Sprintf("%d\t%s\t%s\t%d\t%d\n", a.TenantID, a.Name, a.Plan, len(a.Keys), a.Today)
		}
	case "create":
		var id int64
		id, err = s.commandUser(ctx, positional[0])
		if err == nil {
			var token string
			_, token, err = s.Create(ctx, id, CreateInput{TenantID: tenant, Role: role, Name: keyName, Scope: Scope(scope), ExpiresIn: time.Duration(expires) * 24 * time.Hour})
			text = token + "\nThis token cannot be shown again.\n"
		}
	case "revoke":
		var id int64
		id, err = strconv.ParseInt(positional[0], 10, 64)
		if err != nil || id <= 0 {
			return commandError(action, "the ID must be a positive integer")
		}
		err = s.Revoke(ctx, 0, 0, id)
		text = "revoked " + positional[0] + "\n"
	case "plan":
		err = s.SetPlan(ctx, tenant, positional[0])
		text = fmt.Sprintf("updated tenant %d\t%s\n", tenant, positional[0])
	case "usage":
		err = s.commandTenant(ctx, tenant)
		if err == nil {
			var usage []UsageDay
			usage, err = s.Usage(ctx, tenant, days)
			value = usage
			for _, u := range usage {
				text += fmt.Sprintf("%s\t%d\t%d\n", u.Day, u.KeyID, u.Count)
			}
		}
	case "prune":
		var count int64
		count, err = s.Prune(ctx, time.Duration(days)*24*time.Hour)
		text = fmt.Sprintf("pruned %d rows\n", count)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	if asJSON {
		if err = json.NewEncoder(out).Encode(value); err != nil {
			return commandError(action, "cannot write JSON: "+err.Error())
		}
		return nil
	}
	if _, err = io.WriteString(out, text); err != nil {
		return commandError(action, "cannot write output: "+err.Error())
	}
	return nil
}
