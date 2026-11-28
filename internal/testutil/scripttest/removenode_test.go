package scripttest

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/compat"
	"github.com/stopyellingatme/spinup/internal/migrate"
)

// removeNodeEnv returns the variables REMOVE_NODE_SINCE and REMOVE_NODE_BEFORE that every
// script gets (ADR 0041 section 13.1). An upgrade from BEFORE to SINCE runs 0007 and 0008.
func removeNodeEnv() (map[string]string, error) {
	before, err := previousVersion(migrate.RemoveNodeSince)
	if err != nil {
		return nil, err
	}
	return map[string]string{"REMOVE_NODE_SINCE": migrate.RemoveNodeSince, "REMOVE_NODE_BEFORE": before}, nil
}

// previousVersion returns version with its last number minus 1.
func previousVersion(version string) (string, error) {
	index := strings.LastIndexByte(version, '.')
	number, err := strconv.Atoi(version[index+1:])
	if err != nil || number < 1 {
		return "", fmt.Errorf("compute the version before %q: the last part is not a number above 0\nTry: set migrate.RemoveNodeSince to a version such as 0.1.0-alpha.1300", version)
	}
	return version[:index+1] + strconv.Itoa(number-1), nil
}

func TestRemoveNodeEnv(t *testing.T) {
	t.Parallel()
	env, err := removeNodeEnv()
	if err != nil {
		t.Fatal(err)
	}
	since, before := env["REMOVE_NODE_SINCE"], env["REMOVE_NODE_BEFORE"]
	if since != migrate.RemoveNodeSince || len(env) != 2 {
		t.Fatalf("env = %v, want REMOVE_NODE_SINCE=%s", env, migrate.RemoveNodeSince)
	}
	low, err := compat.ParseVersion(before)
	if err != nil {
		t.Fatal(err)
	}
	high, err := compat.ParseVersion(since)
	if err != nil {
		t.Fatal(err)
	}
	if low.Compare(high) >= 0 {
		t.Fatalf("REMOVE_NODE_BEFORE %s is not below %s", before, since)
	}
	for stage, id := range map[migrate.Stage]string{migrate.Before: migrate.RemoveNodeID, migrate.After: migrate.RemoveNodeReportID} {
		pending, err := migrate.Pending(before, since, nil, stage)
		if err != nil || len(pending) != 1 || pending[0].ID != id {
			t.Fatalf("an upgrade from %s to %s selects %v (%v), want only %s", before, since, pending, err, id)
		}
	}
	for version, want := range map[string]string{"0.1.0-alpha.1300": "0.1.0-alpha.1299", "1.2.3": "1.2.2", "0.1.0-alpha.10": "0.1.0-alpha.9"} {
		if got, err := previousVersion(version); err != nil || got != want {
			t.Fatalf("previousVersion(%q) = %q, %v, want %q", version, got, err, want)
		}
	}
	for _, version := range []string{"1.0.0", "0.1.0-alpha", "v"} {
		if _, err := previousVersion(version); err == nil || !strings.Contains(err.Error(), "\nTry: ") {
			t.Fatalf("previousVersion(%q) error = %v, want a Try line", version, err)
		}
	}
}
