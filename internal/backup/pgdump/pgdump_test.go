package pgdump

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/internal/backup"
	runexec "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/remote"
)

const label = "20261015T120000ZF"

func newTest(t *testing.T, r *remote.Fake) *PGDump {
	t.Helper()
	b, err := New(backup.Env{App: "my-app", Remote: r})
	if err != nil {
		t.Fatal(err)
	}
	p := b.(*PGDump)
	p.Now = func() time.Time { return time.Date(2026, 10, 15, 7, 0, 0, 0, time.FixedZone("CDT", -5*3600)) }
	t.Cleanup(func() { r.AssertDone(t) })
	return p
}

func TestBackup(t *testing.T) {
	t.Parallel()
	r := &remote.Fake{}
	p := newTest(t, r)
	r.Expect("sh", "-eu", "-c").Return("1234\n", "", 0)
	got, err := p.Backup(context.Background(), backup.Incr)
	if err != nil {
		t.Fatal(err)
	}
	if got.Label != label || got.Kind != backup.Full || got.Size != 1234 || got.RepoSize != 1234 || got.Start.Location() != time.UTC {
		t.Fatalf("backup = %+v", got)
	}
	argv := r.Calls()[0].Argv
	script := argv[3]
	for _, want := range []string{"pg_dump -Fc", "printenv POSTGRES_DB", "printenv POSTGRES_USER", "--user postgres", "umask 077", `mv -- "$tmp" "$dest"`, `chmod 600 "$tmp"`, `stat -c %s`} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q: %s", want, script)
		}
	}
	if argv[5] != "my-app" || argv[6] != "/opt/my-app/backups/pgdump" || argv[7] != label {
		t.Fatalf("unsafe arguments: %q", argv)
	}
	if strings.Contains(script, "my-app") {
		t.Fatal("app interpolated into shell script")
	}
}

func TestList(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, output string
		count        int
		bad          bool
	}{
		{"unordered", "exists\n/opt/my-app/backups/pgdump/20261015T120000ZF.dump\t20\t1792065600\n/opt/my-app/backups/pgdump/20261014T120000ZF.dump\t10\t1791979200\n", 2, false},
		{"missing", "missing\n", 0, false}, {"empty", "exists\n", 0, false},
		{"bad size", "exists\n/opt/my-app/backups/pgdump/20261015T120000ZF.dump\tbad\t1\n", 0, true},
		{"bad label", "exists\n/tmp/../../bad.dump\t1\t1\n", 0, true},
		{"bad timestamp", "exists\n/opt/my-app/backups/pgdump/20261015T120000ZF.dump\t1\tbad\n", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &remote.Fake{}
			p := newTest(t, r)
			r.Expect("sh").Return(tc.output, "", 0)
			got, err := p.List(context.Background())
			if (err != nil) != tc.bad {
				t.Fatalf("list = %v, %v", got, err)
			}
			if tc.bad {
				if !strings.Contains(err.Error(), "Try:") {
					t.Fatal(err)
				}
				return
			}
			if len(got) != tc.count {
				t.Fatalf("list = %+v", got)
			}
			if tc.count == 2 && (got[0].Size != 10 || got[1].Label != label || !got[0].Stop.Before(got[1].Stop)) {
				t.Fatalf("list = %+v", got)
			}
		})
	}
}

func TestRetention(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		value string
		want  int
		bad   bool
	}{{"", 7, false}, {"1", 1, false}, {"2", 2, false}, {"0", 0, true}, {"-1", 0, true}, {"oops", 0, true}} {
		t.Run(tc.value, func(t *testing.T) {
			t.Parallel()
			cfg := &project.Config{}
			cfg.Backups.Retention = tc.value
			b, err := New(backup.Env{App: "my-app", Remote: &remote.Fake{}, Config: cfg})
			if (err != nil) != tc.bad {
				t.Fatalf("New = %v", err)
			}
			if !tc.bad && b.(*PGDump).Retention != tc.want {
				t.Fatalf("retention = %d", b.(*PGDump).Retention)
			}
		})
	}
}

func TestExpire(t *testing.T) {
	t.Parallel()
	for _, keep := range []int{1, 2, 7} {
		t.Run(string(rune('0'+keep)), func(t *testing.T) {
			t.Parallel()
			r := &remote.Fake{}
			p := newTest(t, r)
			p.Retention = keep
			r.Expect("sh").Return("exists\n/opt/my-app/backups/pgdump/20261013T120000ZF.dump\t1\t1\n/opt/my-app/backups/pgdump/20261014T120000ZF.dump\t1\t2\n/opt/my-app/backups/pgdump/20261015T120000ZF.dump\t1\t3\n", "", 0)
			if keep < 3 {
				r.Expect("flock", "/opt/my-app/backups/run.lock", "sh").Return("", "", 0)
			}
			if err := p.Expire(context.Background()); err != nil {
				t.Fatal(err)
			}
			if keep < 3 {
				args := r.Calls()[1].Argv
				if len(args) != 8+3-keep || slices.Contains(args[8:], "/opt/my-app/backups/pgdump/"+label+".dump") {
					t.Fatalf("removed newest or incorrect count: %q", args)
				}
			}
		})
	}
}

func TestInfo(t *testing.T) {
	t.Parallel()
	for _, exists := range []bool{true, false} {
		t.Run(strconv.FormatBool(exists), func(t *testing.T) {
			t.Parallel()
			r := &remote.Fake{}
			p := newTest(t, r)
			if exists {
				expectTarget(r)
			} else {
				r.Expect("sh").Return("missing\n", "", 0)
			}
			r.Expect("docker", "compose").Return("pg_dump (PostgreSQL) 18.6\n", "", 0)
			info, err := p.Info(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if info.Stanza != "my-app" || info.Exists != exists || info.Version != "pg_dump (PostgreSQL) 18.6" {
				t.Fatalf("Info = %+v", info)
			}
			if exists && (info.Last == nil || info.Last.Label != label) {
				t.Fatalf("Last = %+v", info.Last)
			}
			if !exists && info.Last != nil {
				t.Fatalf("Last = %+v", info.Last)
			}
			args := r.Calls()[1].Argv
			if !slices.Contains(args, "/opt/my-app/current/compose.edge.yml") {
				t.Fatalf("incorrect base Compose file: %q", args)
			}
		})
	}
}

func TestFactoryValidation(t *testing.T) {
	t.Parallel()
	for _, app := range []string{"", "../app", "app;touch file", "-app", "APP", "app\n"} {
		if _, err := New(backup.Env{App: app, Remote: &remote.Fake{}}); err == nil {
			t.Errorf("accepted app %q", app)
		}
	}
	if _, err := New(backup.Env{App: "my-app"}); err == nil {
		t.Error("accepted nil runner")
	}
	if _, err := backup.NewBackend("pgdump", backup.Env{App: "my-app", Remote: &remote.Fake{}}); err != nil {
		t.Fatal(err)
	}
}

func TestBackupFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		output string
		fail   bool
	}{{"", true}, {"invalid", false}, {"-1", false}} {
		t.Run(tc.output, func(t *testing.T) {
			t.Parallel()
			r := &remote.Fake{}
			p := newTest(t, r)
			e := r.Expect("sh")
			if tc.fail {
				e.Fail(errors.New("pg_dump failed"))
			} else {
				e.Return(tc.output, "", 0)
			}
			if _, err := p.Backup(context.Background(), backup.Full); err == nil || !strings.Contains(err.Error(), "Try:") {
				t.Fatalf("Backup error = %v", err)
			}
		})
	}
}

func TestMaxAgeConstruction(t *testing.T) {
	t.Parallel()
	for _, age := range []string{"672h", "bad"} {
		cfg := &project.Config{}
		cfg.Backups.Backend = "pgdump"
		cfg.Backups.MaxAge = age
		b, err := New(backup.Env{App: "my-app", Remote: &remote.Fake{}, Config: cfg})
		if age == "bad" {
			if err == nil {
				t.Fatal("accepted invalid age")
			}
		} else if err != nil || b.(*PGDump).MaxAge != 672*time.Hour {
			t.Fatalf("New = %v, %v", b, err)
		}
	}
}

func TestRetentionFixtures(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Now   time.Time `json:"now"`
		Cases []struct {
			Name      string `json:"name"`
			Retention int    `json:"retention"`
			MaxAge    string `json:"max_age"`
			Dumps     []struct {
				Label string `json:"label"`
				Mtime int64  `json:"mtime"`
			} `json:"dumps"`
			Expire []string `json:"expire"`
		} `json:"cases"`
	}
	data, err := os.ReadFile("testdata/retention.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		for _, plan := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/plan=%t", tc.Name, plan), func(t *testing.T) {
				t.Parallel()
				r := &remote.Fake{}
				p := newTest(t, r)
				p.Now = func() time.Time { return fixture.Now.In(time.FixedZone("offset", -18000)) }
				p.Retention = tc.Retention
				cfg := &project.Config{}
				cfg.Backups.Backend = "pgdump"
				cfg.Backups.MaxAge = tc.MaxAge
				age, err := cfg.BackupMaxAge()
				p.MaxAge = age
				if err != nil {
					t.Fatal(err)
				}
				var listing strings.Builder
				listing.WriteString("exists\n")
				for _, d := range tc.Dumps {
					fmt.Fprintf(&listing, "%s/%s.dump\t1\t%d\n", p.directory(), d.Label, d.Mtime)
				}
				r.Expect("sh").Return(listing.String(), "", 0)
				var out bytes.Buffer
				p.Env.Progress = &out
				if !plan && len(tc.Expire) > 0 {
					r.Expect("flock", "/opt/my-app/backups/run.lock", "sh", "-eu", "-c").Return("", "", 0)
				}
				if plan {
					err = p.PlanExpire(context.Background())
				} else {
					err = p.Expire(context.Background())
				}
				if err != nil {
					t.Fatal(err)
				}
				switch {
				case plan:
					for _, d := range tc.Dumps {
						if strings.Contains(out.String(), d.Label) != slices.Contains(tc.Expire, d.Label) {
							t.Fatalf("plan = %q, candidates = %v", out.String(), tc.Expire)
						}
					}
					if len(r.Calls()) != 1 {
						t.Fatal("plan changed remote files")
					}
				case len(tc.Expire) > 0:
					args := r.Calls()[1].Argv
					want := make([]string, 0, len(tc.Expire))
					for _, label := range tc.Expire {
						want = append(want, p.directory()+"/"+label+".dump")
					}
					if !slices.Equal(args[8:], want) {
						t.Fatalf("removed = %v, want %v", args, want)
					}
				default:
					if len(r.Calls()) != 1 {
						t.Fatal("removed retained dumps")
					}
				}
			})
		}
	}
}

func TestExpiryShellSafety(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"regular", "symlink", "directory", "partial", "malformed", "outside", "linked directory", "missing"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(root, "dumps with 'quotes'")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(dir, label+".dump")
			outside := filepath.Join(root, label+".dump")
			if err := os.WriteFile(outside, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "symlink":
				err = os.Symlink(outside, target)
			case "directory":
				err = os.Mkdir(target, 0700)
			case "partial":
				target += ".tmp"
			case "malformed":
				target = filepath.Join(dir, "bad.dump")
			case "outside":
				target = outside
			case "linked directory":
				link := filepath.Join(root, "linked")
				err = os.Symlink(dir, link)
				dir = link
				target = filepath.Join(dir, label+".dump")
			}
			if err != nil {
				t.Fatal(err)
			}
			if kind != "symlink" && kind != "directory" && kind != "missing" {
				if err := os.WriteFile(target, []byte("dump"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			// An unsafe later candidate must prevent deletion of an earlier valid candidate.
			safe := filepath.Join(dir, "20261014T120000ZF.dump")
			if err := os.WriteFile(safe, []byte("safe"), 0600); err != nil {
				t.Fatal(err)
			}
			_, err = (runexec.OSRunner{}).Run(context.Background(), runexec.Cmd{Name: "sh", Args: []string{"-eu", "-c", expireScript, "pgdump", dir, safe, target}})
			if kind == "regular" {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Lstat(target); !os.IsNotExist(err) {
					t.Fatalf("candidate remains: %v", err)
				}
			} else {
				if err == nil {
					t.Fatal("accepted unsafe candidate")
				}
				if _, err := os.Lstat(safe); err != nil {
					t.Fatalf("removed valid file before validation: %v", err)
				}
			}
			if info, err := os.Stat(outside); err != nil || !info.Mode().IsRegular() {
				t.Fatalf("outside file = %v, %v", info, err)
			}
		})
	}
}

func TestExpiryListingSafety(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "dumps")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{label + ".dump", label + ".dump.tmp", "outside"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("dump"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "outside"), filepath.Join(dir, "20261014T120000ZF.dump")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "20261013T120000ZF.dump"), 0700); err != nil {
		t.Fatal(err)
	}
	executable(t, bin, "stat", `[ "$1" = --printf ] && [ "$3" = -- ]
printf '%s\t4\t1\n' "$4"
`)
	result, err := (runexec.OSRunner{}).Run(context.Background(), runexec.Cmd{Name: "sh", Args: []string{"-eu", "-c", listScript, "pgdump", dir}, Env: []string{"PATH=" + bin + ":" + os.Getenv("PATH")}})
	if err != nil {
		t.Fatal(err)
	}
	want := "exists\n" + filepath.Join(dir, label+".dump") + "\t4\t1\n"
	if string(result.Stdout) != want {
		t.Fatalf("listing = %q", result.Stdout)
	}
}

func TestExpiryRemovalLock(t *testing.T) {
	t.Parallel()
	r := &remote.Fake{}
	p := newTest(t, r)
	p.MaxAge = time.Hour
	r.Expect("sh").Return("exists\n"+p.directory()+"/"+label+".dump\t1\t1\n"+p.directory()+"/20261016T110000ZF.dump\t1\t2\n", "", 0)
	r.Expect("flock", "/opt/my-app/backups/run.lock").Return("", "", 0)
	p.Now = func() time.Time { return time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC) }
	if err := p.Expire(context.Background()); err != nil {
		t.Fatal(err)
	}
	args := r.Calls()[1].Argv
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	python, err := runexec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	// Keep the real lock while the child executes the recorded removal command.
	flock := `import fcntl, subprocess, sys
with open(sys.argv[1], 'w') as lock:
    fcntl.flock(lock, fcntl.LOCK_EX)
    sys.exit(subprocess.call(sys.argv[2:]))
`
	remove := `import fcntl, os, sys
with open(os.environ['EXPIRY_LOCK'], 'w') as lock:
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        pass
    else:
        sys.exit('removal ran without the runner lock')
assert sys.argv[1:3] == ['-f', '--']
for filename in sys.argv[3:]:
    os.unlink(filename)
`
	for name, script := range map[string]string{"flock": flock, "rm": remove} {
		if err := runexec.WriteExecutable(filepath.Join(bin, name), []byte("#!"+python+"\n"+script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	lock := filepath.Join(root, "run.lock")
	args[1] = lock
	args[7] = root
	target := filepath.Join(root, label+".dump")
	args[8] = target
	if err := os.WriteFile(target, []byte("dump"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := (runexec.OSRunner{}).Run(context.Background(), runexec.Cmd{Name: args[0], Args: args[1:], Env: []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "EXPIRY_LOCK=" + lock}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("dump remains: %v", err)
	}
}

func TestExpiryRejectsUnsafeInventory(t *testing.T) {
	t.Parallel()
	for _, record := range []string{
		"/tmp/20261013T120000ZF.dump\t1\t1",
		"/opt/my-app/backups/pgdump/20260230T120000ZF.dump\t1\t1",
		"/opt/my-app/backups/pgdump/20261013T120000ZF.dump.tmp\t1\t1",
		"/opt/my-app/backups/pgdump/../20261013T120000ZF.dump\t1\t1",
	} {
		for _, plan := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/plan=%t", record, plan), func(t *testing.T) {
				t.Parallel()
				r := &remote.Fake{}
				p := newTest(t, r)
				p.MaxAge = time.Hour
				r.Expect("sh").Return("exists\n"+record+"\n", "", 0)
				var err error
				if plan {
					err = p.PlanExpire(context.Background())
				} else {
					err = p.Expire(context.Background())
				}
				if err == nil || !strings.Contains(err.Error(), "Try:") {
					t.Fatalf("unsafe inventory = %v", err)
				}
				if len(r.Calls()) != 1 {
					t.Fatal("removed an unsafe path")
				}
			})
		}
	}
}
