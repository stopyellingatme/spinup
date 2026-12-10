package webhooks_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// TestStaleFailureKeepsTheReplay follows ADR 0044 sections 7.3 and 9.4. A job
// reads the event and fails. A forced replay commits before the job records the
// failure. The stale record must not change the event of the replay.
func TestStaleFailureKeepsTheReplay(t *testing.T) {
	t.Parallel()
	errFirst := errors.New("the first try fails")
	for _, c := range []struct {
		name       string
		attempt    int
		unresolved bool
	}{
		{"a try with a try left", 1, false},
		{"the last try", 2, false},
		{"an unresolved event", 1, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			pool := hooksDB(t)
			var resolved, handledEv calls
			f := newFixture(t, pool, webhooks.Binding{
				Resolver: func(_ context.Context, _ pgx.Tx, ev webhooks.Event) (int64, error) {
					resolved.add(ev)
					if c.unresolved && resolved.count() == 1 {
						return 0, webhooks.ErrUnresolved
					}
					return 0, nil
				},
				Default: func(_ context.Context, _ pgx.Tx, ev webhooks.Event) error {
					handledEv.add(ev)
					if !c.unresolved && handledEv.count() == 1 {
						return errFirst
					}
					return nil
				},
			}, webhooks.WithMaxAttempts(2))
			f.postOK(body("item_created", "evt_1"))
			id := onlyEvent(t, pool).ID
			replayAt := testStart.Add(time.Hour)
			hooked := false
			ctx := webhooks.WithAfterRollback(t.Context(), func() {
				hooked = true
				f.clock.Add(time.Hour)
				if err := f.m.Replay(t.Context(), id, true); err != nil {
					t.Errorf("replay in the gap: %v", err)
				}
			})
			if err := f.m.Process(ctx, id, c.attempt); err == nil {
				t.Fatal("the first try returned no error")
			}
			if !hooked {
				t.Fatal("the failed try did not call the hook")
			}
			e := onlyEvent(t, pool)
			if e.Status != "pending" || e.Attempts != 0 || e.Code != "" || e.Text != "" || !e.QueuedAt.Equal(replayAt) {
				t.Fatalf("the stale failure changed the replayed event: %+v", e)
			}
			before := handledEv.count()
			if n := f.run(); n != 1 {
				t.Fatalf("Run = %d, want 1", n)
			}
			if handledEv.count() != before+1 {
				t.Fatalf("handler calls = %d, want %d", handledEv.count(), before+1)
			}
			if e := onlyEvent(t, pool); e.Status != "done" || e.Attempts != 1 || e.Code != "" {
				t.Fatalf("event after the new job = %+v", e)
			}
		})
	}
}
