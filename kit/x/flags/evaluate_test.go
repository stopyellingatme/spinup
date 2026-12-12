package flags

import (
	"hash/fnv"
	"strconv"
	"testing"
	"time"
)

var testDeclared = Declared{
	"new_checkout": {Description: "The new checkout flow"},
	"dark_mode":    {Description: "Dark mode", Default: true, Public: true},
}

// userWithBucket returns the first user ID from 1 whose bucket for key
// meets pred.
func userWithBucket(t *testing.T, key string, pred func(int) bool) int64 {
	t.Helper()
	for id := int64(1); id < 100000; id++ {
		if pred(bucket(key, id)) {
			return id
		}
	}
	t.Fatal("no user ID found")
	return 0
}

func TestResolvePrecedence(t *testing.T) {
	const key = "new_checkout"
	const tenant = 900
	member := Subject{UserID: 7, TenantID: tenant, Role: "staff"}
	operator := Subject{UserID: 8, TenantID: tenant + 1, Role: "staff", Operator: true}
	low := userWithBucket(t, key, func(b int) bool { return b < 30 })
	high := userWithBucket(t, key, func(b int) bool { return b >= 30 })
	snap := func(r Rule) *Snapshot { return NewSnapshot(testDeclared, map[string]Rule{key: r}, time.Time{}) }

	// One row for each step of ADR 0043 section 10.3, in order. The first step that matches decides.
	tests := []struct {
		name  string
		snap  *Snapshot
		key   string
		subj  Subject
		value bool
		why   Reason
	}{
		{"step 1 undeclared key", NewSnapshot(testDeclared, map[string]Rule{"other": {Enabled: true}}, time.Time{}), "other", member, false, ReasonError},
		{"step 1 nil snapshot", nil, key, member, false, ReasonError},
		{"step 1 unknown key gives the default off", NewSnapshot(testDeclared, nil, time.Time{}), key, member, false, ReasonDefault},
		{"step 1 unknown key gives the default on", NewSnapshot(testDeclared, nil, time.Time{}), "dark_mode", member, true, ReasonDefault},
		{"step 2 user on", snap(Rule{Users: map[int64]bool{7: true}}), key, member, true, ReasonTargetingMatch},
		{"step 2 user off beats tenant on", snap(Rule{Users: map[int64]bool{7: false}, Tenants: map[int64]bool{tenant: true}}), key, member, false, ReasonTargetingMatch},
		{"step 2 user off beats global on", snap(Rule{Enabled: true, Users: map[int64]bool{7: false}}), key, member, false, ReasonTargetingMatch},
		{"step 2 user off beats operators", snap(Rule{Operators: true, Users: map[int64]bool{8: false}}), key, operator, false, ReasonTargetingMatch},
		{"step 2 user off beats role", snap(Rule{Roles: []string{"staff"}, Users: map[int64]bool{7: false}}), key, member, false, ReasonTargetingMatch},
		{"step 3 tenant on", snap(Rule{Tenants: map[int64]bool{tenant: true}}), key, member, true, ReasonTargetingMatch},
		{"step 3 tenant off beats global on", snap(Rule{Enabled: true, Tenants: map[int64]bool{tenant: false}}), key, member, false, ReasonTargetingMatch},
		{"step 3 tenant off beats role", snap(Rule{Roles: []string{"staff"}, Tenants: map[int64]bool{tenant: false}}), key, member, false, ReasonTargetingMatch},
		{"step 3 tenant off beats percentage", snap(Rule{Percentage: 100, Tenants: map[int64]bool{tenant: false}}), key, member, false, ReasonTargetingMatch},
		{"step 3 other tenant", snap(Rule{Tenants: map[int64]bool{tenant + 5: true}}), key, member, false, ReasonStatic},
		{"step 3 no tenant matches no tenant rule", snap(Rule{Tenants: map[int64]bool{0: true}}), key, Subject{UserID: 7}, false, ReasonStatic},
		{"step 4 global on", snap(Rule{Enabled: true}), key, member, true, ReasonStatic},
		{"step 4 global on beats default", NewSnapshot(testDeclared, map[string]Rule{"dark_mode": {Enabled: true}}, time.Time{}), "dark_mode", member, true, ReasonStatic},
		{"step 5 operator", snap(Rule{Operators: true}), key, operator, true, ReasonTargetingMatch},
		{"step 5 member is no operator", snap(Rule{Operators: true}), key, member, false, ReasonStatic},
		{"step 5 rule off", snap(Rule{}), key, operator, false, ReasonStatic},
		{"step 5 anonymous operator mark", snap(Rule{Operators: true}), key, Subject{Operator: true, Anonymous: true}, false, ReasonStatic},
		{"step 6 role", snap(Rule{Roles: []string{"staff", "manager"}}), key, member, true, ReasonTargetingMatch},
		{"step 6 role of the subject", snap(Rule{Roles: []string{"manager"}}), key, Subject{UserID: 7, TenantID: tenant, Role: "manager"}, true, ReasonTargetingMatch},
		{"step 6 other role", snap(Rule{Roles: []string{"manager"}}), key, member, false, ReasonStatic},
		{"step 6 empty role matches nothing", snap(Rule{Roles: []string{"manager"}}), key, Subject{UserID: 7}, false, ReasonStatic},
		{"step 7 split in", snap(Rule{Percentage: 30}), key, Subject{UserID: low, TenantID: tenant}, true, ReasonSplit},
		{"step 7 split out", snap(Rule{Percentage: 30}), key, Subject{UserID: high, TenantID: tenant}, false, ReasonStatic},
		{"step 7 bucket ignores the tenant", snap(Rule{Percentage: 30}), key, Subject{UserID: low, TenantID: tenant + 9}, true, ReasonSplit},
		{"step 7 hundred percent", snap(Rule{Percentage: 100}), key, Subject{UserID: high}, true, ReasonSplit},
		{"step 8 off", snap(Rule{}), key, member, false, ReasonStatic},
		{"step 8 stored off beats default on", NewSnapshot(testDeclared, map[string]Rule{"dark_mode": {}}, time.Time{}), "dark_mode", member, false, ReasonStatic},
		{"anonymous skips user rule", snap(Rule{Users: map[int64]bool{0: true}}), key, Subject{Anonymous: true}, false, ReasonStatic},
		{"anonymous skips tenant rule", snap(Rule{Tenants: map[int64]bool{0: true}}), key, Subject{Anonymous: true}, false, ReasonStatic},
		{"anonymous skips role", snap(Rule{Roles: []string{"staff"}}), key, Subject{Role: "staff", Anonymous: true}, false, ReasonStatic},
		{"anonymous skips split", snap(Rule{Percentage: 100}), key, Subject{Anonymous: true}, false, ReasonStatic},
		{"anonymous gets global on", snap(Rule{Enabled: true, Users: map[int64]bool{0: false}, Tenants: map[int64]bool{0: false}}), key, Subject{Anonymous: true}, true, ReasonStatic},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Resolve(tt.snap, tt.key, tt.subj)
			want := Resolution{Value: tt.value, Variant: "off", Reason: tt.why}
			if tt.value {
				want.Variant = "on"
			}
			if got != want {
				t.Fatalf("Resolve = %+v, want %+v", got, want)
			}
		})
	}
}

func TestBucketMatchesFNV(t *testing.T) {
	for _, tc := range []struct {
		key string
		id  int64
	}{{"new_checkout", 1}, {"a", 0}, {"dark_mode", -5}, {"k", 9223372036854775807}} {
		h := fnv.New32a()
		_, _ = h.Write([]byte(tc.key + ":" + strconv.FormatInt(tc.id, 10)))
		want := int(h.Sum32() % 100)
		if got := bucket(tc.key, tc.id); got != want {
			t.Fatalf("bucket(%q, %d) = %d, want %d", tc.key, tc.id, got, want)
		}
	}
}

func TestBucketStable(t *testing.T) {
	first := bucket("new_checkout", 42)
	for range 100 {
		if got := bucket("new_checkout", 42); got != first {
			t.Fatalf("bucket changed: %d then %d", first, got)
		}
	}
	// Pinned value, so a change of the hash input breaks this test.
	h := fnv.New32a()
	_, _ = h.Write([]byte("new_checkout:42"))
	if want := int(h.Sum32() % 100); first != want {
		t.Fatalf("bucket = %d, want %d", first, want)
	}
}

func TestPercentageProperty(t *testing.T) {
	const key, n = "new_checkout", 10000
	on := func(pct int, id int64) bool {
		snap := NewSnapshot(testDeclared, map[string]Rule{key: {Percentage: pct}}, time.Time{})
		return Resolve(snap, key, Subject{UserID: id}).Value
	}
	prev := make([]bool, n+1)
	for _, pct := range []int{0, 1, 5, 10, 20, 25, 50, 75, 99, 100} {
		count := 0
		for id := int64(1); id <= n; id++ {
			v := on(pct, id)
			if prev[id] && !v {
				t.Fatalf("raising the percentage to %d removed user %d", pct, id)
			}
			prev[id] = v
			if v {
				count++
			}
		}
		share := float64(count) * 100 / n
		if share < float64(pct)-2 || share > float64(pct)+2 {
			t.Fatalf("percentage %d gave %.2f%% of users", pct, share)
		}
	}
}

func TestPercentageDependsOnKey(t *testing.T) {
	same := 0
	for id := int64(1); id <= 1000; id++ {
		if bucket("alpha", id) == bucket("beta", id) {
			same++
		}
	}
	if same > 100 {
		t.Fatalf("%d of 1000 users share a bucket across keys", same)
	}
}

func BenchmarkResolve(b *testing.B) {
	snap := NewSnapshot(testDeclared, map[string]Rule{"new_checkout": {Percentage: 50, Roles: []string{"manager"}}}, time.Time{})
	s := Subject{UserID: 4242, Role: "staff"}
	b.ReportAllocs()
	for b.Loop() {
		_ = Resolve(snap, "new_checkout", s)
	}
}
