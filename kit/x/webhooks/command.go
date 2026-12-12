package webhooks

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

const commandUsage = "webhooks list [--status <s>] [--source <name>] [--limit <n>] | webhooks show <id> [--payload] | " +
	"webhooks replay <id> [--force] | webhooks prune --before <duration> | webhooks urls"

// Command returns the app command webhooks (section 9).
//
//	webhooks list [--status <s>] [--source <name>] [--limit <n>]
//	webhooks show <id> [--payload]
//	webhooks replay <id> [--force]
//	webhooks prune --before <duration>
//	webhooks urls
//
// Only this command writes a payload, and only with show --payload (9.2).
func (m *Module) Command() func(ctx context.Context, args []string) error {
	return func(ctx context.Context, args []string) error { return m.runCommand(ctx, args, os.Stdout) }
}

func commandError(action, why string) error {
	return fmt.Errorf("%s: %s.\nTry: %s", action, why, commandUsage)
}

// parseArgs parses flags before and after the positional arguments.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return positional, nil
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

func (m *Module) runCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return commandError("webhooks", "no action was given")
	}
	name, rest := args[0], args[1:]
	action := "webhooks " + name
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	f := filter{limit: defaultLimit}
	var payload, force bool
	var before time.Duration
	wantArgs := 0
	switch name {
	case "list":
		fs.StringVar(&f.status, "status", "", "status")
		fs.StringVar(&f.source, "source", "", "source name")
		fs.IntVar(&f.limit, "limit", defaultLimit, "number of events")
	case "show":
		fs.BoolVar(&payload, "payload", false, "write the payload")
		wantArgs = 1
	case "replay":
		fs.BoolVar(&force, "force", false, "replay a pending or done event")
		wantArgs = 1
	case "prune":
		fs.DurationVar(&before, "before", 0, "age")
	case "urls":
	default:
		return commandError("webhooks", fmt.Sprintf("unknown action %q", name))
	}
	positional, err := parseArgs(fs, rest)
	if err != nil {
		return commandError(action, err.Error())
	}
	if len(positional) != wantArgs {
		if wantArgs == 0 {
			return commandError(action, "unexpected argument "+positional[0])
		}
		return commandError(action, "the action needs one event ID")
	}
	var id int64
	if wantArgs == 1 {
		id, err = strconv.ParseInt(positional[0], 10, 64)
		if err != nil || id < 1 {
			return commandError(action, fmt.Sprintf("the event ID %q is not a positive number", positional[0]))
		}
	}
	var b strings.Builder
	switch name {
	case "list":
		if err := f.check(); err != nil {
			return commandError(action, err.Error())
		}
		list, _, err := m.list(ctx, f)
		if err != nil {
			return err
		}
		for _, e := range list {
			fmt.Fprintf(&b, "%d\t%s\t%s\t%s\t%d\t%s\n", e.ID, e.Source, dash(e.Type), e.Status, e.Attempts, e.ReceivedAt.UTC().Format(time.RFC3339))
		}
	case "show":
		e, data, err := m.one(ctx, id, payload)
		if err != nil {
			return err
		}
		if payload && !e.HasPayload {
			return fmt.Errorf("%s: the event %d has no payload, because the prune removed it after the retention.\nTry: run webhooks show %d with no --payload", action, id, id)
		}
		tenant, processed := "-", "-"
		if e.TenantID != nil {
			tenant = strconv.FormatInt(*e.TenantID, 10)
		}
		if e.ProcessedAt != nil {
			processed = e.ProcessedAt.UTC().Format(time.RFC3339)
		}
		for _, field := range [][2]string{
			{"id", strconv.FormatInt(e.ID, 10)}, {"source", e.Source}, {"type", dash(e.Type)}, {"key", e.Key}, {"tenant_id", tenant},
			{"status", e.Status}, {"attempts", strconv.Itoa(e.Attempts)}, {"last_error_code", dash(e.LastErrorCode)},
			{"last_error", dash(e.LastError)}, {"has_payload", strconv.FormatBool(e.HasPayload)},
			{"received_at", e.ReceivedAt.UTC().Format(time.RFC3339)}, {"processed_at", processed},
		} {
			fmt.Fprintf(&b, "%s\t%s\n", field[0], field[1])
		}
		if payload {
			b.Write(data)
			if len(data) == 0 || data[len(data)-1] != '\n' {
				b.WriteByte('\n')
			}
		}
	case "replay":
		if err := m.Replay(ctx, id, force); err != nil {
			return err
		}
		fmt.Fprintf(&b, "replayed %d\n", id)
	case "prune":
		if before <= 0 {
			return commandError(action, "--before <duration> is required and must be positive, for example 720h")
		}
		n, err := m.Prune(ctx, m.now().Add(-before))
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "pruned %d payloads\n", n)
	case "urls":
		for _, source := range m.names {
			u, err := m.URL(source)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "%s\t%s\n", source, u)
		}
	}
	if _, err := io.WriteString(out, b.String()); err != nil {
		return commandError(action, "cannot write the output: "+err.Error())
	}
	return nil
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
