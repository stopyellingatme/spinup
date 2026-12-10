package tenants

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stopyellingatme/spinup/kit/audit"
)

const commandUsage = "tenants status --tenant <id> | tenants mark --tenant <id> --reason <text> [--now --i-know] | tenants cancel --tenant <id> --reason <text> | tenants skip-hook --tenant <id> --hook <name> --reason <text> --i-know | tenants export --tenant <id> --out <file> --reason <text> | tenants replay-deletions --file <path>"

// Command returns the app command. Mount it with app.WithCommand("tenants", s.Command()).
func (s *Service) Command() func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error { return s.runCommand(ctx, args, os.Stdout) }
}

func commandError(why string) error {
	return fmt.Errorf("tenants: cannot run the command because %s\nTry: %s", why, commandUsage)
}
func commandOutputError() error {
	return errors.New("tenants: cannot write the command output\nTry: check the output destination")
}

func (s *Service) runCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return commandError("the action is missing")
	}
	action := args[0]
	f := flag.NewFlagSet("tenants", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var id int64
	var reason, hook, path string
	var now, know bool
	switch action {
	case "status", "mark", "cancel", "skip-hook", "export":
		f.Int64Var(&id, "tenant", 0, "the tenant ID")
	case "replay-deletions":
		f.StringVar(&path, "file", "", "the delete list path")
	default:
		return commandError("the action is unknown")
	}
	switch action {
	case "mark", "cancel", "skip-hook", "export":
		f.StringVar(&reason, "reason", "", "the reason")
	}
	switch action {
	case "mark":
		f.BoolVar(&now, "now", false, "use no wait")
		f.BoolVar(&know, "i-know", false, "confirm immediate removal")
	case "skip-hook":
		f.StringVar(&hook, "hook", "", "the hook name")
		f.BoolVar(&know, "i-know", false, "confirm manual cleanup")
	case "export":
		f.StringVar(&path, "out", "", "the archive path")
	}
	if err := f.Parse(args[1:]); err != nil || f.NArg() != 0 {
		return commandError("a flag or argument is invalid")
	}
	if action != "replay-deletions" && id <= 0 {
		return commandError("--tenant needs a positive ID")
	}
	if action != "status" && action != "replay-deletions" && !validReason(reason) {
		return reasonError()
	}
	if (action == "mark" && now || action == "skip-hook") && !know {
		return commandError("this action needs --i-know")
	}
	if (action == "export" || action == "replay-deletions") && path == "" {
		return commandError("the file path is missing")
	}
	actor := audit.Operator()
	actor.Reason = strings.TrimSpace(reason)
	ctx = audit.WithActor(ctx, actor)
	by := "command:" + strings.TrimPrefix(actor.Email, "operator:")
	switch action {
	case "status":
		return s.status(ctx, id, out)
	case "mark":
		if now {
			return s.MarkNow(ctx, id, by, reason)
		}
		_, err := s.Mark(ctx, id, by, reason)
		return err
	case "cancel":
		return s.Cancel(ctx, id, by, reason)
	case "skip-hook":
		return s.SkipHook(ctx, id, hook, by, reason)
	case "replay-deletions":
		return s.Replay(ctx, path, out)
	case "export":
		// M9c-7 supplies the archive implementation in this package.
		if s.exportFile == nil {
			return errors.New("tenants: cannot export because the archive writer is unavailable\nTry: install the tenant export implementation")
		}
		return s.exportFile(ctx, id, path, reason)
	}
	return nil
}

func (s *Service) status(ctx context.Context, id int64, out io.Writer) error {
	var state string
	var after *time.Time
	err := s.pool.QueryRow(ctx, `SELECT state,delete_after FROM tenants WHERE id=$1`, id).Scan(&state, &after)
	if errors.Is(err, pgx.ErrNoRows) {
		state = "gone"
		if number, err := s.pendingRemoval(ctx, id); err != nil {
			return err
		} else if number {
			state = "audit_pending"
		}
	} else if err != nil {
		return publicFailure("read the tenant status", err)
	}
	var last *string
	err = s.pool.QueryRow(ctx, `SELECT errors[cardinality(errors)]->>'error' FROM river_job WHERE kind='tenants.remove' AND args->>'tenant_id'=$1 ORDER BY id DESC LIMIT 1`, fmt.Sprint(id)).Scan(&last)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return publicFailure("read the removal error", err)
	}
	date, errorText := "-", "-"
	if after != nil {
		date = after.UTC().Format(time.RFC3339Nano)
	}
	if last != nil {
		errorText = *last
	}
	if _, err := fmt.Fprintf(out, "state: %s\ndelete_after: %s\nlast_error: %s\n", state, date, errorText); err != nil {
		return commandOutputError()
	}
	return nil
}

func (s *Service) pendingRemoval(ctx context.Context, id int64) (bool, error) {
	var found bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tenant_removals WHERE tenant_id=$1)`, id).Scan(&found)
	return found, publicFailure("read the removal record", err)
}
