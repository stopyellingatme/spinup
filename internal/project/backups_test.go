package project

import (
	"fmt"
	"testing"
	"time"
)

func TestBackupMaxAge(t *testing.T) {
	t.Parallel()
	invalid := "backups.max_age is invalid because it must be a duration from 1h to 87600h\nTry: set [backups] max_age = \"672h\", or omit max_age."
	for _, tc := range []struct {
		value string
		want  time.Duration
		bad   bool
	}{
		{"", 0, false}, {"1h", time.Hour, false}, {"60m", time.Hour, false},
		{"1h30m", 90 * time.Minute, false}, {"672h", 672 * time.Hour, false},
		{"87600h", 87600 * time.Hour, false}, {"0", 0, true}, {"-1h", 0, true},
		{"59m59.999999999s", 0, true}, {"87600h1ns", 0, true}, {"28d", 0, true},
		{"999999999999999999h", 0, true}, {" 1h", 0, true}, {" ", 0, true},
	} {
		t.Run(tc.value, func(t *testing.T) {
			t.Parallel()
			c := &Config{}
			c.Backups.Backend = "pgdump"
			c.Backups.MaxAge = tc.value
			got, err := c.BackupMaxAge()
			if tc.bad {
				if err == nil || err.Error() != invalid {
					t.Fatalf("BackupMaxAge = %v, %v", got, err)
				}
			} else if err != nil || got != tc.want {
				t.Fatalf("BackupMaxAge = %v, %v", got, err)
			}
		})
	}
	for _, backend := range []string{"", "pgbackrest", "walg", "unknown"} {
		t.Run("backend_"+backend, func(t *testing.T) {
			t.Parallel()
			c := &Config{}
			c.Backups.Backend = backend
			if got, err := c.BackupMaxAge(); got != 0 || err != nil {
				t.Fatalf("disabled = %v, %v", got, err)
			}
			c.Backups.MaxAge = "672h"
			name := backend
			if name == "" {
				name = "pgbackrest"
			}
			want := fmt.Sprintf("backups.max_age is unavailable for backend %s\nTry: select [backups] backend = \"pgdump\", or omit max_age.", name)
			if _, err := c.BackupMaxAge(); err == nil || err.Error() != want {
				t.Fatalf("unsupported = %v", err)
			}
		})
	}
}

func TestBackupMaxAgeValidation(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"pgdump", "pgbackrest", "walg"} {
		c, err := Parse([]byte("[app]\nname = 'app'\nmodule = 'example.com/app'\n[backups]\nbackend = '" + backend + "'\nmax_age = '672h'\n"))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Validate(); (err != nil) != (backend != "pgdump") {
			t.Fatalf("Validate %s = %v", backend, err)
		}
	}
}
