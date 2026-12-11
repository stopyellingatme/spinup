package llm_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/x/llm"
	"github.com/stopyellingatme/spinup/kit/x/llm/llmfake"
)

func TestLifecycleCompleteAdmission(t *testing.T) {
	for _, state := range []string{"active", "marked", "removing"} {
		t.Run(state, func(t *testing.T) {
			f := newFixture(t, fixtureOptions{})
			f.exec(`UPDATE tenants SET state=$2, delete_after=CASE WHEN $2='active' THEN NULL ELSE now() END,
 removing_at=CASE WHEN $2='removing' THEN now() ELSE NULL END WHERE id=$1`, f.ten.TenantA, state)
			_, err := f.complete(f.ten.TenantA, simpleRequest())
			if state == "active" {
				if err != nil || f.requests() != 1 {
					t.Fatalf("active completion: %v, calls %d", err, f.requests())
				}
				return
			}
			if !errors.Is(err, db.ErrTenantNotActive) || !hasTry(err) {
				t.Fatalf("admission error: %v", err)
			}
			if f.requests() != 0 {
				t.Fatalf("refused completion made %d calls", f.requests())
			}
			f.noRowsFor(f.ten.TenantA)
		})
	}
}

func TestLifecycleCompleteRetryAdmission(t *testing.T) {
	for _, uncertain := range []bool{false, true} {
		t.Run(map[bool]string{false: "same_reservation", true: "new_reservation"}[uncertain], func(t *testing.T) {
			f := newFixture(t, fixtureOptions{})
			reply := llmfake.Reply{Status: 429}
			if uncertain {
				reply = llmfake.Reply{Cut: true}
			}
			f.fake.Push(reply)
			llm.SetWait(f.svc, func(context.Context, time.Duration) error {
				f.exec(`UPDATE tenants SET state='marked', delete_after=now() WHERE id=$1`, f.ten.TenantA)
				return nil
			})
			_, err := f.complete(f.ten.TenantA, simpleRequest())
			if !errors.Is(err, db.ErrTenantNotActive) {
				t.Fatalf("the retry error does not wrap ErrTenantNotActive: %v", err)
			}
			if f.requests() != 1 {
				t.Fatalf("the retry after the mark made %d calls", f.requests())
			}
			if f.reservations() != 0 {
				t.Fatal("the refused retry kept a reservation")
			}
			if !hasTry(err) {
				t.Fatalf("the retry error has no Try line: %v", err)
			}
		})
	}
}
