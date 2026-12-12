package deploy

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	runexec "github.com/stopyellingatme/spinup/internal/exec"
)

func TestDeletionDirectoryPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "deletions")
	run := func() {
		t.Helper()
		_, err := (runexec.OSRunner{}).Run(context.Background(), runexec.Cmd{Name: "sh", Args: []string{"-c", deletionsDirScript, "spinup-deletions", dir, strconv.Itoa(os.Getuid()), strconv.Itoa(os.Getgid())}})
		if err != nil {
			t.Fatal(err)
		}
	}
	run()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0700 {
		t.Fatalf("directory mode = %v", info.Mode())
	}
	owner := reflect.Indirect(reflect.ValueOf(info.Sys()))
	uid, gid := owner.FieldByName("Uid"), owner.FieldByName("Gid")
	if uid.IsValid() && gid.IsValid() && (uid.Uint() != uint64(os.Getuid()) || gid.Uint() != uint64(os.Getgid())) {
		t.Fatalf("owner = %v", info.Sys())
	}
	sentinel := filepath.Join(dir, "tenants.jsonl")
	if err := os.WriteFile(sentinel, []byte("synthetic\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run()
	data, err := os.ReadFile(sentinel)
	if err != nil || string(data) != "synthetic\n" {
		t.Fatalf("existing list = %q, %v", data, err)
	}
}
