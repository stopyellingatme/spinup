package scripttest

import (
	"testing"

	"github.com/stopyellingatme/spinup/internal/compat"
	"github.com/stopyellingatme/spinup/internal/migrate"
)

// tenancyEnv returns the variables TENANCY_SINCE and TENANCY_BEFORE that every script gets
// (ADR 0043 section 15.1). An upgrade from BEFORE to SINCE runs the codemod 0009_tenancy.
func tenancyEnv() (map[string]string, error) {
	before, err := previousVersion(migrate.TenancySince)
	if err != nil {
		return nil, err
	}
	return map[string]string{"TENANCY_SINCE": migrate.TenancySince, "TENANCY_BEFORE": before}, nil
}

func TestTenancyEnv(t *testing.T) {
	t.Parallel()
	env, err := tenancyEnv()
	if err != nil {
		t.Fatal(err)
	}
	since, before := env["TENANCY_SINCE"], env["TENANCY_BEFORE"]
	if since != migrate.TenancySince || len(env) != 2 {
		t.Fatalf("env = %v, want TENANCY_SINCE=%s", env, migrate.TenancySince)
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
		t.Fatalf("TENANCY_BEFORE %s is not below %s", before, since)
	}
	pending, err := migrate.Pending(before, since, nil, migrate.Before)
	if err != nil || len(pending) != 1 || pending[0].ID != migrate.TenancyID {
		t.Fatalf("an upgrade from %s to %s selects %v (%v), want only %s", before, since, pending, err, migrate.TenancyID)
	}
}
