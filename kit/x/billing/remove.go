package billing

import (
	"context"
	"fmt"
)

// ErrSubscriptionRenews reports a subscription that can renew during the wait.
var ErrSubscriptionRenews error = subscriptionRenewsError{}

type subscriptionRenewsError struct{}

func (subscriptionRenewsError) Error() string {
	return "The subscription of this tenant renews.\nTry: cancel the subscription in the billing portal, then mark the tenant again."
}

// DeleteCheck rejects a tenant mark while a subscription can renew.
func (s *Service) DeleteCheck(ctx context.Context, q Querier, tenantID int64) error {
	if q == nil {
		return fmt.Errorf("billing: cannot check subscriptions because the query source is nil\nTry: pass the database pool or a transaction")
	}
	var renews bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM billing_subscriptions WHERE tenant_id=$1 AND status IN ('active','trialing','past_due','unpaid','incomplete') AND NOT cancel_at_period_end)`, tenantID).Scan(&renews)
	if err != nil {
		return fmt.Errorf("billing: cannot check subscriptions: %w\nTry: check the database connection and billing schema", err)
	}
	if renews {
		return ErrSubscriptionRenews
	}
	return nil
}

// RemoveTenant deletes the customer at Stripe for a tenant removal.
func (s *Service) RemoveTenant(ctx context.Context, tenantID int64) error {
	id, err := s.customerOf(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("billing: cannot read the customer: %w\nTry: check the database connection and billing schema", err)
	}
	if id == "" {
		return nil
	}
	if s.client == nil {
		return ErrNotConfigured
	}
	return s.client.DeleteCustomer(ctx, id, fmt.Sprintf("tenant-remove-%d", tenantID))
}
