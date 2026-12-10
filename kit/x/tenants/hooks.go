package tenants

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Hook is one cleanup step. Run must be safe after a partial success or failure.
type Hook struct {
	Name  string
	Order int
	Run   func(ctx context.Context, tenantID int64) error
}

var hookPattern = regexp.MustCompile(`^[a-z][a-z0-9_.]{0,63}$`)
var codePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// AddHook registers a hook before Work. Invalid and duplicate hooks panic.
// An order of zero uses the app default, 500. Equal orders sort by name.
func (s *Service) AddHook(h Hook) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.working || !hookPattern.MatchString(h.Name) || h.Run == nil {
		panic("tenants: cannot add the hook because its registration is invalid\nTry: add a named hook with Run before Work")
	}
	for _, old := range s.hooks {
		if old.Name == h.Name {
			panic("tenants: cannot add a duplicate hook\nTry: use a unique hook name")
		}
	}
	if h.Order == 0 {
		h.Order = 500
	}
	s.hooks = append(s.hooks, h)
}

func (s *Service) orderedHooks() []Hook {
	s.mu.Lock()
	defer s.mu.Unlock()
	hooks := slices.Clone(s.hooks)
	slices.SortFunc(hooks, func(a, b Hook) int {
		if a.Order < b.Order {
			return -1
		}
		if a.Order > b.Order {
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return hooks
}

// SkipHook records manual cleanup for one removing tenant and a registered hook.
func (s *Service) SkipHook(ctx context.Context, id int64, name, by, reason string) error {
	if !validReason(reason) {
		return reasonError()
	}
	found := false
	for _, h := range s.orderedHooks() {
		if h.Name == name {
			found = true
		}
	}
	if !found || id <= 0 || by == "" {
		return errors.New("tenants: cannot skip the hook because the hook, tenant, or actor is invalid\nTry: pass a registered hook, a positive tenant ID, and an actor")
	}
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var state string
		if err := tx.QueryRow(ctx, `SELECT state FROM tenants WHERE id=$1 FOR UPDATE`, id).Scan(&state); err != nil {
			return err
		}
		if state != "removing" {
			return errors.New("the tenant is not removing")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenant_removal_skips(tenant_id,hook,reason,skipped_by,skipped_at) VALUES($1,$2,$3,$4,$5) ON CONFLICT(tenant_id,hook) DO UPDATE SET reason=excluded.reason,skipped_by=excluded.skipped_by,skipped_at=excluded.skipped_at`, id, name, strings.TrimSpace(reason), by, s.now().UTC()); err != nil {
			return err
		}
		return s.event(ctx, tx, id, "tenant.hook_skipped", map[string]any{"hook": name, "by": by, "reason": strings.TrimSpace(reason)})
	})
	return publicFailure("skip the hook", err)
}

// failure never retains the original error, including through Unwrap.
func (s *Service) failure(ctx context.Context, id int64, step string, err error) error {
	code := "unknown"
	var coded interface{ Code() string }
	if errors.As(err, &coded) {
		if c := coded.Code(); codePattern.MatchString(c) {
			code = c
		}
	}
	s.logger.ErrorContext(ctx, "tenants: a removal step failed", "tenant_id", id, "step", step, "hook", step, "code", code)
	s.failures.Add(ctx, 1, metric.WithAttributes(attribute.String("hook", step)))
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = s.event(auditCtx, s.pool, id, "tenant.hook_failed", map[string]any{"hook": step, "code": code})
	return fmt.Errorf("tenants: the step %s of the removal of tenant %d failed (%s)\nTry: check the step code and retry the removal", step, id, code)
}
