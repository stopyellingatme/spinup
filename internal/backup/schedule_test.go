package backup

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/remote"
)

var expectedScheduleTimers = []string{
	"spinup-todo-backup-full.timer",
	"spinup-todo-backup-diff.timer",
	"spinup-todo-backup-verify.timer",
	"spinup-todo-backup-prune.timer",
}

func TestSchedule(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"install", "remove", "plan", "remove-plan", "no-systemd"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			dir := newProject(t, true, "", nil)
			f := &remote.Fake{}
			var out strings.Builder
			plan := strings.Contains(mode, "plan")
			remove := strings.HasPrefix(mode, "remove")
			if !plan {
				probe := f.Expect("sh", "-ec", systemdProbe)
				if mode == "no-systemd" {
					probe.Return("", "", 1)
				}
				if mode == "install" || mode == "remove" {
					if mode == "install" {
						expectCalendars(f)
					}
					for _, argv := range schedulePrivileges("todo", mode == "remove") {
						f.Expect(append([]string{"sudo", "-n", "-ll", "--"}, argv...)...).Return("Sudoers entry:\n    RunAsUsers: root\n    Options: !authenticate\n", "", 0)
					}
				}
				if mode == "install" {
					f.Expect("mkdir", "-p")
					f.Expect("chmod", "0755")
					f.ExpectUpload("/opt/todo/backups/run.sh")
					f.ExpectUpload("/opt/todo/backups/backend")
					f.ExpectUpload("/opt/todo/backups/pgbackrest.conf")
					for _, kind := range []string{"full", "diff", "verify", "prune"} {
						for _, ext := range []string{"service", "timer"} {
							name := "spinup-todo-backup-" + kind + "." + ext
							f.ExpectUpload("/opt/todo/backups/" + name)
							f.Expect("sudo", "-n", "install", "-m", "0644", "/opt/todo/backups/"+name, "/etc/systemd/system/"+name)
							f.Expect("rm", "-f", "/opt/todo/backups/"+name)
						}
					}
					f.Expect("sudo", "-n", "systemctl", "daemon-reload")
					for _, timer := range expectedScheduleTimers {
						f.Expect("sudo", "-n", "systemctl", "enable", "--now", timer)
					}
					f.Expect(append([]string{"systemctl", "list-timers", "--all", "--no-pager"}, expectedScheduleTimers...)...).Return("timers installed\n", "", 0)
				}
				if mode == "remove" {
					for _, timer := range expectedScheduleTimers {
						f.Expect("sudo", "-n", "systemctl", "disable", "--now", timer)
						f.Expect("systemctl", "show", "--property=ActiveState", "--value", timer).Return("inactive\n", "", 0)
					}
					remove := []string{"sudo", "-n", "rm", "-f"}
					for _, timer := range expectedScheduleTimers {
						remove = append(remove, "/etc/systemd/system/"+timer, "/etc/systemd/system/"+strings.TrimSuffix(timer, ".timer")+".service")
					}
					f.Expect(remove...)
					f.Expect("sudo", "-n", "systemctl", "daemon-reload")
				}
			}
			o := ScheduleOptions{Options: Options{Dir: dir, Env: "staging", Remote: f, Out: &out}, Plan: plan, Remove: remove}
			err := Schedule(context.Background(), o)
			if mode == "no-systemd" {
				if err == nil || !strings.Contains(err.Error(), "Try:") {
					t.Fatalf("error = %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			f.AssertDone(t)
			if mode == "plan" {
				if len(f.Calls()) != 0 || len(f.Uploads()) != 0 || !strings.Contains(out.String(), "OnCalendar=Sun *-*-* 03:00:00") {
					t.Fatalf("plan = %q, calls = %v", out.String(), f.Calls())
				}
				for _, want := range []string{"# deploy/systemd/spinup-todo-backup-prune.service", "# deploy/systemd/spinup-todo-backup-prune.timer", "ExecStart=/opt/todo/backups/run.sh prune", "sudo -n systemctl enable --now " + strings.Join(expectedScheduleTimers, " ")} {
					if !strings.Contains(out.String(), want) {
						t.Errorf("plan missing %q", want)
					}
				}
			}
			if mode == "remove-plan" {
				want := "sudo -n systemctl disable --now " + strings.Join(expectedScheduleTimers, " ") + "\nremove /etc/systemd/system/spinup-todo-backup-{full,diff,verify,prune}.{service,timer}\nsudo -n systemctl daemon-reload\n"
				if out.String() != want {
					t.Fatalf("remove plan = %q, want %q", out.String(), want)
				}
			}
			if plan {
				first := out.String()
				out.Reset()
				if err := Schedule(context.Background(), o); err != nil {
					t.Fatal(err)
				}
				if first != out.String() || len(f.Calls()) != 0 || len(f.Uploads()) != 0 {
					t.Fatal("plan changed or contacted the remote runner")
				}
			}
			if mode == "remove" {
				calls := f.Calls()
				want := []string{"sudo", "-n", "systemctl", "daemon-reload"}
				if !slices.Equal(calls[len(calls)-1].Argv, want) {
					t.Fatalf("remove command = %q, want %q", calls[len(calls)-1].Argv, want)
				}
			}
			if mode == "install" {
				uploads := f.Uploads()
				if len(uploads) != 11 || uploads[0].Mode != 0755 || !strings.Contains(string(uploads[3].Data), "User=deploy\n") {
					t.Fatalf("uploads = %+v", uploads)
				}
			}
		})
	}
}

func TestScheduleConfiguration(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, full, user, backend, retention string
		invalid                              bool
	}{
		{name: "custom", full: "Mon *-*-* 05:00:00 UTC", user: "operator", backend: "pgdump", retention: "9"},
		{name: "calendar injection", full: "daily\nUser=root", invalid: true},
		{name: "user injection", user: "root\nExecStart=bad", invalid: true},
		{name: "unknown backend", backend: "other", invalid: true},
		{name: "invalid retention", retention: "bad", invalid: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := &project.Config{}
			c.App.Name = "todo"
			c.Backups.ScheduleFull = tt.full
			c.Backups.Backend = tt.backend
			c.Backups.Retention = tt.retention
			files, err := scheduleFiles(c, project.Env{User: tt.user})
			if tt.invalid {
				if err == nil || !strings.Contains(err.Error(), "Try:") {
					t.Fatalf("error = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var text strings.Builder
			for _, f := range files {
				text.Write(f.Data)
			}
			for _, want := range []string{"OnCalendar=" + tt.full, "User=" + tt.user, "retention='9'"} {
				if !strings.Contains(text.String(), want) {
					t.Errorf("render missing %q", want)
				}
			}
		})
	}
}

func TestScheduleStatus(t *testing.T) {
	t.Parallel()
	f := &remote.Fake{}
	var out strings.Builder
	f.Expect("sh", "-ec").Return("timers\nbackup metrics:\nbackup_last_verify_ok 1\n", "", 0)
	if err := ShowScheduleStatus(context.Background(), f, "todo", &out); err != nil {
		t.Fatal(err)
	}
	f.AssertDone(t)
	if !strings.Contains(out.String(), "backup_last_verify_ok 1") {
		t.Fatalf("status = %q", out.String())
	}
	script := f.Calls()[0].Argv[2]
	for _, want := range []string{"systemctl list-timers --all --no-pager", "/opt/todo/backups/metrics/backup.prom"} {
		if !strings.Contains(script, want) {
			t.Errorf("probe missing %q", want)
		}
	}
	for _, timer := range expectedScheduleTimers {
		if !strings.Contains(script, "[ -f '/etc/systemd/system/"+timer+"' ]") || !strings.Contains(script, " '"+timer+"'") {
			t.Errorf("status missing %s: %s", timer, script)
		}
	}
}

func TestScheduleDefaults(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ backend, retention string }{{"pgdump", "7"}, {"pgbackrest", "4"}} {
		t.Run(tt.backend, func(t *testing.T) {
			t.Parallel()
			c := &project.Config{}
			c.App.Name = "todo"
			c.Backups.Backend = tt.backend
			files, err := scheduleFiles(c, project.Env{})
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range files {
				if file.Path == "deploy/backups/run.sh" && !strings.Contains(string(file.Data), "retention='"+tt.retention+"'") {
					t.Fatalf("wrong retention for %s", tt.backend)
				}
				if strings.HasSuffix(file.Path, "-diff.timer") && !strings.Contains(string(file.Data), "OnCalendar=Mon..Sat *-*-* 03:00:00") {
					t.Fatal("default diff includes Sunday")
				}
			}
		})
	}
}

func TestScheduleWhitespaceCalendar(t *testing.T) {
	t.Parallel()
	c := &project.Config{}
	c.App.Name = "todo"
	c.Backups.ScheduleFull = " \t "
	if _, err := scheduleFiles(c, project.Env{}); err == nil {
		t.Fatal("accepted whitespace calendar")
	}
}

func expectCalendars(f *remote.Fake) {
	for _, calendar := range []string{"Sun *-*-* 03:00:00", "Mon..Sat *-*-* 03:00:00", "Sat *-*-* 04:00:00", "*-*-* 00:00:00 UTC"} {
		f.Expect("systemd-analyze", "calendar", "--", calendar)
	}
}

func TestSchedulePreflight(t *testing.T) {
	t.Parallel()
	for _, remove := range []bool{false, true} {
		for denied, command := range schedulePrivileges("todo", remove) {
			t.Run(strings.Join(command, " "), func(t *testing.T) {
				t.Parallel()
				dir := newProject(t, true, "", nil)
				f := &remote.Fake{}
				f.Expect("sh", "-ec", systemdProbe)
				if !remove {
					expectCalendars(f)
				}
				for i, argv := range schedulePrivileges("todo", remove) {
					expectation := f.Expect(append([]string{"sudo", "-n", "-ll", "--"}, argv...)...).Return("Sudoers entry:\n    RunAsUsers: root\n    Options: !authenticate\n", "", 0)
					if i == denied {
						expectation.Return("", "password required", 1)
						break
					}
				}
				err := Schedule(context.Background(), ScheduleOptions{Options: Options{Dir: dir, Env: "staging", Remote: f}, Remove: remove})
				hint := "Try: re-run spinup server bootstrap"
				if remove && command[0] == "rm" {
					hint = "Try: re-run spinup server bootstrap for this environment, which permits rm -f"
				}
				if err == nil || !strings.Contains(err.Error(), hint) {
					t.Fatalf("error = %v", err)
				}
				if len(f.Uploads()) != 0 {
					t.Fatal("uploaded files before sudo check")
				}
				f.AssertDone(t)
			})
		}
	}
}

func TestScheduleInvalidCalendarBeforeUpload(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"schedule_full", "schedule_diff", "schedule_verify"} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			dir := newProject(t, true, "", nil)
			file, err := os.OpenFile(filepath.Join(dir, "spinup.toml"), os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			_, err = file.WriteString("\n[backups]\n" + key + " = \"garbage\"\n")
			if err != nil {
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			f := &remote.Fake{}
			f.Expect("sh", "-ec", systemdProbe)
			for _, item := range []struct{ key, value string }{{"schedule_full", "Sun *-*-* 03:00:00"}, {"schedule_diff", "Mon..Sat *-*-* 03:00:00"}, {"schedule_verify", "Sat *-*-* 04:00:00"}} {
				if item.key == key {
					f.Expect("systemd-analyze", "calendar", "--", "garbage").Return("", "Invalid calendar specification", 1)
					break
				}
				f.Expect("systemd-analyze", "calendar", "--", item.value)
			}
			err = Schedule(context.Background(), ScheduleOptions{Options: Options{Dir: dir, Env: "staging", Remote: f}})
			if err == nil || !strings.Contains(err.Error(), "Try: correct [backups]") {
				t.Fatalf("error = %v", err)
			}
			if len(f.Uploads()) != 0 {
				t.Fatal("uploaded invalid calendar")
			}
			f.AssertDone(t)
		})
	}
}

func TestScheduleRejectsPasswordRule(t *testing.T) {
	t.Parallel()
	dir := newProject(t, true, "", nil)
	f := &remote.Fake{}
	f.Expect("sh", "-ec", systemdProbe)
	expectCalendars(f)
	f.Expect("sudo", "-n", "-ll", "--", "systemctl", "daemon-reload").Return("Sudoers entry:\n    Options: authenticate\n    Commands:\n        /usr/bin/systemctl daemon-reload\n", "", 0)
	err := Schedule(context.Background(), ScheduleOptions{Options: Options{Dir: dir, Env: "staging", Remote: f}})
	if err == nil || !strings.Contains(err.Error(), "Try: re-run spinup server bootstrap") {
		t.Fatalf("error = %v", err)
	}
	if len(f.Uploads()) != 0 {
		t.Fatal("uploaded before passwordless sudo check")
	}
	f.AssertDone(t)
}

func TestSchedulePruneRender(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ backend, age, seconds string }{
		{"pgdump", "672h", "2419200"},
		{"pgdump", "1h0.9s", "3600"},
		{"pgdump", "87600h", "315360000"},
		{"pgdump", "", "0"},
		{"pgbackrest", "", "0"},
		{"walg", "", "0"},
	} {
		t.Run(tt.backend+"/"+tt.age, func(t *testing.T) {
			t.Parallel()
			c := &project.Config{}
			c.App.Name = "todo"
			c.Backups.Backend, c.Backups.MaxAge = tt.backend, tt.age
			files, err := scheduleFiles(c, project.Env{User: "operator"})
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]string{
				"deploy/backups/run.sh":                           "max_age_seconds='" + tt.seconds + "'\n",
				"deploy/systemd/spinup-todo-backup-prune.service": "[Service]\nType=oneshot\nUser=operator\nExecStart=/opt/todo/backups/run.sh prune\n",
				"deploy/systemd/spinup-todo-backup-prune.timer":   "[Timer]\nOnCalendar=*-*-* 00:00:00 UTC\nOnBootSec=5m\nPersistent=true\nRandomizedDelaySec=0\nAccuracySec=1min\n\n[Install]\nWantedBy=timers.target\n",
			}
			for _, file := range files {
				if text, ok := want[file.Path]; ok {
					if file.Class != "managed" || !strings.Contains(string(file.Data), text) {
						t.Errorf("render %s: class=%s, missing %q", file.Path, file.Class, text)
					}
					delete(want, file.Path)
				}
			}
			if len(want) != 0 {
				t.Fatalf("missing rendered files: %v", want)
			}
		})
	}
}

func TestScheduleInvalidMaxAge(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ backend, age string }{
		{"pgdump", "invalid"}, {"pgdump", "0"}, {"pgdump", "59m"},
		{"pgdump", "87601h"}, {"pgdump", "1h\nUser=root"},
		{"pgbackrest", "672h"}, {"walg", "672h"}, {"", "672h"},
	} {
		t.Run(tt.backend+"/"+tt.age, func(t *testing.T) {
			t.Parallel()
			c := &project.Config{}
			c.App.Name = "todo"
			c.Backups.Backend, c.Backups.MaxAge = tt.backend, tt.age
			files, err := scheduleFiles(c, project.Env{})
			if err == nil || !strings.Contains(err.Error(), "backups.max_age") || !strings.Contains(err.Error(), "\nTry:") || len(files) != 0 {
				t.Fatalf("file count=%d, error=%v", len(files), err)
			}
		})
	}
}

func TestSchedulePrunePrivileges(t *testing.T) {
	t.Parallel()
	for _, remove := range []bool{false, true} {
		commands := schedulePrivileges("todo", remove)
		action, count := "enable", 13
		if remove {
			action, count = "disable", 6
		}
		if len(commands) != count {
			t.Errorf("remove=%v: got %d privilege checks, want %d", remove, len(commands), count)
		}
		want := []string{"systemctl", action, "--now", "spinup-todo-backup-prune.timer"}
		if !slices.ContainsFunc(commands, func(command []string) bool { return slices.Equal(command, want) }) {
			t.Errorf("missing prune privilege: %v", want)
		}
		if remove {
			want := []string{"rm", "-f"}
			for _, timer := range expectedScheduleTimers {
				want = append(want, "/etc/systemd/system/"+timer, "/etc/systemd/system/"+strings.TrimSuffix(timer, ".timer")+".service")
			}
			if !slices.Equal(commands[len(commands)-1], want) {
				t.Errorf("removal privilege = %v, want %v", commands[len(commands)-1], want)
			}
		} else {
			for _, ext := range []string{"service", "timer"} {
				name := "spinup-todo-backup-prune." + ext
				want := []string{"install", "-m", "0644", "/opt/todo/backups/" + name, "/etc/systemd/system/" + name}
				if !slices.ContainsFunc(commands, func(command []string) bool { return slices.Equal(command, want) }) {
					t.Errorf("missing prune installation privilege: %v", want)
				}
			}
		}
	}
}
