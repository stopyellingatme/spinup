package backup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/stopyellingatme/spinup/internal/deploy"
	runexec "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/remote"
)

// DeletionsOptions selects the environment and the local copy of the delete list.
type DeletionsOptions struct {
	Options
	// File overrides ~/.config/spinup/deletions/<app>-<env>.jsonl.
	File string
}

type deletion struct {
	V         int       `json:"v"`
	TenantID  int64     `json:"tenant_id"`
	RemovedAt time.Time `json:"removed_at"`
}

func init() {
	deploy.RegisterPostRelease(deploy.Hook{Name: "backup-deletions", Run: func(ctx context.Context, c *deploy.HookContext) error {
		return syncDeletions(ctx, c.Remote, c.App, c.Env.Name, "", false)
	}})
}

// PullDeletions merges both lists into the local copy.
func PullDeletions(ctx context.Context, o DeletionsOptions) error {
	return deletionsCommand(ctx, o, false)
}

// PushDeletions appends local tenant IDs that the VM list does not contain.
func PushDeletions(ctx context.Context, o DeletionsOptions) error {
	return deletionsCommand(ctx, o, true)
}

func deletionsCommand(ctx context.Context, o DeletionsOptions, push bool) (err error) {
	if o.Env == "" {
		return errors.New("select delete list environment: --env is missing\nTry: pass --env <environment>")
	}
	dir := o.Dir
	if dir == "" {
		dir = "."
	}
	root, err := project.FindRoot(dir)
	if err != nil {
		return fmt.Errorf("find the spinup project: %w\nTry: run inside a spinup project or pass --dir", err)
	}
	config, err := project.Load(root)
	if err != nil {
		return fmt.Errorf("load the spinup project: %w\nTry: correct spinup.toml", err)
	}
	env, err := config.ResolveEnv(o.Env)
	if err != nil {
		return fmt.Errorf("select delete list environment: %w\nTry: check --env and spinup.toml", err)
	}
	vm := o.Remote
	if vm == nil {
		host, hostErr := remote.HostFromEnv(env)
		if hostErr != nil {
			return hostErr
		}
		runner := o.Runner
		if runner == nil {
			runner = runexec.OSRunner{}
		}
		vm = remote.New(host, runner, remote.Options{})
		defer func() { _ = vm.Close(context.WithoutCancel(ctx)) }()
	}
	_, errOut := writers(o.Options)
	lock, err := deploy.AcquireLock(ctx, vm, config.App.Name, deploy.LockOptions{Release: "backup-deletions", Warn: errOut})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		err = errors.Join(err, lock.Release(cleanup))
	}()
	ctx, cancel := context.WithCancelCause(ctx)
	stopHeartbeat := restoreHeartbeat(ctx, cancel, lock)
	defer stopHeartbeat()
	defer cancel(nil)
	return syncDeletions(ctx, vm, config.App.Name, env.Name, o.File, push)
}

const readDeletionsScript = `if [ ! -e "$1" ]; then exit 0; fi
cat -- "$1"`

// Each append preserves the VM file while the worker can append its own lines.
const appendDeletionsScript = `umask 077
if [ -s "$1" ] && [ "$(tail -c 1 -- "$1")" != "" ]; then
 printf '\n' >> "$1" || exit 1
fi
while IFS= read -r line; do
 printf '%s\n' "$line" >> "$1" || exit 1
done
sync "$1"`

func syncDeletions(ctx context.Context, vm remote.Runner, app, env, file string, push bool) error {
	if file == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("find the delete list copy: %w\nTry: set HOME or pass --file", err)
		}
		file = filepath.Join(home, ".config", "spinup", "deletions", app+"-"+env+".jsonl")
	}
	local, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return deletionFileError("read", file, err)
	}
	localLines, err := parseDeletions(file, local)
	if err != nil {
		return err
	}
	path := "/opt/" + app + "/deletions/tenants.jsonl"
	result, err := vm.Run(ctx, remote.Cmd{Argv: []string{"sh", "-c", readDeletionsScript, "spinup-deletions-read", path}})
	if err != nil {
		return deletionFileError("read", path, err)
	}
	vmLines, err := parseDeletions(path, result.Stdout)
	if err != nil {
		return err
	}
	if !push {
		return writeDeletions(file, mergeDeletions(append(localLines, vmLines...)))
	}
	existing := map[int64]bool{}
	for _, d := range vmLines {
		existing[d.TenantID] = true
	}
	var missing []deletion
	for _, d := range mergeDeletions(localLines) {
		if !existing[d.TenantID] {
			missing = append(missing, d)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	_, err = vm.Run(ctx, remote.Cmd{Argv: []string{"sh", "-c", appendDeletionsScript, "spinup-deletions-append", path}, Stdin: bytes.NewReader(encodeDeletions(missing))})
	if err != nil {
		return deletionFileError("append", path, err)
	}
	return nil
}

func parseDeletions(path string, raw []byte) ([]deletion, error) {
	var lines []deletion
	scan := bufio.NewScanner(bytes.NewReader(raw))
	scan.Buffer(make([]byte, 4096), 1024*1024)
	line := 0
	for scan.Scan() {
		line++
		var d deletion
		dec := json.NewDecoder(bytes.NewReader(scan.Bytes()))
		dec.DisallowUnknownFields()
		err := dec.Decode(&d)
		d.RemovedAt = d.RemovedAt.UTC()
		var extra any
		if err != nil || !utf8.Valid(scan.Bytes()) || !errors.Is(dec.Decode(&extra), io.EOF) || d.V != 1 || d.TenantID <= 0 || d.RemovedAt.IsZero() || d.RemovedAt.Year() < 0 || d.RemovedAt.Year() > 9999 {
			return nil, fmt.Errorf("parse delete list %s: invalid line %d\nTry: correct that line before synchronizing the delete list", path, line)
		}
		lines = append(lines, d)
	}
	if err := scan.Err(); err != nil {
		return nil, fmt.Errorf("read delete list %s: line %d: %w\nTry: check the file and its line length", path, line+1, err)
	}
	return lines, nil
}

func mergeDeletions(lines []deletion) []deletion {
	byID := map[int64]deletion{}
	for _, d := range lines {
		if old, ok := byID[d.TenantID]; !ok || d.RemovedAt.Before(old.RemovedAt) {
			byID[d.TenantID] = d
		}
	}
	merged := make([]deletion, 0, len(byID))
	for _, d := range byID {
		merged = append(merged, d)
	}
	slices.SortFunc(merged, func(a, b deletion) int {
		if n := a.RemovedAt.Compare(b.RemovedAt); n != 0 {
			return n
		}
		if a.TenantID < b.TenantID {
			return -1
		}
		if a.TenantID > b.TenantID {
			return 1
		}
		return 0
	})
	return merged
}

func encodeDeletions(lines []deletion) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, d := range lines {
		// Validated timestamps fit the JSON time format.
		_ = enc.Encode(d)
	}
	return buf.Bytes()
}

func writeDeletions(path string, lines []deletion) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return deletionFileError("create the directory for", path, err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".deletions-*")
	if err != nil {
		return deletionFileError("create a temporary copy of", path, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(encodeDeletions(lines))
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return deletionFileError("write", path, err)
	}
	return nil
}

func deletionFileError(action, path string, err error) error {
	return fmt.Errorf("%s delete list %s: %w\nTry: check the file permissions, disk space, and SSH connection, then retry", action, path, err)
}
