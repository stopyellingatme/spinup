package crypt

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

const commandUsage = "crypt status | crypt rotate"

// Command returns the app command crypt. The action status prints the primary key ID
// and the number of values for each rotator and key ID. The action rotate seals each
// value that does not use the primary key again.
func Command(k *Keyring, rotators ...Rotator) func(ctx context.Context, args []string) error {
	return func(ctx context.Context, args []string) error {
		return runCommand(ctx, os.Stdout, k, rotators, args)
	}
}

func commandError(action, why string) error {
	return fmt.Errorf("%s: %s.\nTry: %s", action, why, commandUsage)
}

func runCommand(ctx context.Context, out io.Writer, k *Keyring, rotators []Rotator, args []string) error {
	if len(args) == 0 {
		return commandError("crypt", "no action was given")
	}
	action := args[0]
	if action != "status" && action != "rotate" {
		return commandError("crypt", "the action is not known")
	}
	if len(args) > 1 {
		return commandError("crypt "+action, "the action takes no argument")
	}
	if action == "status" {
		return status(ctx, out, k, rotators)
	}
	return rotate(ctx, out, k, rotators)
}

func status(ctx context.Context, out io.Writer, k *Keyring, rotators []Rotator) error {
	if k.state() == nil {
		_, _ = fmt.Fprintln(out, "primary key: none (DATA_KEYS is not set)")
	} else {
		_, _ = fmt.Fprintf(out, "primary key: %s\n", k.Primary())
	}
	for _, r := range rotators {
		counts, err := r.Count(ctx)
		if err != nil {
			return fmt.Errorf("crypt status: cannot count the values of %s: %w", r.Name(), withTry(err))
		}
		ids := k.IDs()
		var others []string
		for id := range counts {
			if id != "" && !slices.Contains(ids, id) {
				others = append(others, id)
			}
		}
		slices.Sort(others)
		if len(ids) == 0 && len(others) == 0 && counts[""] == 0 {
			_, _ = fmt.Fprintf(out, "%s: no values\n", r.Name())
			continue
		}
		for _, id := range ids {
			_, _ = fmt.Fprintf(out, "%s %s: %d\n", r.Name(), id, counts[id])
		}
		for _, id := range others {
			note := ""
			if k.state() != nil {
				note = " (not in DATA_KEYS)"
			}
			_, _ = fmt.Fprintf(out, "%s %s: %d%s\n", r.Name(), id, counts[id], note)
		}
		if n := counts[""]; n > 0 {
			_, _ = fmt.Fprintf(out, "%s (not sealed): %d\n", r.Name(), n)
		}
	}
	return nil
}

func rotate(ctx context.Context, out io.Writer, k *Keyring, rotators []Rotator) error {
	if k.state() == nil {
		return fmt.Errorf("crypt rotate: %w", noKeys())
	}
	ctx = withReport(ctx, out)
	var failed int64
	var errs []error
	for _, r := range rotators {
		ch, fl, err := r.Rotate(ctx, k)
		failed += fl
		_, _ = fmt.Fprintf(out, "%s: %d changed, %d failed\n", r.Name(), ch, fl)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.Name(), err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("crypt rotate: a rotator stopped: %w", withTry(errors.Join(errs...)))
	}
	if failed > 0 {
		noun := "values"
		if failed == 1 {
			noun = "value"
		}
		return fmt.Errorf("crypt rotate: %d %s did not open.\nTry: read the rows above. Put back a removed DATA_KEYS entry, then run crypt rotate again", failed, noun)
	}
	return nil
}

// withTry adds a Try: line to an error that has none.
func withTry(err error) error {
	if text := err.Error(); strings.HasPrefix(text, "Try: ") || strings.Contains(text, "\nTry: ") {
		return err
	}
	return fmt.Errorf("%w.\nTry: check DATABASE_URL, then run the command again", err)
}
