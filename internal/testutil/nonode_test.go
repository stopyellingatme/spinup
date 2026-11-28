package testutil

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	spexec "github.com/stopyellingatme/spinup/internal/exec"
)

// TestMain guards this package too: no test here may reach a real Node.
func TestMain(m *testing.M) { os.Exit(NoNodeGuard(m)) }

// runSpy runs name with args in a child process, with bin first on PATH.
func runSpy(t *testing.T, bin, name string, args ...string) error {
	t.Helper()
	path := bin + string(os.PathListSeparator) + os.Getenv("PATH")
	_, err := spexec.OSRunner{}.Run(context.Background(), spexec.Cmd{Name: name, Args: args, Env: []string{"PATH=" + path}})
	return err
}

// wantSpyExit fails the test unless err is the exit of a spy. A spy exits with code 127. On
// Windows the code of a .cmd file is not checked, only the failure.
func wantSpyExit(t *testing.T, err error, what string) {
	t.Helper()
	var exitErr *spexec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("%s = %v, want the exit of a spy", what, err)
	}
	if runtime.GOOS != "windows" && exitErr.Code != 127 {
		t.Fatalf("%s exited with code %d, want 127", what, exitErr.Code)
	}
}

func TestWriteSpies(t *testing.T) {
	bin, log, err := WriteSpies(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if calls, err := SpyCalls(log); err != nil || calls != "" {
		t.Fatalf("a new spy log = %q, %v, want empty", calls, err)
	}
	for _, tool := range guardTools {
		wantSpyExit(t, runSpy(t, bin, tool, "--version"), tool+" --version")
	}
	calls, err := SpyCalls(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(calls, "\r\n"), "\n")
	if len(lines) != len(guardTools) {
		t.Fatalf("spy log has %d lines, want %d:\n%s", len(lines), len(guardTools), calls)
	}
	for index, tool := range guardTools {
		name := strings.TrimSuffix(filepath.Base(strings.Fields(lines[index])[0]), ".cmd")
		if name != tool || !strings.HasSuffix(strings.TrimSpace(lines[index]), " --version") {
			t.Errorf("spy log line %d = %q, want the call %s --version", index+1, lines[index], tool)
		}
	}
	if _, err := SpyCalls(filepath.Join(t.TempDir(), "missing.log")); err == nil || !strings.Contains(err.Error(), "\nTry:") {
		t.Errorf("SpyCalls of a missing log = %v, want an error with a Try line", err)
	}
}

func TestNoNodeGuardPasses(t *testing.T) {
	t.Setenv("PATH", os.Getenv("PATH"))
	before := os.Getenv("PATH")
	for _, want := range []int{0, 3} {
		var stderr bytes.Buffer
		var first string
		code := guard(func() int {
			first = filepath.SplitList(os.Getenv("PATH"))[0]
			return want
		}, &stderr)
		if code != want || stderr.Len() != 0 {
			t.Fatalf("guard of a run with code %d = %d, %q, want %d and no output", want, code, stderr.String(), want)
		}
		if filepath.Base(first) != "bin" || !strings.Contains(first, "spinup-nonode-guard-") {
			t.Errorf("the first PATH directory in the run = %q, want the spy directory", first)
		}
		if _, err := os.Stat(first); !os.IsNotExist(err) {
			t.Errorf("the spy directory %s is still there after the run: %v", first, err)
		}
	}
	if got := os.Getenv("PATH"); got != before {
		t.Errorf("PATH after the guard = %q, want %q", got, before)
	}
}

func TestNoNodeGuardFails(t *testing.T) {
	t.Setenv("PATH", os.Getenv("PATH"))
	var stderr bytes.Buffer
	code := guard(func() int {
		// A child process finds the spy through the PATH of the test process.
		_, err := spexec.OSRunner{}.Run(context.Background(), spexec.Cmd{Name: "npm", Args: []string{"install"}})
		wantSpyExit(t, err, "npm install")
		if runtime.GOOS != "windows" {
			// A tool that a child process starts also reaches a spy.
			_, err := spexec.OSRunner{}.Run(context.Background(), spexec.Cmd{Name: "sh", Args: []string{"-c", "pnpm run build"}})
			wantSpyExit(t, err, "sh -c 'pnpm run build'")
		}
		return 0
	}, &stderr)
	if code != 1 {
		t.Fatalf("guard of a run that called npm = %d, want 1", code)
	}
	out := stderr.String()
	for _, want := range []string{"no-node guard: a test called a blocked tool", "npm install", "\nTry: "} {
		if !strings.Contains(out, want) {
			t.Errorf("guard output has no %q:\n%s", want, out)
		}
	}
	if runtime.GOOS != "windows" && !strings.Contains(out, "pnpm run build") {
		t.Errorf("guard output has no grandchild call:\n%s", out)
	}
}
