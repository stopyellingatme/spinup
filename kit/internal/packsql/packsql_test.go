package packsql

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestKitAuth(t *testing.T) {
	t.Parallel()
	fsys := Kit(t, "auth")
	for _, name := range []string{"00002_create_auth.sql", "00005_users_role.sql", "00007_users_auth_version.sql", "00012_tenants.sql"} {
		file, ok := fsys[name]
		if !ok {
			t.Fatalf("Kit(auth) has no %s, got %v", name, keys(fsys))
		}
		if !strings.Contains(string(file.Data), "-- +goose Up") {
			t.Errorf("%s has no goose Up line", name)
		}
	}
	for name := range fsys {
		if !strings.HasSuffix(name, ".sql") || strings.Contains(name, "/") {
			t.Errorf("Kit(auth) returned %q, want only the base names of *.sql files", name)
		}
	}
}

func TestKitManyPacks(t *testing.T) {
	t.Parallel()
	fsys := Kit(t, "auth", "audit")
	if _, ok := fsys["00006_audit_events.sql"]; !ok {
		t.Fatalf("Kit(auth, audit) has no audit migration: %v", keys(fsys))
	}
	if _, ok := fsys["00002_create_auth.sql"]; !ok {
		t.Fatalf("Kit(auth, audit) has no auth migration: %v", keys(fsys))
	}
}

func TestKitNoKitDirectory(t *testing.T) {
	t.Parallel()
	if fsys := Kit(t, "web"); len(fsys) != 0 {
		t.Fatalf("Kit(web) = %v, want an empty result", keys(fsys))
	}
}

func TestKitUnknownPack(t *testing.T) {
	t.Parallel()
	fake := &fatalRecorder{TB: t}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		Kit(fake, "no_such_pack")
	}()
	wg.Wait()
	if !fake.failed {
		t.Fatal("Kit(no_such_pack) did not fail the test")
	}
	if !strings.Contains(fake.message, "no_such_pack") || !strings.Contains(fake.message, "Try:") {
		t.Errorf("message = %q, want the pack name and a Try line", fake.message)
	}
}

// fatalRecorder records a fatal failure and stops its goroutine, as testing.T does.
type fatalRecorder struct {
	testing.TB
	failed  bool
	message string
}

func (f *fatalRecorder) Helper() {}

func (f *fatalRecorder) Fatalf(format string, args ...any) {
	f.failed = true
	f.message = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func (f *fatalRecorder) Fatal(args ...any) {
	f.failed = true
	f.message = fmt.Sprint(args...)
	runtime.Goexit()
}

func keys[M ~map[string]V, V any](m M) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestBefore(t *testing.T) {
	t.Parallel()
	got := Before(Kit(t, "auth"), "00007")
	for _, name := range []string{"00002_create_auth.sql", "00005_users_role.sql"} {
		if _, ok := got[name]; !ok {
			t.Errorf("Before(00007) has no %s: %v", name, keys(got))
		}
	}
	for _, name := range []string{"00007_users_auth_version.sql", "00012_tenants.sql"} {
		if _, ok := got[name]; ok {
			t.Errorf("Before(00007) has %s", name)
		}
	}
}
