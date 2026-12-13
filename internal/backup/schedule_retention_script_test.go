package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	runexec "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/render"
	"github.com/stopyellingatme/spinup/internal/templates"
)

const retentionMetrics = "# HELP custom Example\ncustom 7\nbackup_last_success_timestamp_seconds{kind=\"full\"} 123\nbackup_last_size_bytes{kind=\"full\"} 42\nbackup_last_verify_ok 1\n"

func retentionWrite(t *testing.T, name, data string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func retentionScript(t *testing.T, backend string, count int, age string, now time.Time) (string, []string) {
	t.Helper()
	dir, env := scheduledTestFiles(t)
	// Use a physical path because macOS temporary paths can contain an alias.
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	pack, err := templates.Load(templates.Embedded(), "backups")
	if err != nil {
		t.Fatal(err)
	}
	pack.Files = slices.DeleteFunc(pack.Files, func(f templates.FileSpec) bool { return f.Path != "deploy/backups/run.sh" })
	plan, err := render.Render(render.Input{Packs: []*templates.Pack{pack}, Answers: map[string]any{
		"app_name": "todo", "backup_retention": strconv.Itoa(count), "backup_max_age_seconds": age,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Files) != 1 {
		t.Fatalf("runner files = %d", len(plan.Files))
	}
	script := strings.ReplaceAll(string(plan.Files[0].Data), "/opt/$app", dir)
	retentionWrite(t, filepath.Join(dir, "run.sh"), script)
	retentionWrite(t, filepath.Join(dir, "backups/backend"), backend)
	retentionWrite(t, filepath.Join(dir, "backups/metrics/backup.prom"), retentionMetrics)
	if err := os.Mkdir(filepath.Join(dir, "backups/pgdump"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"date": `case "$*" in
 +%s) printf '%s\n' "$RETENTION_NOW" ;;
 '-u +%Y%m%dT%H%M%SZ') printf '%s\n' "$RETENTION_LABEL" ;;
 *) exit 1 ;;
esac
`,
		"docker": `printf '%s\n' "$*" >> "$BASE/trace"
case "$*" in
 inspect*) printf '{"Image":"local-image","Config":{"User":"postgres","Env":["PGDATA=/var/lib/postgresql/data/pgdata","POSTGRES_USER=app","POSTGRES_DB=app"]},"Mounts":[{"Destination":"/var/lib/postgresql/data"}]}' ;;
 *'SELECT count(*) FROM goose_db_version'*) printf '1\n' ;;
 *pg_dump*) printf 'custom dump' ;;
 *pg_restore*) cat >/dev/null ;;
 *' info') printf '[{"backup":[{"type":"diff","info":{"size":42}}]}]' ;;
 *backup-list*) printf '[{"backup_name":"base_000000010000000000000001","time":"2026-10-15T12:00:00Z","uncompressed_size":42}]' ;;
esac
`,
	} {
		if err := runexec.WriteExecutable(filepath.Join(dir, "bin", name), []byte("#!/bin/sh\nset -eu\n"+body), 0755); err != nil {
			t.Fatal(err)
		}
	}
	env = append(env, "BASE="+dir, "RETENTION_NOW="+strconv.FormatInt(now.Unix(), 10), "RETENTION_LABEL="+now.UTC().Format("20060102T150405Z"))
	return dir, env
}

func retentionRun(t *testing.T, dir string, env []string, kind string) (runexec.Result, error) {
	t.Helper()
	return (runexec.OSRunner{}).Run(context.Background(), runexec.Cmd{
		Name: "sh", Args: []string{filepath.Join(dir, "run.sh"), kind}, Env: env, Timeout: 30 * time.Second,
	})
}

func retentionMetricsUnchanged(t *testing.T, dir string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "backups/metrics/backup.prom"))
	if err != nil || string(data) != retentionMetrics {
		t.Fatalf("prune changed metrics: %s, %v", data, err)
	}
}

func TestScheduleScriptRetentionFixtures(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Now   time.Time
		Cases []struct {
			Name      string
			Retention int
			MaxAge    string `json:"max_age"`
			Dumps     []struct {
				Label string
				Mtime int64
			}
			Expire []string
		}
	}
	data, err := os.ReadFile("pgdump/testdata/retention.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			age := ""
			if tc.MaxAge != "" {
				duration, err := time.ParseDuration(tc.MaxAge)
				if err != nil {
					t.Fatal(err)
				}
				age = strconv.FormatInt(int64(duration/time.Second), 10)
			}
			dir, env := retentionScript(t, "pgdump", tc.Retention, age, fixture.Now)
			for _, dump := range tc.Dumps {
				name := filepath.Join(dir, "backups/pgdump", dump.Label+".dump")
				retentionWrite(t, name, "dump")
				mtime := time.Unix(dump.Mtime, 0)
				if err := os.Chtimes(name, mtime, mtime); err != nil {
					t.Fatal(err)
				}
			}
			// Partial files and unrelated paths never enter the expiry inventory.
			for _, name := range []string{"unknown", "20261012T120000ZF.dump.tmp", ".dump.partial"} {
				retentionWrite(t, filepath.Join(dir, "backups/pgdump", name), "keep")
			}
			for range 2 {
				result, err := retentionRun(t, dir, env, "prune")
				if err != nil {
					t.Fatalf("prune: %v\n%s", err, result.Stderr)
				}
			}
			for _, dump := range tc.Dumps {
				_, err := os.Lstat(filepath.Join(dir, "backups/pgdump", dump.Label+".dump"))
				if os.IsNotExist(err) != slices.Contains(tc.Expire, dump.Label) || (err != nil && !os.IsNotExist(err)) {
					t.Fatalf("dump %s: %v, expiry = %v", dump.Label, err, tc.Expire)
				}
			}
			for _, name := range []string{"unknown", "20261012T120000ZF.dump.tmp", ".dump.partial"} {
				if _, err := os.Lstat(filepath.Join(dir, "backups/pgdump", name)); err != nil {
					t.Fatal(err)
				}
			}
			retentionMetricsUnchanged(t, dir)
			if trace, err := os.ReadFile(filepath.Join(dir, "trace")); !os.IsNotExist(err) {
				t.Fatalf("prune invoked a backup command: %s, %v", trace, err)
			}
		})
	}
}

func TestScheduleScriptRetentionUnsafePaths(t *testing.T) {
	t.Parallel()
	for _, unsafe := range []string{"bad.dump", "20260230T120000ZF.dump", "20261013T250000ZF.dump", "symlink", "directory", "linked directory", "linked parent", "file directory"} {
		t.Run(unsafe, func(t *testing.T) {
			t.Parallel()
			dir, env := retentionScript(t, "pgdump", 1, "3600", time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC))
			dumps := filepath.Join(dir, "backups/pgdump")
			valid := filepath.Join(dumps, "20261012T120000ZF.dump")
			retentionWrite(t, valid, "preserve on failure")
			outside := filepath.Join(dir, "outside")
			retentionWrite(t, outside, "outside")
			var err error
			switch unsafe {
			case "symlink":
				err = os.Symlink(outside, filepath.Join(dumps, "20261013T120000ZF.dump"))
			case "directory":
				err = os.Mkdir(filepath.Join(dumps, "20261013T120000ZF.dump"), 0700)
			case "linked directory":
				err = os.Rename(dumps, dumps+"-real")
				if err == nil {
					err = os.Symlink(dumps+"-real", dumps)
				}
			case "linked parent":
				parent := filepath.Join(dir, "backups")
				err = os.Rename(parent, parent+"-real")
				if err == nil {
					err = os.Symlink(parent+"-real", parent)
				}
			case "file directory":
				err = os.Rename(dumps, dumps+"-real")
				retentionWrite(t, dumps, "invalid directory")
				valid = filepath.Join(dumps+"-real", filepath.Base(valid))
			default:
				retentionWrite(t, filepath.Join(dumps, unsafe), "invalid label")
			}
			if err != nil {
				t.Fatal(err)
			}
			result, err := retentionRun(t, dir, env, "prune")
			if err == nil || !strings.Contains(string(result.Stderr), "Try:") {
				t.Fatalf("unsafe prune: %v\n%s", err, result.Stderr)
			}
			for _, name := range []string{valid, outside} {
				if _, err := os.Stat(name); err != nil {
					t.Fatal(err)
				}
			}
			retentionMetricsUnchanged(t, dir)
		})
	}
}

func TestScheduleScriptRetentionBackends(t *testing.T) {
	t.Parallel()
	for backend, want := range map[string]string{"pgbackrest": "--repo1-retention-full=3 expire", "walg": "delete retain FULL 3 --confirm"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			dir, env := retentionScript(t, backend, 3, "", time.Now())
			result, err := retentionRun(t, dir, env, "prune")
			if err != nil {
				t.Fatalf("prune: %v\n%s", err, result.Stderr)
			}
			trace, err := os.ReadFile(filepath.Join(dir, "trace"))
			if err != nil || !strings.Contains(string(trace), want) || strings.Count(string(trace), "\n") != 1 {
				t.Fatalf("expiry command: %s, %v", trace, err)
			}
			retentionMetricsUnchanged(t, dir)
		})
	}
}

func TestScheduleScriptRetentionWithoutRelease(t *testing.T) {
	t.Parallel()
	dir, env := retentionScript(t, "pgdump", 7, "3600", time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC))
	if err := os.Remove(filepath.Join(dir, "current")); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "backups/pgdump/20261013T120000ZF.dump")
	retentionWrite(t, old, "old dump")
	result, err := retentionRun(t, dir, env, "prune")
	if err != nil {
		t.Fatalf("prune without a release: %v\n%s", err, result.Stderr)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatalf("final old dump missing: %v", err)
	}
	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "backups/pgdump")); err != nil {
		t.Fatal(err)
	}
	result, err = retentionRun(t, dir, env, "prune")
	if err != nil {
		t.Fatalf("prune without a dump directory: %v\n%s", err, result.Stderr)
	}
	retentionMetricsUnchanged(t, dir)
}

func TestScheduleScriptRetentionAfterBackup(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"pgdump", "pgbackrest", "walg"} {
		for _, kind := range []string{"full", "diff", "verify"} {
			t.Run(backend+"/"+kind, func(t *testing.T) {
				t.Parallel()
				now := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
				age := ""
				if backend == "pgdump" {
					age = "86400"
				}
				dir, env := retentionScript(t, backend, 7, age, now)
				old := filepath.Join(dir, "backups/pgdump/20261013T120000ZF.dump")
				retentionWrite(t, old, "old dump")
				result, err := retentionRun(t, dir, env, kind)
				if err != nil {
					t.Fatalf("%s: %v\n%s", kind, err, result.Stderr)
				}
				if backend == "pgdump" {
					_, err := os.Stat(old)
					if os.IsNotExist(err) != (kind != "verify") {
						t.Fatalf("old dump after %s: %v", kind, err)
					}
				}
				metrics, err := os.ReadFile(filepath.Join(dir, "backups/metrics/backup.prom"))
				if err != nil {
					t.Fatal(err)
				}
				series := fmt.Sprintf("backup_last_success_timestamp_seconds{kind=\"full\"} %d\n", now.Unix())
				if backend == "pgbackrest" {
					series = strings.ReplaceAll(series, "full", "diff")
				}
				if kind == "verify" {
					series = fmt.Sprintf("backup_last_verify_timestamp_seconds %d\n", now.Unix())
				}
				if !strings.Contains(string(metrics), series) {
					t.Fatalf("missing metric %q:\n%s", series, metrics)
				}
			})
		}
	}
}

func TestScheduleScriptRetentionLock(t *testing.T) {
	dir, env := retentionScript(t, "pgdump", 7, "3600", time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC))
	retentionWrite(t, filepath.Join(dir, "backups/pgdump/20261013T120000ZF.dump"), "old dump")
	script := `set -eu
cd "$BASE"
mkfifo held release waiting
exec 7<>waiting
flock "$BASE/backups/run.lock" sh -ec 'printf "held\n" > held; read -r release < release' &
owner=$!
trap 'kill "$owner" ${prune:-} 2>/dev/null || true' 0
read -r held < held
LOCK_READY="$BASE/waiting" LOCK_MATCH=9 sh run.sh prune &
prune=$!
read -r waiting <&7
# The owner creates this invalid label before releasing the runner lock.
printf 'invalid\n' > backups/pgdump/bad.dump
printf 'release\n' > release
wait "$owner"
if wait "$prune"; then exit 1; fi
test -f backups/pgdump/20261013T120000ZF.dump
trap - 0
`
	result, err := (runexec.OSRunner{}).Run(context.Background(), runexec.Cmd{
		Name: "sh", Args: []string{"-ec", script}, Env: env, Timeout: lockScriptTimeout(t),
	})
	if err != nil || !strings.Contains(string(result.Stderr), "Try:") {
		t.Fatalf("runner lock: %v\n%s", err, result.Stderr)
	}
	retentionMetricsUnchanged(t, dir)
}
