package remote

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/internal/doctor"
	"github.com/stopyellingatme/spinup/internal/project"
	sshremote "github.com/stopyellingatme/spinup/internal/remote"
)

func TestBackupRetentionRegistered(t *testing.T) {
	for _, check := range doctor.Checks(doctor.Remote, false) {
		if check.ID == "remote-backup-retention" {
			if got := check.Run(context.Background(), nil); got.Status != doctor.Skip {
				t.Fatalf("missing context: %+v", got)
			}
			return
		}
	}
	t.Fatal("remote-backup-retention is not registered")
}

func retentionContext(f *sshremote.Fake) *doctor.Context {
	c := checkContext(f)
	cfg := c.Deps["config"].(*project.Config)
	cfg.App.Name = "app"
	cfg.Modules = []string{"backups"}
	cfg.Backups.Backend = "pgdump"
	cfg.Backups.MaxAge = "672h"
	c.Deps["now"] = time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	return c
}

const healthyPruneTimer = "LoadState=loaded\nUnitFileState=enabled\nActiveState=active\nResult=success\n"
const healthyPruneService = "LoadState=loaded\nActiveState=inactive\nResult=success\n"

func TestBackupRetentionInventory(t *testing.T) {
	for _, tc := range []struct {
		name, inventory string
		code            int
		want            doctor.Status
		message         string
	}{
		{"recent", "20261209T000000ZF.dump\tf\n", 0, doctor.OK, "within"},
		{"empty", "", 0, doctor.OK, "within"},
		{"boundary", "20261112T000000ZF.dump\tf\n", 0, doctor.Fail, "expired"},
		{"before boundary", "20261111T235959ZF.dump\tf\n", 0, doctor.Fail, "expired"},
		{"after boundary", "20261112T000001ZF.dump\tf\n", 0, doctor.OK, "within"},
		{"recent and expired", "20261209T000000ZF.dump\tf\n20261111T000000ZF.dump\tf\n", 0, doctor.Fail, "expired"},
		{"final expired dump", "20261111T000000ZF.dump\tf\n", 0, doctor.Fail, "expired"},
		{"unreadable", "", 1, doctor.Fail, "inventory"},
		{"partial answer", "20261209T000000ZF.dump\tf\n", 1, doctor.Fail, "inventory"},
		{"invalid label", "invalid\tf\n", 0, doctor.Fail, "inventory"},
		{"invalid date", "20261131T000000ZF.dump\tf\n", 0, doctor.Fail, "inventory"},
		{"link", "20261209T000000ZF.dump\tl\n", 0, doctor.Fail, "inventory"},
		{"invalid record", "20261209T000000ZF\n", 0, doctor.Fail, "inventory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &sshremote.Fake{}
			f.Expect("sh", "-eu", "-c").Return(tc.inventory, "", tc.code)
			f.Expect("systemctl", "show", "spinup-app-backup-prune.timer").Return(healthyPruneTimer, "", 0)
			f.Expect("systemctl", "show", "spinup-app-backup-prune.service").Return(healthyPruneService, "", 0)
			got := backupRetention(context.Background(), retentionContext(f))
			if got.Status != tc.want || !strings.Contains(got.Message, tc.message) {
				t.Fatalf("got %+v, want %s containing %q", got, tc.want, tc.message)
			}
			if got.Status != doctor.OK && got.Try == "" {
				t.Fatal("missing remedy")
			}
			f.AssertDone(t)
			for _, call := range f.Calls() {
				if call.Argv[0] != "sh" && call.Argv[0] != "systemctl" {
					t.Fatalf("unexpected command: %v", call.Argv)
				}
			}
			if len(f.Uploads()) != 0 {
				t.Fatal("check uploaded files")
			}
		})
	}
}

func TestBackupRetentionSchedule(t *testing.T) {
	for _, tc := range []struct {
		name, timer, service string
		code                 int
	}{
		{"absent", "LoadState=not-found\n", healthyPruneService, 0},
		{"disabled", strings.ReplaceAll(healthyPruneTimer, "enabled", "disabled"), healthyPruneService, 0},
		{"inactive", strings.ReplaceAll(healthyPruneTimer, "active", "inactive"), healthyPruneService, 0},
		{"failed timer", strings.ReplaceAll(healthyPruneTimer, "success", "resources"), healthyPruneService, 0},
		{"failed service", "LoadState=loaded\nUnitFileState=enabled\nActiveState=active\nResult=success\n", "LoadState=loaded\nActiveState=failed\nResult=exit-code\n", 0},
		{"missing service", healthyPruneTimer, "LoadState=not-found\n", 0},
		{"unreadable", "", "", 1},
		{"invalid answer", "invalid", healthyPruneService, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, expired := range []bool{false, true} {
				f := &sshremote.Fake{}
				inventory := "20261209T000000ZF.dump\tf\n"
				if expired {
					inventory += "20261111T000000ZF.dump\tf\n"
				}
				f.Expect("sh", "-eu", "-c").Return(inventory, "", 0)
				f.Expect("systemctl", "show", "spinup-app-backup-prune.timer").Return(tc.timer, "", tc.code)
				f.Expect("systemctl", "show", "spinup-app-backup-prune.service").Return(tc.service, "", tc.code)
				got := backupRetention(context.Background(), retentionContext(f))
				want := doctor.Warn
				if expired {
					want = doctor.Fail
				}
				if got.Status != want || !strings.Contains(got.Message, "prune") || got.Try == "" {
					t.Fatalf("expired=%v: %+v", expired, got)
				}
				f.AssertDone(t)
			}
		})
	}
}

func TestBackupRetentionPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, backend, age string
		enabled            bool
		want               doctor.Status
	}{
		{"module disabled", "pgdump", "672h", false, doctor.OK},
		{"age disabled", "pgdump", "", true, doctor.OK},
		{"default policy", "", "", true, doctor.OK},
		{"invalid duration", "pgdump", "28d", true, doctor.Fail},
		{"below minimum", "pgdump", "59m", true, doctor.Fail},
		{"above maximum", "pgdump", "87601h", true, doctor.Fail},
		{"unsupported", "walg", "672h", true, doctor.Fail},
		{"default backend", "", "672h", true, doctor.Fail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &sshremote.Fake{}
			c := retentionContext(f)
			cfg := c.Deps["config"].(*project.Config)
			cfg.Backups.Backend, cfg.Backups.MaxAge = tc.backend, tc.age
			if !tc.enabled {
				cfg.Modules = nil
			}
			got := backupRetention(context.Background(), c)
			if got.Status != tc.want || (got.Status == doctor.Fail && got.Try == "") {
				t.Fatalf("got %+v, want %s", got, tc.want)
			}
			if len(f.Calls()) != 0 {
				t.Fatalf("unexpected remote access: %v", f.Calls())
			}
		})
	}
}

func TestRetentionInventoryScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the inventory script requires a POSIX shell and Unix directory permissions")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := []string{"20261111T000000ZF.dump", "20261209T000000ZF.dump", "partial.dump.tmp", "unrelated"}
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	for _, name := range files {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, now, now); err != nil {
			t.Fatal(err)
		}
	}
	r := &shellRemote{}
	out, err := run(context.Background(), r, "sh", "-eu", "-c", retentionInventoryScript, "inventory", dir)
	got := retainedDumps(out, err, now.Add(-672*time.Hour))
	if got.Status != doctor.Fail || !strings.Contains(got.Message, "1 expired") {
		t.Fatalf("inventory with changed modification times: %+v, %v", got, err)
	}
	for _, name := range files {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(data) != "data" {
			t.Fatalf("inventory changed %s: %q, %v", name, data, err)
		}
	}
	link := filepath.Join(t.TempDir(), "dumps")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, filepath.Join(dir, "missing")} {
		if _, err := run(context.Background(), r, "sh", "-eu", "-c", retentionInventoryScript, "inventory", path); err == nil {
			t.Fatalf("unsafe or missing directory accepted: %s", path)
		}
	}
	// A searchable directory with no read permission hides its dumps from the
	// glob. The script must fail, not report an empty inventory.
	locked := filepath.Join(dir, "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, files[0]), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	if out, err := run(context.Background(), r, "sh", "-eu", "-c", retentionInventoryScript, "inventory", locked); err == nil {
		t.Fatalf("unreadable directory accepted with inventory %q", out)
	}
}
