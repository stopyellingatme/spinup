package project

import (
	"fmt"
	"time"
)

// BackupMaxAge returns the maximum dump age, or zero when age expiry is disabled.
func (c *Config) BackupMaxAge() (time.Duration, error) {
	if c == nil || c.Backups.MaxAge == "" {
		return 0, nil
	}
	age, err := time.ParseDuration(c.Backups.MaxAge)
	if err != nil || age < time.Hour || age > 87600*time.Hour {
		return 0, fmt.Errorf("backups.max_age is invalid because it must be a duration from 1h to 87600h\nTry: %s", `set [backups] max_age = "672h", or omit max_age.`)
	}
	backend := c.Backups.Backend
	if backend == "" {
		backend = "pgbackrest"
	}
	if backend != "pgdump" {
		return 0, fmt.Errorf("backups.max_age is unavailable for backend %s\nTry: %s", backend, `select [backups] backend = "pgdump", or omit max_age.`)
	}
	return age, nil
}
