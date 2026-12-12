package tenants

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"
)

// WithWait sets a positive wait. The default is TENANT_DELETE_WAIT_DAYS.
func WithWait(d time.Duration) Option { return func(s *Service) { s.wait = d } }

// WithClock sets the clock for marks, due scans, and drains. The default is time.Now.
func WithClock(now func() time.Time) Option { return func(s *Service) { s.now = now } }

// WithLogger sets the logger. The default is slog.Default.
func WithLogger(l *slog.Logger) Option { return func(s *Service) { s.logger = l } }

func (s *Service) configure() error {
	var days int64
	for _, v := range []struct {
		name           string
		def, low, high int64
		dst            *int64
	}{
		{"TENANT_DELETE_WAIT_DAYS", 14, 1, 90, &days},
		{"TENANT_EXPORT_MAX_BYTES", 268435456, 1048576, 4294967296, &s.exportMaxBytes},
		{"TENANT_EXPORT_DAYS", 7, 1, 30, &s.exportDays},
		{"TENANT_AUDIT_FILE_DAYS", 365, 0, 3650, &s.auditFileDays},
	} {
		n := v.def
		if raw := os.Getenv(v.name); raw != "" {
			var err error
			n, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || n < v.low || n > v.high {
				return fmt.Errorf("tenants: %s is outside its integer range\nTry: use a value from %d to %d", v.name, v.low, v.high)
			}
		}
		*v.dst = n
	}
	s.wait = time.Duration(days) * 24 * time.Hour
	s.drain = 5 * time.Minute
	// Match the default and invalid-value rule of kit/app.
	if timeout, err := time.ParseDuration(os.Getenv("REQUEST_TIMEOUT")); err == nil && timeout > s.drain/2 {
		if timeout > time.Duration(1<<63-1)/2 {
			return fmt.Errorf("tenants: REQUEST_TIMEOUT is too large for the drain\nTry: use a shorter request timeout")
		}
		s.drain = 2 * timeout
	}
	return nil
}
