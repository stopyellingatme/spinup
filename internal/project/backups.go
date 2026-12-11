package project

import "time"

// BackupMaxAge returns the parsed [backups] max_age, or zero when the age
// rule is off. Stub from the main-loop pre-seed: unit M9g-11 replaces it
// with the parser and the errors of ADR 0059 §5.3.
func (c *Config) BackupMaxAge() (time.Duration, error) {
	return 0, nil
}
