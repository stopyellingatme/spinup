package stripefake

import (
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/devfakes"
)

func TestDeleteCustomerEndsSubscriptions(t *testing.T) {
	f, c, _ := fixture(t)
	id := customer(t, c)
	for range 2 {
		s := checkout(t, c, id, 0)
		if _, err := f.CompleteCheckout(s.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.DeleteCustomer(t.Context(), id, "remove-test"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.customers[id]; ok {
		t.Fatal("customer remains")
	}
	subs := f.subscriptions
	if len(subs) != 2 {
		t.Fatalf("subscriptions: %+v", subs)
	}
	for _, sub := range subs {
		if sub.Status != "canceled" {
			t.Fatalf("subscription: %+v", sub)
		}
	}
	if err := devfakes.CheckFacts(Provenance, []string{"DELETE /v1/customers/{id}"}); err != nil {
		t.Fatal(err)
	}
}
