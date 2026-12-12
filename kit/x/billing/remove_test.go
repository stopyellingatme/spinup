package billing

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestDeleteCheck(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	tenant := f.tenant(f.user("one@example.com", "staff"))
	for _, status := range []string{"active", "trialing", "past_due", "unpaid", "incomplete", "canceled"} {
		for _, cancel := range []bool{false, true} {
			_, err := f.pool.Exec(t.Context(), `INSERT INTO billing_subscriptions(id,tenant_id,customer_id,status,cancel_at_period_end) VALUES('sub_test',$1,'cus_test',$2,$3)`, tenant, status, cancel)
			if err != nil {
				t.Fatal(err)
			}
			err = f.svc.DeleteCheck(t.Context(), f.pool, tenant)
			if want := status != "canceled" && !cancel; errors.Is(err, ErrSubscriptionRenews) != want {
				t.Fatalf("%s %t: %v", status, cancel, err)
			}
			if _, err := f.pool.Exec(t.Context(), `DELETE FROM billing_subscriptions WHERE id='sub_test'`); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestRemoveTenant(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	tenant := f.tenant(f.user("two@example.com", "staff"))
	before := len(f.fake.Requests())
	if err := f.svc.RemoveTenant(t.Context(), tenant); err != nil {
		t.Fatal(err)
	}
	if len(f.fake.Requests()) != before {
		t.Fatal("a tenant without a customer made a request")
	}
	customer := f.customer(tenant)
	path := "/v1/customers/" + customer
	f.fake.FailNext(path, 500, "false")
	if err := f.svc.RemoveTenant(t.Context(), tenant); err == nil || strings.Contains(err.Error(), "sk_test_billing") {
		t.Fatalf("failure: %v", err)
	}
	before = len(f.fake.Requests())
	if err := f.svc.RemoveTenant(t.Context(), tenant); err != nil {
		t.Fatal(err)
	}
	requests := f.fake.Requests()[before:]
	if len(requests) != 1 || requests[0].Method != http.MethodDelete || requests[0].Path != path || requests[0].Headers.Get("Idempotency-Key") != fmt.Sprintf("tenant-remove-%d", tenant) {
		t.Fatalf("requests: %+v", requests)
	}
	if err := f.svc.RemoveTenant(t.Context(), tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `UPDATE billing_customers SET customer_id='cus_absent' WHERE tenant_id=$1`, tenant); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.RemoveTenant(t.Context(), tenant); err != nil {
		t.Fatal(err)
	}
}
