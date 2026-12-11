package backup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/remote"
)

// TestOpenRefusesMaxAgeOnOtherBackends covers every backup command that opens
// the backend, such as prune: max_age works only with pgdump.
func TestOpenRefusesMaxAgeOnOtherBackends(t *testing.T) {
	for _, backend := range []string{"", "pgbackrest", "walg"} {
		t.Run(backend, func(t *testing.T) {
			dir := newProject(t, true, "", nil)
			f, err := os.OpenFile(filepath.Join(dir, "spinup.toml"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteString("\n[backups]\nbackend = \"" + backend + "\"\nmax_age = \"672h\"\n")
			if closeErr := f.Close(); err != nil || closeErr != nil {
				t.Fatalf("write config: %v %v", err, closeErr)
			}
			vm := &remote.Fake{}
			_, s, err := Open(Options{Dir: dir, Env: "staging", Remote: vm})
			if err == nil {
				s.Close()
				t.Fatal("Open accepted max_age for a backend other than pgdump")
			}
			if !strings.Contains(err.Error(), "max_age") || !strings.Contains(err.Error(), "Try:") {
				t.Fatalf("error: %v", err)
			}
			vm.AssertDone(t)
		})
	}
}
