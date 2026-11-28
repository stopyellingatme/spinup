package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/stopyellingatme/spinup/internal/ui"
)

func TestRemovedFlagError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, err, want, try string
	}{
		{"frontend mode", "unknown flag: --frontend-mode", "cannot use --frontend-mode: spinup supports only the embed mode, where the Go binary serves the web app", "remove --frontend-mode, or read docs/upgrade/remove-node.md"},
		{"package manager", "unknown flag: --package-manager", "cannot use --package-manager: spinup uses bun for the web app", "remove --package-manager, or read docs/upgrade/remove-node.md"},
		{"other unknown flag", "unknown flag: --frontend", "", ""},
		{"longer flag name", "unknown flag: --frontend-mode-x", "", ""},
		{"other flag error", `invalid argument "x" for "--yes" flag: strconv.ParseBool: parsing "x": invalid syntax`, "", ""},
		{"shorthand", "unknown shorthand flag: 'f' in -f", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cause := errors.New(tc.err)
			err := removedFlagError(cause)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("removedFlagError(%q) = %v, want nil", tc.err, err)
				}
				return
			}
			var ue *ui.Error
			if !errors.As(err, &ue) {
				t.Fatalf("removedFlagError(%q) = %v, want a *ui.Error", tc.err, err)
			}
			if ue.Error() != tc.want || ue.Try != tc.try || ue.Code != ui.ExitUsage || !errors.Is(err, cause) {
				t.Fatalf("error = %q, Try = %q, code = %d", ue.Error(), ue.Try, ue.Code)
			}
		})
	}
	if err := removedFlagError(nil); err != nil {
		t.Fatalf("removedFlagError(nil) = %v", err)
	}
	// The answers are copies: a caller cannot change the table.
	first := removedFlagError(errors.New("unknown flag: --frontend-mode"))
	var ue *ui.Error
	if errors.As(first, &ue) {
		ue.Try = "changed"
	}
	second := removedFlagError(errors.New("unknown flag: --frontend-mode"))
	if errors.As(second, &ue) && ue.Try == "changed" {
		t.Fatal("removedFlagError returned a shared value")
	}
}

func TestWithRemovedFlagsComposes(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("previous")
	var calls []string
	prev := func(_ *cobra.Command, err error) error {
		calls = append(calls, err.Error())
		return sentinel
	}
	fn := withRemovedFlags(prev)
	cmd := &cobra.Command{Use: "new"}
	if err := fn(cmd, errors.New("unknown flag: --other")); !errors.Is(err, sentinel) {
		t.Fatalf("other error = %v, want the previous function's error", err)
	}
	var ue *ui.Error
	if err := fn(cmd, errors.New("unknown flag: --package-manager")); !errors.As(err, &ue) || !strings.HasPrefix(ue.What, "cannot use --package-manager: ") {
		t.Fatalf("removed flag error = %v", err)
	}
	if len(calls) != 1 || calls[0] != "unknown flag: --other" {
		t.Fatalf("previous function calls = %q", calls)
	}
}

func TestExecuteAnswersRemovedFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"version", "--frontend-mode", "node"}, "cannot use --frontend-mode"},
		{[]string{"version", "--package-manager=pnpm"}, "cannot use --package-manager"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			t.Parallel()
			var out, stderr bytes.Buffer
			code := Execute(context.Background(), tc.args, strings.NewReader(""), &out, &stderr)
			if code != ui.ExitUsage {
				t.Fatalf("exit code = %d, want %d\n%s", code, ui.ExitUsage, stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.want) || !strings.Contains(stderr.String(), "Try: remove --") || !strings.Contains(stderr.String(), "docs/upgrade/remove-node.md") {
				t.Fatalf("stderr:\n%s", stderr.String())
			}
		})
	}
	// Any other unknown flag keeps the previous answer.
	var out, stderr bytes.Buffer
	if code := Execute(context.Background(), []string{"version", "--nope"}, strings.NewReader(""), &out, &stderr); code != ui.ExitUsage || !strings.Contains(stderr.String(), "Invalid flag") {
		t.Fatalf("exit code = %d\n%s", code, stderr.String())
	}
}
