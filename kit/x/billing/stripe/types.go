package stripe

import (
	"encoding/json"
	"fmt"
	"time"
)

// APIVersion is the Stripe API version used by this client.
const APIVersion = "2026-10-28.endive"

// DefaultBaseURL is the Stripe API origin.
const DefaultBaseURL = "https://api.stripe.com"

// Customer is a Stripe customer.
type Customer struct {
	// ID identifies the customer.
	ID string `json:"id"`
	// Email is the customer email address.
	Email string `json:"email"`
	// Metadata contains application fields.
	Metadata map[string]string `json:"metadata"`
}

// CustomerParams supplies the fields of a new customer.
type CustomerParams struct {
	// Email and Name describe the customer.
	Email, Name string
	// Metadata contains application fields.
	Metadata map[string]string
}

// CheckoutParams supplies the fields of a hosted subscription checkout.
type CheckoutParams struct {
	// Customer, Price, ClientReferenceID, SuccessURL, and CancelURL identify the checkout and its redirects.
	Customer, Price, ClientReferenceID, SuccessURL, CancelURL string
	// TrialDays is the trial duration in days.
	TrialDays int
	// AutomaticTax and AllowPromotionCodes enable the corresponding Stripe options.
	AutomaticTax, AllowPromotionCodes bool
	// ManagedPayments lets the account default apply when true.
	ManagedPayments bool
	// Metadata contains application fields.
	Metadata map[string]string
	// Metered omits the quantity for the Price line item, because Price is a metered price.
	Metered bool
	// MeteredPrices are further metered price IDs. Each is a line item
	// after Price, with no quantity (Stripe rejects a quantity on a metered price).
	MeteredPrices []string
	// OneTimePrices are the IDs of one-time prices. Each is a line item after
	// MeteredPrices, with the quantity 1. Stripe bills each one on the first invoice only.
	OneTimePrices []string
	// ExpiresAt is the end time of the session. A value that is not zero goes into the
	// request as expires_at, in seconds of Unix time. The zero value lets Stripe use
	// its default of 24 hours.
	ExpiresAt time.Time
}

// CheckoutSession is a Stripe Checkout session.
type CheckoutSession struct {
	// ID identifies the session.
	ID string `json:"id"`
	// URL opens the hosted checkout.
	URL string `json:"url"`
	// Customer identifies the customer.
	Customer string `json:"customer"`
	// ClientReferenceID identifies the application user.
	ClientReferenceID string `json:"client_reference_id"`
	// Status is the checkout status.
	Status string `json:"status"`
	// PaymentStatus is the payment status.
	PaymentStatus string `json:"payment_status"`
	// Subscription identifies the resulting subscription.
	Subscription string `json:"subscription"`
	// Metadata contains application fields, such as tenant_id.
	Metadata map[string]string `json:"metadata"`
	// ExpiresAt is the end time of the session, in seconds of Unix time.
	ExpiresAt int64 `json:"expires_at"`
}

// PortalSession is a hosted Customer Portal session.
type PortalSession struct {
	// ID identifies the portal session.
	ID string `json:"id"`
	// URL opens the hosted Customer Portal.
	URL string `json:"url"`
}

// Price is a Stripe price with its product.
type Price struct {
	// ID identifies the price.
	ID string `json:"id"`
	// LookupKey is the application lookup key.
	LookupKey string `json:"lookup_key"`
	// Currency is the currency code.
	Currency string `json:"currency"`
	// Nickname is the price description.
	Nickname string `json:"nickname"`
	// UnitAmount is the amount in the smallest currency unit.
	UnitAmount int64 `json:"unit_amount"`
	// Active permits new purchases.
	Active bool `json:"active"`
	// Recurring describes the recurring charge, or is nil for a single payment.
	Recurring *Recurring `json:"recurring"`
	// Product describes the associated product.
	Product Product `json:"product"`
	// Type is "recurring" or "one_time".
	Type string `json:"type"`
	// BillingScheme is "per_unit" or "tiered".
	BillingScheme string `json:"billing_scheme"`
	// TiersMode is "graduated" or "volume". It is empty for a price that is not tiered.
	TiersMode string `json:"tiers_mode"`
	// Tiers are the tiers of a tiered price in the catalog of the fake.
	// The client never asks the vendor for tiers, so a price from the vendor has none.
	Tiers []Tier `json:"-"`
}

// Tier is one tier of a tiered price.
type Tier struct {
	// UpTo is the last unit of the tier. Zero marks the last tier, which has no upper limit.
	UpTo int64
	// UnitAmount is the amount for each unit in the tier, in the minor unit of the currency.
	UnitAmount int64
	// FlatAmount is the amount that is added one time when the tier is reached.
	FlatAmount int64
}

// Recurring describes a recurring price and its billing meter.
type Recurring struct {
	// Interval is the billing interval.
	Interval string `json:"interval"`
	// IntervalCount is the number of intervals per charge.
	IntervalCount int `json:"interval_count"`
	// UsageType is licensed or metered.
	UsageType string `json:"usage_type"`
	// Meter identifies the associated billing meter.
	Meter string `json:"meter"`
}

// Product is the product of a price.
type Product struct {
	// ID identifies the product.
	ID string `json:"id"`
	// Name is the product name.
	Name string `json:"name"`
	// TaxCode identifies the product tax code.
	TaxCode string `json:"tax_code"`
	// Description describes the product.
	Description string `json:"description"`
}

// Subscription is a customer's subscription.
type Subscription struct {
	// ID identifies the subscription.
	ID string `json:"id"`
	// Customer identifies the customer.
	Customer string `json:"customer"`
	// Status is the subscription status.
	Status string `json:"status"`
	// CancelAtPeriodEnd indicates cancellation at the current period end.
	CancelAtPeriodEnd bool `json:"cancel_at_period_end"`
	// TrialEnd is the trial end as a Unix timestamp.
	TrialEnd int64 `json:"trial_end"`
	// Items contains the subscription prices and periods.
	Items []SubscriptionItem `json:"items"`
}

// SubscriptionItem is a price and its current billing period.
type SubscriptionItem struct {
	// ID identifies the item.
	ID string `json:"id"`
	// Price describes the subscribed price.
	Price Price `json:"price"`
	// CurrentPeriodEnd is the period end as a Unix timestamp.
	CurrentPeriodEnd int64 `json:"current_period_end"`
}

// Meter is a Stripe Billing Meter.
type Meter struct {
	// ID identifies the meter.
	ID string `json:"id"`
	// EventName selects the usage event.
	EventName string `json:"event_name"`
	// DisplayName is the meter name.
	DisplayName string `json:"display_name"`
	// Status is the meter status.
	Status string `json:"status"`
}

// MeterEvent records usage by a customer.
type MeterEvent struct {
	// EventName, Customer, and Identifier select the meter, customer, and deduplication key.
	EventName, Customer, Identifier string
	// Value is the usage increment.
	Value int64
	// Timestamp is the usage time.
	Timestamp time.Time
}

// Event is a Stripe webhook event.
type Event struct {
	// ID identifies the event.
	ID string `json:"id"`
	// Type names the event.
	Type string `json:"type"`
	// APIVersion is the webhook API version.
	APIVersion string `json:"api_version"`
	// Created is the creation time as a Unix timestamp.
	Created int64 `json:"created"`
	// Livemode indicates a live event.
	Livemode bool `json:"livemode"`
	// Data contains the complete event object.
	Data struct {
		// Object is the raw Stripe object.
		Object json.RawMessage `json:"object"`
	} `json:"data"`
}

// Customer returns the customer ID in the event object.
func (e Event) Customer() string {
	var object struct {
		ID       string          `json:"id"`
		Object   string          `json:"object"`
		Customer json.RawMessage `json:"customer"`
	}
	if json.Unmarshal(e.Data.Object, &object) != nil {
		return ""
	}
	if object.Object == "customer" {
		return object.ID
	}
	var id string
	if json.Unmarshal(object.Customer, &id) == nil {
		return id
	}
	var customer struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(object.Customer, &customer) == nil {
		return customer.ID
	}
	return ""
}

// Invoice is the part of an invoice that the kit reads.
type Invoice struct {
	// ID, Customer, and Subscription identify the invoice, its customer, and its subscription.
	ID, Customer, Subscription string
	// Status is "draft", "open", "paid", "uncollectible", or "void".
	Status string
	// BillingReason is "subscription_create", "subscription_cycle", or another value of the vendor.
	BillingReason string
	// Currency is the currency code.
	Currency string
	// Total, AmountDue, AmountPaid, and AmountRemaining are amounts in the minor unit of the currency.
	Total, AmountDue, AmountPaid, AmountRemaining int64
	// AttemptCount is the number of payment tries.
	AttemptCount int
	// NextPaymentAttempt is the time of the next payment try. It is zero when the vendor plans no try.
	NextPaymentAttempt time.Time
	// PeriodStart and PeriodEnd are the period of the invoice.
	PeriodStart, PeriodEnd time.Time
	// Lines are the lines of the invoice in the event object.
	Lines []InvoiceLine
}

// InvoiceLine is one line of an invoice.
type InvoiceLine struct {
	// ID, Description, and Currency describe the line.
	ID, Description, Currency string
	// Price is the ID of the price of the line, or "".
	Price string
	// Amount is the amount of the line in the minor unit of the currency.
	Amount int64
	// Quantity is the quantity of the line.
	Quantity int64
	// PeriodStart and PeriodEnd are the period of the line.
	PeriodStart, PeriodEnd time.Time
}

// wireInvoice holds the places of an invoice in the pinned API version (ADR 0052 section 1.3).
type wireInvoice struct {
	ID                 string          `json:"id"`
	Customer           json.RawMessage `json:"customer"`
	Status             string          `json:"status"`
	BillingReason      string          `json:"billing_reason"`
	Currency           string          `json:"currency"`
	Total              int64           `json:"total"`
	AmountDue          int64           `json:"amount_due"`
	AmountPaid         int64           `json:"amount_paid"`
	AmountRemaining    int64           `json:"amount_remaining"`
	AttemptCount       int             `json:"attempt_count"`
	NextPaymentAttempt *int64          `json:"next_payment_attempt"`
	PeriodStart        int64           `json:"period_start"`
	PeriodEnd          int64           `json:"period_end"`
	Parent             *struct {
		SubscriptionDetails *struct {
			Subscription json.RawMessage `json:"subscription"`
		} `json:"subscription_details"`
	} `json:"parent"`
	Lines struct {
		Data []struct {
			ID          string `json:"id"`
			Description string `json:"description"`
			Currency    string `json:"currency"`
			Amount      int64  `json:"amount"`
			Quantity    *int64 `json:"quantity"`
			Period      struct {
				Start int64 `json:"start"`
				End   int64 `json:"end"`
			} `json:"period"`
			Pricing *struct {
				PriceDetails *struct {
					Price json.RawMessage `json:"price"`
				} `json:"price_details"`
			} `json:"pricing"`
		} `json:"data"`
	} `json:"lines"`
}

// Invoice returns the invoice of an event whose object is an invoice. It reads the
// places of the pinned API version: the subscription at
// parent.subscription_details.subscription, the lines at lines.data, the price of a
// line at pricing.price_details.price, and the period of a line at period.start and
// period.end. It returns an error when the object is not an invoice, and when the
// api_version of the event is not [APIVersion]. No error holds text of the object.
func (e Event) Invoice() (Invoice, error) {
	var head struct {
		Object string `json:"object"`
	}
	if json.Unmarshal(e.Data.Object, &head) != nil || head.Object != "invoice" {
		return Invoice{}, fmt.Errorf("read Stripe invoice: the object of the event is not an invoice\nTry: call Invoice only for an event whose type starts with invoice")
	}
	if e.APIVersion != APIVersion {
		version := e.APIVersion
		if len(version) > 64 {
			version = version[:64]
		}
		return Invoice{}, fmt.Errorf("read Stripe invoice: the event has the API version %q, and the kit reads the API version %q\nTry: set the API version of the webhook endpoint at the vendor to the version of the kit", version, APIVersion)
	}
	var w wireInvoice
	if json.Unmarshal(e.Data.Object, &w) != nil {
		return Invoice{}, fmt.Errorf("read Stripe invoice: the invoice object does not have the form of the API version %s\nTry: check the API version of the webhook endpoint at the vendor", APIVersion)
	}
	inv := Invoice{ID: w.ID, Customer: idOf(w.Customer), Status: w.Status, BillingReason: w.BillingReason, Currency: w.Currency,
		Total: w.Total, AmountDue: w.AmountDue, AmountPaid: w.AmountPaid, AmountRemaining: w.AmountRemaining, AttemptCount: w.AttemptCount,
		PeriodStart: unixTime(w.PeriodStart), PeriodEnd: unixTime(w.PeriodEnd)}
	if w.NextPaymentAttempt != nil {
		inv.NextPaymentAttempt = unixTime(*w.NextPaymentAttempt)
	}
	if w.Parent != nil && w.Parent.SubscriptionDetails != nil {
		inv.Subscription = idOf(w.Parent.SubscriptionDetails.Subscription)
	}
	for _, l := range w.Lines.Data {
		line := InvoiceLine{ID: l.ID, Description: l.Description, Currency: l.Currency, Amount: l.Amount, PeriodStart: unixTime(l.Period.Start), PeriodEnd: unixTime(l.Period.End)}
		if l.Quantity != nil {
			line.Quantity = *l.Quantity
		}
		if l.Pricing != nil && l.Pricing.PriceDetails != nil {
			line.Price = idOf(l.Pricing.PriceDetails.Price)
		}
		inv.Lines = append(inv.Lines, line)
	}
	return inv, nil
}

// idOf reads an ID that is a string or an expanded object with an id.
func idOf(raw json.RawMessage) string {
	var id string
	if json.Unmarshal(raw, &id) == nil {
		return id
	}
	var object struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &object) == nil {
		return object.ID
	}
	return ""
}

// unixTime converts seconds of Unix time. Zero gives the zero time.
func unixTime(seconds int64) time.Time {
	if seconds == 0 {
		return time.Time{}
	}
	return time.Unix(seconds, 0).UTC()
}
