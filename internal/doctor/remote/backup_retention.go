package remote

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/stopyellingatme/spinup/internal/doctor"
	"github.com/stopyellingatme/spinup/internal/modules"
	sshremote "github.com/stopyellingatme/spinup/internal/remote"
)

func init() {
	doctor.Register(doctor.Check{ID: "remote-backup-retention", Title: "Backup retention", Scope: doctor.Remote, Run: backupRetention})
}

// Read labels and file types. File modification times must not renew dump age.
const retentionInventoryScript = `dir=$1
[ "$(cd -P -- "$dir" && pwd)" = "$dir" ] || exit 1
[ -r "$dir" ] && [ -x "$dir" ] || exit 1
for file in "$dir"/*.dump; do
 [ -e "$file" ] || [ -L "$file" ] || continue
 [ -f "$file" ] && [ ! -L "$file" ] || exit 1
 printf '%s\tf\n' "${file##*/}"
done`

func backupRetention(ctx context.Context, c *doctor.Context) doctor.Result {
	r, config, _, skip, ok := remoteRunner(c)
	if !ok {
		return skip
	}
	if !modules.Enabled(config, "backups") {
		return doctor.Result{Status: doctor.OK, Message: "The backups module is not enabled."}
	}
	maxAge, err := config.BackupMaxAge()
	if err != nil {
		message, remedy, _ := strings.Cut(err.Error(), "\nTry: ")
		return doctor.Result{Status: doctor.Fail, Message: message, Try: remedy}
	}
	if maxAge == 0 {
		return doctor.Result{Status: doctor.OK, Message: "The backup age policy is disabled."}
	}
	now, ok := c.Deps["now"].(time.Time)
	if !ok {
		now = time.Now()
	}
	out, err := run(ctx, r, "sh", "-eu", "-c", retentionInventoryScript, "doctor-backup-retention", appPath(config, "/backups/pgdump"))
	result := retainedDumps(out, err, now.UTC().Add(-maxAge))
	if result.Status == doctor.Fail {
		result.Try = "Inspect the dump directory, then run spinup backup prune --plan --env " + c.Env + "."
	}
	timer := "spinup-" + config.App.Name + "-backup-prune"
	finding := pruneSchedule(ctx, r, timer)
	if finding != "" {
		if result.Status == doctor.OK {
			result.Status = doctor.Warn
		}
		result.Message += " " + finding
		if result.Try != "" {
			result.Try += " "
		}
		result.Try += "Run spinup server bootstrap --env " + c.Env + ", then spinup backup schedule --env " + c.Env + "."
	}
	return result
}

func retainedDumps(inventory string, readErr error, cutoff time.Time) doctor.Result {
	unreadable := doctor.Result{Status: doctor.Fail, Message: "Cannot check the dump inventory because it is unreadable or invalid."}
	if readErr != nil {
		return unreadable
	}
	expired := 0
	for record := range strings.SplitSeq(inventory, "\n") {
		if record == "" {
			continue
		}
		name, kind, ok := strings.Cut(record, "\t")
		if !ok || kind != "f" || !strings.HasSuffix(name, "F.dump") {
			return unreadable
		}
		label := strings.TrimSuffix(name, "F.dump")
		created, err := time.Parse("20060102T150405Z", label)
		if err != nil || created.Format("20060102T150405Z") != label {
			return unreadable
		}
		if !created.After(cutoff) {
			expired++
		}
	}
	if expired > 0 {
		return doctor.Result{Status: doctor.Fail, Message: fmt.Sprintf("The dump inventory contains %d expired retained dump(s).", expired)}
	}
	return doctor.Result{Status: doctor.OK, Message: "All retained dumps are within the configured maximum age."}
}

func pruneSchedule(ctx context.Context, r sshremote.Runner, unit string) string {
	var findings []string
	for _, suffix := range []string{"timer", "service"} {
		out, err := run(ctx, r, "systemctl", "show", unit+"."+suffix, "--property=LoadState,UnitFileState,ActiveState,Result")
		state := make(map[string]string)
		for line := range strings.SplitSeq(out, "\n") {
			key, value, ok := strings.Cut(line, "=")
			if ok {
				state[key] = value
			}
		}
		reason := ""
		switch {
		case err != nil || state["LoadState"] == "":
			reason = "cannot be inspected"
		case state["LoadState"] != "loaded":
			reason = "is absent or cannot load"
		case state["ActiveState"] == "failed" || state["Result"] != "success":
			reason = "failed or has no readable result"
		case suffix == "timer" && state["UnitFileState"] != "enabled":
			reason = "is disabled"
		case suffix == "timer" && state["ActiveState"] != "active":
			reason = "is inactive"
		case state["ActiveState"] == "":
			reason = "has no readable state"
		}
		if reason != "" {
			findings = append(findings, "The prune "+suffix+" "+reason+".")
		}
	}
	return strings.Join(findings, " ")
}
