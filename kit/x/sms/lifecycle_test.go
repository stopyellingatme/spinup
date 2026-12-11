package sms_test

import (
	"context"
	"testing"

	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/tenants"
)

func setLifecycle(t *testing.T, f *fixture, state string) {
	t.Helper()
	exec(t, f.pool, `UPDATE tenants SET state=$2, delete_after=CASE WHEN $2='active' THEN NULL ELSE now() END,
 removing_at=CASE WHEN $2='removing' THEN now() ELSE NULL END WHERE id=$1`, f.A, state)
}

func TestLifecycleSendAdmission(t *testing.T) {
	for _, state := range []string{"active", "marked", "removing"} {
		t.Run(state, func(t *testing.T) {
			f := newFixture(t)
			f.optIn(f.A, person1, "synthetic-consent")
			setLifecycle(t, f, state)
			_, err := f.send(f.A, msg("synthetic-send"))
			if state == "active" {
				if err != nil || f.requests() != 1 {
					t.Fatalf("active send: %v, calls %d", err, f.requests())
				}
				return
			}
			wantIs(t, err, db.ErrTenantNotActive)
			if f.requests() != 0 || f.count(`SELECT count(*) FROM sms_messages WHERE tenant_id=$1`, f.A) != 0 {
				t.Fatal("a refused send called the vendor or stored a text")
			}
		})
	}
}

func TestLifecyclePurchaseAdmission(t *testing.T) {
	for _, state := range []string{"active", "marked", "removing"} {
		t.Run(state, func(t *testing.T) {
			f := newOrders(t)
			if err := f.svc.UseInboundURL("https://hooks.example.com/webhooks/test_sms"); err != nil {
				t.Fatal(err)
			}
			setLifecycle(t, f.fixture, state)
			order, err := f.svc.BuyNumber(t.Context(), f.A, ord1, "synthetic-order")
			if state == "active" {
				if err != nil || order.Status != sms.OrderBought || len(f.nums.buyCalls()) != 1 {
					t.Fatalf("active purchase: %+v, %v", order, err)
				}
				return
			}
			wantIs(t, err, db.ErrTenantNotActive)
			if len(f.nums.buyCalls()) != 0 || f.nums.findCalls() != 0 || f.count(`SELECT count(*) FROM sms_number_orders WHERE tenant_id=$1`, f.A) != 0 {
				t.Fatal("a refused purchase called the vendor or stored an order")
			}
		})
	}
}

func TestLifecycleCleanupRemoving(t *testing.T) {
	router := newRouterFake()
	f := newOrdersWith(t, router.numbersFake, router, sms.WithVendorStorage(sms.RemoveAtVendor))
	if err := f.svc.UseInboundURL("https://hooks.example.com/webhooks/test_sms"); err != nil {
		t.Fatal(err)
	}
	f.optIn(f.A, person1, "synthetic-consent")
	if _, err := f.send(f.A, msg("synthetic-send")); err != nil {
		t.Fatal(err)
	}
	f.buy(f.A, ord1, "synthetic-order")
	if err := f.svc.RouteCalls(t.Context(), f.A, ord1); err != nil {
		t.Fatal(err)
	}
	hooks := 0
	f.svc.BeforeRelease(func(_ context.Context, id int64, number string) error {
		hooks++
		if id != f.A || number != ord1 {
			t.Fatal("the release hook received another number")
		}
		return nil
	})
	setLifecycle(t, f.fixture, "removing")
	// These adapters match the hooks of the tenant service.
	release := tenants.Hook{Name: "sms.numbers", Run: func(ctx context.Context, id int64) error {
		n, err := f.svc.ReleaseTenantNumbers(ctx, id)
		if n != 1 {
			t.Errorf("released %d numbers", n)
		}
		return err
	}}
	purge := tenants.Hook{Name: "sms.vendor", Run: func(ctx context.Context, id int64) error {
		n, err := f.svc.PurgeTenant(ctx, id)
		if n != 1 {
			t.Errorf("purged %d texts", n)
		}
		return err
	}}
	if err := release.Run(t.Context(), f.A); err != nil {
		t.Fatal(err)
	}
	if err := purge.Run(t.Context(), f.A); err != nil {
		t.Fatal(err)
	}
	if hooks != 1 || len(f.nums.releases()) != 1 || len(f.sender.Redacted()) != 1 {
		t.Fatal("cleanup missed a vendor or the release hook")
	}
}
