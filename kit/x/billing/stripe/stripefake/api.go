package stripefake

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/billing/stripe"
)

func route(method, path string) string {
	switch method + " " + path {
	case "GET /v1/balance":
		return "balance"
	case "POST /v1/customers":
		return "customer"
	case "POST /v1/checkout/sessions":
		return "checkout"
	case "POST /v1/billing_portal/sessions":
		return "portal"
	case "GET /v1/subscriptions":
		return "subscriptions"
	case "GET /v1/prices":
		return "prices"
	case "GET /v1/billing/meters":
		return "meters"
	case "POST /v1/billing/meter_events":
		return "meter_event"
	}
	if method == http.MethodDelete && strings.HasPrefix(path, "/v1/customers/") && !strings.Contains(strings.TrimPrefix(path, "/v1/customers/"), "/") && strings.TrimPrefix(path, "/v1/customers/") != "" {
		return "delete_customer"
	}
	if method == http.MethodGet && strings.HasPrefix(path, "/v1/checkout/sessions/") {
		return "session"
	}
	if id, ok := expirePath(path); method == http.MethodPost && ok && id != "" {
		return "expire"
	}
	return ""
}

// expireRoute is the route of the fake that ends an open Checkout session (ADR 0052 section 3.6).
const expireRoute = "POST /v1/checkout/sessions/{id}/expire"

// expirePath returns the session ID of a path of the expire route.
func expirePath(path string) (string, bool) {
	rest, ok := strings.CutPrefix(path, "/v1/checkout/sessions/")
	if !ok {
		return "", false
	}
	id, ok := strings.CutSuffix(rest, "/expire")
	return id, ok && !strings.Contains(id, "/")
}

func allowed(endpoint, key string) bool {
	switch endpoint {
	case "customer":
		return key == "email" || key == "name" || metadataKey(key)
	case "checkout":
		return lineItemKey.MatchString(key) || slices.Contains([]string{"mode", "ui_mode", "customer", "client_reference_id", "success_url", "cancel_url", "subscription_data[trial_period_days]", "automatic_tax[enabled]", "managed_payments[enabled]", "allow_promotion_codes", "expires_at"}, key) || metadataKey(key)
	case "portal":
		return key == "customer" || key == "return_url"
	case "subscriptions":
		return key == "customer" || key == "status" || key == "limit" || key == "starting_after"
	case "prices":
		return key == "lookup_keys[]" || key == "active" || key == "expand[]" || key == "limit" || key == "starting_after"
	case "meters":
		return key == "limit" || key == "starting_after"
	case "meter_event":
		return slices.Contains([]string{"event_name", "payload[stripe_customer_id]", "payload[value]", "identifier", "timestamp"}, key)
	}
	return false
}

// lineItemKey matches line_items[N][price] and line_items[N][quantity].
var lineItemKey = regexp.MustCompile(`^line_items\[(0|[1-9][0-9]?)\]\[(price|quantity)\]$`)

func metadataKey(key string) bool {
	if !strings.HasPrefix(key, "metadata[") || !strings.HasSuffix(key, "]") {
		return false
	}
	name := strings.TrimSuffix(strings.TrimPrefix(key, "metadata["), "]")
	return name != "" && !strings.ContainsAny(name, "[]")
}

func metadataValues(form url.Values) map[string]string {
	result := map[string]string{}
	for key := range form {
		if metadataKey(key) {
			result[key[len("metadata["):len(key)-1]] = form.Get(key)
		}
	}
	return result
}

func (f *Fake) dispatch(endpoint, path string, form url.Values) (any, *apiError) {
	switch endpoint {
	case "balance":
		return map[string]any{"object": "balance", "available": []any{}, "pending": []any{}, "livemode": false}, nil
	case "delete_customer":
		id := strings.TrimPrefix(path, "/v1/customers/")
		if _, ok := f.customers[id]; !ok {
			return nil, &apiError{status: http.StatusNotFound, code: "resource_missing", message: "Customer does not exist"}
		}
		delete(f.customers, id)
		for i := range f.subscriptions {
			if f.subscriptions[i].Customer == id {
				f.subscriptions[i].Status = "canceled"
			}
		}
		return map[string]any{"id": id, "object": "customer", "deleted": true}, nil
	case "customer":
		customer := stripe.Customer{ID: f.id("cus_"), Email: form.Get("email"), Metadata: metadataValues(form)}
		f.customers[customer.ID] = customer
		return customer, nil
	case "checkout":
		return f.checkout(form)
	case "session":
		session, ok := f.sessions[strings.TrimPrefix(path, "/v1/checkout/sessions/")]
		if !ok {
			return nil, missing("session")
		}
		return f.sessionObject(session), nil
	case "expire":
		id, _ := expirePath(path)
		session, ok := f.sessions[id]
		if !ok {
			return nil, missing("session")
		}
		f.expireIfDue(session)
		if session.session.Status != "open" {
			return nil, invalid("checkout_session_not_open", "", "Only a Checkout session with the status open can be expired. This session has the status "+session.session.Status)
		}
		session.session.Status = "expired"
		return f.sessionObject(session), nil
	case "portal":
		if _, ok := f.customers[form.Get("customer")]; !ok {
			return nil, missing("customer")
		}
		if !validURL(form.Get("return_url")) {
			return nil, invalid("url_invalid", "return_url", "An HTTP return URL is required")
		}
		id := f.id("bpc_")
		return stripe.PortalSession{ID: id, URL: "https://billing.stripe.fake/p/session/" + id}, nil
	case "subscriptions":
		return f.listSubscriptions(form)
	case "prices":
		return f.listPrices(form)
	case "meters":
		return page(f.o.Meters, form, func(m stripe.Meter) string { return m.ID })
	case "meter_event":
		return f.meterEvent(form)
	}
	return nil, invalid("invalid_request", "", "Unknown endpoint")
}

func validURL(value string) bool {
	u, err := url.Parse(value)
	return err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https")
}

func (f *Fake) checkout(form url.Values) (any, *apiError) {
	if form.Get("mode") != "subscription" || form.Get("ui_mode") != "hosted_page" {
		return nil, invalid("parameter_invalid_enum", "mode", "Checkout requires subscription mode and hosted_page UI")
	}
	if _, ok := f.customers[form.Get("customer")]; !ok {
		return nil, missing("customer")
	}
	var items []stripe.Price
	var fields []string
	var oneTime []oneTimeItem
	for i := 0; ; i++ {
		field := fmt.Sprintf("line_items[%d][price]", i)
		id, ok := form[field]
		if !ok {
			// Items must be numbered from 0 with no gap.
			for key := range form {
				if m := lineItemKey.FindStringSubmatch(key); m != nil {
					if n, _ := strconv.Atoi(m[1]); n >= i {
						return nil, invalid("parameter_missing", field, "Missing required param: "+field)
					}
				}
			}
			break
		}
		var price stripe.Price
		found := false
		for _, p := range f.o.Prices {
			if len(id) == 1 && p.ID == id[0] {
				price, found = p, true
				break
			}
		}
		if !found {
			return nil, missing("price")
		}
		if f.o.ManagedPaymentsDefault && form.Get("managed_payments[enabled]") != "false" && price.Product.TaxCode == "" {
			return nil, invalid("parameter_invalid", field, "Product tax code is required for Managed Payments")
		}
		if !price.Active {
			return nil, invalid("parameter_invalid", field, "An active price is required")
		}
		for _, other := range items {
			if other.ID == price.ID {
				return nil, invalid("parameter_invalid", field, "A price can appear only once in the line items")
			}
		}
		for _, other := range oneTime {
			if other.price.ID == price.ID {
				return nil, invalid("parameter_invalid", field, "A price can appear only once in the line items")
			}
		}
		qfield := fmt.Sprintf("line_items[%d][quantity]", i)
		quantity, provided := form[qfield]
		if price.Recurring == nil {
			// A one-time item (ADR 0052 section 3.1, entries S7 and S8).
			if !provided {
				return nil, invalid("parameter_missing", qfield, "A one-time price requires a quantity")
			}
			if len(quantity) != 1 {
				return nil, invalid("parameter_invalid_integer", qfield, "A quantity must be a positive integer")
			}
			n, err := strconv.ParseInt(quantity[0], 10, 64)
			if err != nil || n < 1 {
				return nil, invalid("parameter_invalid_integer", qfield, "A quantity must be a positive integer")
			}
			oneTime = append(oneTime, oneTimeItem{price: price, quantity: n})
			continue
		}
		if price.Recurring.UsageType == "metered" {
			if provided {
				return nil, invalid("parameter_invalid", qfield, "A metered price must not have a quantity")
			}
		} else if len(quantity) != 1 || quantity[0] != "1" {
			return nil, invalid("parameter_invalid", qfield, "A licensed price requires quantity 1")
		}
		items = append(items, price)
		fields = append(fields, field)
	}
	if len(items) == 0 && len(oneTime) == 0 {
		return nil, invalid("parameter_missing", "line_items[0][price]", "Missing required param: line_items[0][price]")
	}
	if len(items) == 0 {
		return nil, invalid("parameter_invalid", "line_items", "Subscription mode requires at least one recurring price")
	}
	if len(items) > maxItems || len(oneTime) > maxItems {
		return nil, invalid("parameter_invalid", "line_items", "Subscription mode accepts at most 20 recurring and 20 one-time line items")
	}
	// Stripe needs one billing interval and one currency for all items of a subscription.
	for i, item := range items[1:] {
		if !sameCycle(items[0], item) {
			return nil, invalid("parameter_invalid", fields[i+1], "All prices of a subscription must have the same billing interval, interval count and currency")
		}
	}
	for _, item := range oneTime {
		if item.price.Currency != items[0].Currency {
			return nil, invalid("parameter_invalid", "line_items", "All prices of a Checkout session must have the same currency")
		}
	}
	if !validURL(form.Get("success_url")) || !validURL(form.Get("cancel_url")) {
		return nil, invalid("url_invalid", "success_url", "HTTP success and cancel URLs are required")
	}
	trial := 0
	if value := form.Get("subscription_data[trial_period_days]"); value != "" {
		days, err := strconv.Atoi(value)
		if err != nil || days < 0 || days > 730 {
			return nil, invalid("parameter_invalid_integer", "subscription_data[trial_period_days]", "Trial days must be between 0 and 730")
		}
		trial = days
	}
	for _, key := range []string{"automatic_tax[enabled]", "managed_payments[enabled]", "allow_promotion_codes"} {
		if value := form.Get(key); value != "" && value != "true" && value != "false" {
			return nil, invalid("parameter_invalid_boolean", key, "A boolean value is required")
		}
	}
	// The end time is from 30 minutes to 24 hours after the clock (entry S23).
	now := f.now().Unix()
	expires := now + 24*60*60
	if value := form.Get("expires_at"); value != "" {
		at, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return nil, invalid("parameter_invalid_integer", "expires_at", "A Unix timestamp is required")
		}
		if at < now+30*60 || at > now+24*60*60 {
			return nil, invalid("parameter_invalid", "expires_at", "The expires_at value must be from 30 minutes to 24 hours after the creation of the session")
		}
		expires = at
	}
	id := f.id("cs_test_")
	state := &checkoutState{session: stripe.CheckoutSession{ID: id, URL: "https://checkout.stripe.fake/c/pay/" + id, Customer: form.Get("customer"), ClientReferenceID: form.Get("client_reference_id"), Status: "open", PaymentStatus: "unpaid", ExpiresAt: expires},
		prices: items, oneTime: oneTime, trialDays: trial, metadata: metadataValues(form)}
	f.sessions[id] = state
	return f.sessionObject(state), nil
}

func (f *Fake) listSubscriptions(form url.Values) (any, *apiError) {
	if _, ok := f.customers[form.Get("customer")]; !ok {
		return nil, missing("customer")
	}
	status := form.Get("status")
	if status != "" && !slices.Contains([]string{"all", "active", "past_due", "unpaid", "canceled", "paused", "trialing", "incomplete", "incomplete_expired"}, status) {
		return nil, invalid("parameter_invalid_enum", "status", "Invalid subscription status")
	}
	rows := make([]map[string]any, 0)
	for _, sub := range f.subscriptions {
		if sub.Customer != form.Get("customer") {
			continue
		}
		if status == "" && sub.Status == "canceled" {
			continue
		}
		if status != "" && status != "all" && sub.Status != status {
			continue
		}
		rows = append(rows, f.subscriptionObject(sub))
	}
	return page(rows, form, func(row map[string]any) string { return row["id"].(string) })
}

func (f *Fake) listPrices(form url.Values) (any, *apiError) {
	if active := form.Get("active"); active != "" && active != "true" && active != "false" {
		return nil, invalid("parameter_invalid_boolean", "active", "A boolean value is required")
	}
	for _, expand := range form["expand[]"] {
		if expand != "data.product" {
			return nil, invalid("parameter_invalid", "expand", "Only data.product can be expanded")
		}
	}
	rows := make([]stripe.Price, 0)
	for _, price := range f.o.Prices {
		if len(form["lookup_keys[]"]) > 0 && !slices.Contains(form["lookup_keys[]"], price.LookupKey) {
			continue
		}
		if active := form.Get("active"); active != "" && (active == "true") != price.Active {
			continue
		}
		rows = append(rows, price)
	}
	return page(rows, form, func(p stripe.Price) string { return p.ID })
}

func page[T any](rows []T, form url.Values, id func(T) string) (any, *apiError) {
	limit := 10
	if value := form.Get("limit"); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > 100 {
			return nil, invalid("parameter_invalid_integer", "limit", "Limit must be between 1 and 100")
		}
		limit = n
	}
	start := 0
	if cursor := form.Get("starting_after"); cursor != "" {
		found := false
		for i, row := range rows {
			if id(row) == cursor {
				start = i + 1
				found = true
				break
			}
		}
		if !found {
			return nil, missing("starting_after")
		}
	}
	end := min(start+limit, len(rows))
	data := rows[start:end]
	if data == nil {
		data = []T{}
	}
	return map[string]any{"object": "list", "data": data, "has_more": end < len(rows)}, nil
}

func (f *Fake) meterEvent(form url.Values) (any, *apiError) {
	customer := form.Get("payload[stripe_customer_id]")
	if _, ok := f.customers[customer]; !ok {
		return nil, missing("customer")
	}
	active := false
	for _, meter := range f.o.Meters {
		if meter.EventName == form.Get("event_name") && meter.Status == "active" {
			active = true
			break
		}
	}
	if !active {
		return nil, invalid("resource_missing", "event_name", "An active billing meter is required")
	}
	now := f.now()
	stamp := now
	if raw := form.Get("timestamp"); raw != "" {
		seconds, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, invalid("parameter_invalid_integer", "timestamp", "A Unix timestamp is required")
		}
		stamp = time.Unix(seconds, 0)
	}
	if stamp.Before(now.Add(-35*24*time.Hour)) || stamp.After(now.Add(5*time.Minute)) {
		return nil, invalid("parameter_invalid", "timestamp", "Timestamp is outside the meter event window")
	}
	value, err := strconv.ParseInt(form.Get("payload[value]"), 10, 64)
	if err != nil {
		return nil, invalid("parameter_invalid_integer", "payload[value]", "An integer value is required")
	}
	identifier := form.Get("identifier")
	if identifier == "" {
		return nil, invalid("parameter_missing", "identifier", "An identifier is required")
	}
	event := stripe.MeterEvent{EventName: form.Get("event_name"), Customer: customer, Identifier: identifier, Value: value, Timestamp: stamp}
	if previous, ok := f.meterSeen[identifier]; !ok || now.Sub(previous) >= 24*time.Hour {
		f.meterSeen[identifier] = now
		f.meterEvents = append(f.meterEvents, event)
	}
	return map[string]any{"object": "billing.meter_event", "event_name": event.EventName, "identifier": identifier, "timestamp": stamp.Unix(), "payload": map[string]string{"stripe_customer_id": customer, "value": strconv.FormatInt(value, 10)}}, nil
}

// maxItems is the limit of recurring items, and of one-time items, of one session (entry S6).
const maxItems = 20

// sameCycle reports whether two recurring prices have the same interval,
// interval count (0 means 1) and currency.
func sameCycle(a, b stripe.Price) bool {
	count := func(r *stripe.Recurring) int {
		if r.IntervalCount <= 0 {
			return 1
		}
		return r.IntervalCount
	}
	return a.Recurring.Interval == b.Recurring.Interval && count(a.Recurring) == count(b.Recurring) && a.Currency == b.Currency
}
