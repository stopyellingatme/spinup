package auth

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode"
)

const userCommandUsage = "user create --email E --role R --password-stdin [--reason TEXT] | user set-role --email E --role R [--tenant ID] [--reason TEXT] | user set-operator --email E [--off] [--reason TEXT] | user add-member --email E --tenant ID --role R [--reason TEXT] | user remove-member --email E --tenant ID [--reason TEXT] | user list | user backfill"

// UserCommand returns the operator command for accounts, memberships, roles,
// and the operator mark. Register it with app.WithCommand("user", auth.UserCommand(a)).
//
// The command gives the operator to the event sink (auth.WithEvents) as
// Event.Actor "operator:<login>", where the login is SUDO_USER, then USER, then
// unknown. The --reason flag of each action that changes data becomes Event.Reason.
func UserCommand(a *Auth) func(ctx context.Context, args []string) error {
	return func(ctx context.Context, args []string) error {
		return runUserCommand(ctx, a, args, os.Stdin, os.Stdout)
	}
}

func runUserCommand(ctx context.Context, a *Auth, args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return userCommandError("user", "no action was given", userCommandUsage)
	}
	switch args[0] {
	case "create":
		return createUserCommand(ctx, a, args[1:], in, out)
	case "set-role":
		return setUserRoleCommand(ctx, a, args[1:], out)
	case "set-operator":
		return setOperatorCommand(ctx, a, args[1:], out)
	case "add-member":
		return addMemberCommand(ctx, a, args[1:], out)
	case "remove-member":
		return removeMemberCommand(ctx, a, args[1:], out)
	case "list":
		return listUsersCommand(ctx, a, args[1:], out)
	case "backfill":
		return backfillRolesCommand(ctx, a, args[1:], out)
	default:
		return userCommandError("user", fmt.Sprintf("unknown action %q. Available actions: create, set-role, set-operator, add-member, remove-member, list, backfill", args[0]), userCommandUsage)
	}
}

func createUserCommand(ctx context.Context, a *Auth, args []string, in io.Reader, out io.Writer) error {
	flags := newUserFlagSet("create")
	email := flags.String("email", "", "account email")
	role := flags.String("role", "", "declared role")
	passwordStdin := flags.Bool("password-stdin", false, "read the password from standard input")
	reason := flags.String("reason", "", "why the account is created")
	if err := parseUserFlags(flags, args); err != nil {
		return userCommandError("user create", "invalid flags", "user create --email a@b.c --role staff --password-stdin")
	}
	if flags.NArg() != 0 {
		return userCommandError("user create", "unexpected arguments", "user create --email a@b.c --role staff --password-stdin")
	}
	if *email == "" {
		return userCommandError("user create", "--email is required", "user create --email a@b.c --role staff --password-stdin")
	}
	if *role == "" {
		return userCommandError("user create", "--role is required. Declared roles: "+declaredRoles(a), "user create --email a@b.c --role "+a.Roles().Default+" --password-stdin")
	}
	if err := a.checkRole(*role); err != nil {
		return fmt.Errorf("user create: %w", err)
	}
	if !*passwordStdin {
		return userCommandError("user create", "--password-stdin is required", "user create --email a@b.c --role "+*role+" --password-stdin")
	}
	password, err := readUserPassword(in)
	if err != nil {
		return fmt.Errorf("user create: cannot read the password from standard input: %w\nTry: provide the password through --password-stdin", err)
	}
	user, err := a.CreateUser(withOperator(ctx, operatorEmail(os.Getenv), *reason), *email, password, *role)
	if err != nil {
		return fmt.Errorf("user create: %w", err)
	}
	return writeUserCommand(out, "user create", "created "+user.Email+"\t"+user.Role+"\n")
}

func setUserRoleCommand(ctx context.Context, a *Auth, args []string, out io.Writer) error {
	const example = "user set-role --email a@b.c --role staff [--tenant 12]"
	flags := newUserFlagSet("set-role")
	email := flags.String("email", "", "account email")
	role := flags.String("role", "", "declared role")
	tenant := flags.Int64("tenant", 0, "tenant ID of the membership")
	reason := flags.String("reason", "", "why the role changes")
	if err := parseUserFlags(flags, args); err != nil {
		return userCommandError("user set-role", "invalid flags", example)
	}
	if flags.NArg() != 0 {
		return userCommandError("user set-role", "unexpected arguments", example)
	}
	if *email == "" {
		return userCommandError("user set-role", "--email is required", example)
	}
	if *role == "" {
		return userCommandError("user set-role", "--role is required. Declared roles: "+declaredRoles(a), "user set-role --email a@b.c --role "+a.Roles().Default)
	}
	if err := checkTenantFlag("user set-role", flags, *tenant, false, example); err != nil {
		return err
	}
	ctx = withOperator(ctx, operatorEmail(os.Getenv), *reason)
	var err error
	if *tenant == 0 {
		err = a.SetRole(ctx, *email, *role)
	} else {
		err = a.SetMemberRole(ctx, *tenant, *email, *role)
	}
	if err != nil {
		return fmt.Errorf("user set-role: %w", err)
	}
	return writeUserCommand(out, "user set-role", "updated "+*email+"\t"+*role+"\n")
}

func setOperatorCommand(ctx context.Context, a *Auth, args []string, out io.Writer) error {
	const example = "user set-operator --email a@b.c [--off]"
	flags := newUserFlagSet("set-operator")
	email := flags.String("email", "", "account email")
	off := flags.Bool("off", false, "take the operator mark away")
	reason := flags.String("reason", "", "why the mark changes")
	if err := parseUserFlags(flags, args); err != nil {
		return userCommandError("user set-operator", "invalid flags", example)
	}
	if flags.NArg() != 0 {
		return userCommandError("user set-operator", "unexpected arguments", example)
	}
	if *email == "" {
		return userCommandError("user set-operator", "--email is required", example)
	}
	if err := a.SetOperator(withOperator(ctx, operatorEmail(os.Getenv), *reason), *email, !*off); err != nil {
		return fmt.Errorf("user set-operator: %w", err)
	}
	state := "on"
	if *off {
		state = "off"
	}
	normalized, _ := normalizeEmail(*email)
	return writeUserCommand(out, "user set-operator", "operator "+state+" "+normalized+"\n")
}

func addMemberCommand(ctx context.Context, a *Auth, args []string, out io.Writer) error {
	const example = "user add-member --email a@b.c --tenant 12 --role staff"
	flags := newUserFlagSet("add-member")
	email := flags.String("email", "", "account email")
	tenant := flags.Int64("tenant", 0, "tenant ID")
	role := flags.String("role", "", "declared role")
	reason := flags.String("reason", "", "why the account joins the tenant")
	if err := parseUserFlags(flags, args); err != nil {
		return userCommandError("user add-member", "invalid flags", example)
	}
	if flags.NArg() != 0 {
		return userCommandError("user add-member", "unexpected arguments", example)
	}
	if *email == "" {
		return userCommandError("user add-member", "--email is required", example)
	}
	if err := checkTenantFlag("user add-member", flags, *tenant, true, example); err != nil {
		return err
	}
	if *role == "" {
		return userCommandError("user add-member", "--role is required. Declared roles: "+declaredRoles(a), "user add-member --email a@b.c --tenant 12 --role "+a.Roles().Default)
	}
	if err := a.checkRole(*role); err != nil {
		return fmt.Errorf("user add-member: %w", err)
	}
	if err := a.AddMember(withOperator(ctx, operatorEmail(os.Getenv), *reason), *tenant, *email, *role); err != nil {
		return fmt.Errorf("user add-member: %w", err)
	}
	normalized, _ := normalizeEmail(*email)
	return writeUserCommand(out, "user add-member", fmt.Sprintf("added %s to tenant %d\t%s\n", normalized, *tenant, *role))
}

func removeMemberCommand(ctx context.Context, a *Auth, args []string, out io.Writer) error {
	const example = "user remove-member --email a@b.c --tenant 12"
	flags := newUserFlagSet("remove-member")
	email := flags.String("email", "", "account email")
	tenant := flags.Int64("tenant", 0, "tenant ID")
	reason := flags.String("reason", "", "why the account leaves the tenant")
	if err := parseUserFlags(flags, args); err != nil {
		return userCommandError("user remove-member", "invalid flags", example)
	}
	if flags.NArg() != 0 {
		return userCommandError("user remove-member", "unexpected arguments", example)
	}
	if *email == "" {
		return userCommandError("user remove-member", "--email is required", example)
	}
	if err := checkTenantFlag("user remove-member", flags, *tenant, true, example); err != nil {
		return err
	}
	if err := a.RemoveMember(withOperator(ctx, operatorEmail(os.Getenv), *reason), *tenant, *email); err != nil {
		return fmt.Errorf("user remove-member: %w", err)
	}
	normalized, _ := normalizeEmail(*email)
	return writeUserCommand(out, "user remove-member", fmt.Sprintf("removed %s from tenant %d\n", normalized, *tenant))
}

// checkTenantFlag checks the --tenant flag. A flag that is set must hold a
// positive ID. With required, the flag must be set.
func checkTenantFlag(action string, flags *flag.FlagSet, tenant int64, required bool, example string) error {
	set := false
	flags.Visit(func(f *flag.Flag) { set = set || f.Name == "tenant" })
	switch {
	case !set && required:
		return userCommandError(action, "--tenant is required. Run \"user list\" to see the tenant IDs", example)
	case set && tenant <= 0:
		return userCommandError(action, "--tenant must be a positive tenant ID", example)
	}
	return nil
}

// listUsersCommand prints one line for each membership of each account: the
// email, the operator mark, the tenant ID, the tenant name, and the stored
// role. An account with no membership gets one line with no tenant.
func listUsersCommand(ctx context.Context, a *Auth, args []string, out io.Writer) error {
	if len(args) != 0 {
		return userCommandError("user list", "unexpected arguments", "user list")
	}
	users, err := a.ListUsers(ctx)
	if err != nil {
		return fmt.Errorf("user list: %w", err)
	}
	for _, user := range users {
		mark := "-"
		if user.Operator {
			mark = "operator"
		}
		list, err := a.memberships(ctx, user.ID)
		if err != nil {
			return fmt.Errorf("user list: %w", err)
		}
		if len(list) == 0 {
			if err := writeUserCommand(out, "user list", user.Email+"\t"+mark+"\t-\t-\t(none)\n"); err != nil {
				return err
			}
		}
		for _, m := range list {
			line := fmt.Sprintf("%s\t%s\t%d\t%s\t%s\n", user.Email, mark, m.ID, listedName(m.Name), a.listedRole(m))
			if err := writeUserCommand(out, "user list", line); err != nil {
				return err
			}
		}
	}
	return nil
}

func backfillRolesCommand(ctx context.Context, a *Auth, args []string, out io.Writer) error {
	if len(args) != 0 {
		return userCommandError("user backfill", "unexpected arguments", "user backfill")
	}
	count, err := a.BackfillRoles(withOperator(ctx, operatorEmail(os.Getenv), ""))
	if err != nil {
		return fmt.Errorf("user backfill: %w", err)
	}
	return writeUserCommand(out, "user backfill", fmt.Sprintf("backfilled %d accounts\n", count))
}

func newUserFlagSet(name string) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	return flags
}

func parseUserFlags(flags *flag.FlagSet, args []string) error {
	return flags.Parse(args)
}

func readUserPassword(in io.Reader) (string, error) {
	password, err := io.ReadAll(in)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(strings.TrimSuffix(string(password), "\n"), "\r"), nil
}

func declaredRoles(a *Auth) string {
	return strings.Join(a.Roles().Names, ", ")
}

// listedRole shows the stored role of m. An empty role shows the role that it
// resolves to (ADR 0043 section 2.3) with the mark "(default)". A role that the
// app no longer declares gets the mark "(undeclared)".
func (a *Auth) listedRole(m Membership) string {
	switch {
	case m.Role == "":
		return a.memberRole("", m.Personal) + " (default)"
	case !a.roles.Valid(m.Role):
		return m.Role + " (undeclared)"
	default:
		return m.Role
	}
}

// listedName quotes a tenant name with a tab, a line break, or another control
// character, so each membership stays on one line.
func listedName(name string) string {
	if strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return strconv.Quote(name)
	}
	return name
}

func writeUserCommand(out io.Writer, action, text string) error {
	if _, err := io.WriteString(out, text); err != nil {
		return fmt.Errorf("%s: cannot write output: %w\nTry: check standard output and retry", action, err)
	}
	return nil
}

func userCommandError(action, why, try string) error {
	return fmt.Errorf("%s: %s.\nTry: %s", action, why, try)
}
