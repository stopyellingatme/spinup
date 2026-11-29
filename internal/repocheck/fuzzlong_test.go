package repocheck

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestFuzzLongList checks that scripts/fuzz-long.sh finds every fuzz target of the repository.
func TestFuzzLongList(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not on PATH")
	}
	script, err := filepath.Abs("../../scripts/fuzz-long.sh")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("bash", script, "--list").Output()
	if err != nil {
		t.Fatalf("fuzz-long.sh --list failed: %v", err)
	}
	want := []string{
		". internal/db/lint FuzzLint",
		". internal/gen/fields FuzzParse",
		". internal/manifest FuzzNormalize",
		". internal/manifest FuzzParse",
		"kit httpx FuzzCheckJSONBody",
		"kit httpx FuzzDecodeJSON",
	}
	got := strings.Split(strings.TrimSpace(string(out)), "\n")
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("targets differ.\ngot:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestFuzzLongPreflight checks that a pattern with no match exits 2 and runs the notify command.
func TestFuzzLongPreflight(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not on PATH")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on PATH")
	}
	script, err := filepath.Abs("../../scripts/fuzz-long.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "notified")
	cmd := exec.Command("bash", script, "--only", "no-such-target-xyz")
	cmd.Env = append(cmd.Environ(), "FUZZ_LOG_DIR="+dir, "FUZZ_NOTIFY_CMD=echo \"$FUZZ_TARGET\" > "+marker)
	err = cmd.Run()
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != 2 {
		t.Fatalf("want exit code 2, got %v", err)
	}
	b, _ := exec.Command("cat", marker).Output()
	if strings.TrimSpace(string(b)) != "preflight" {
		t.Fatalf("notify command did not run for preflight: %q", b)
	}
}
