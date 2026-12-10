package stripe

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestCheckoutOneTimePricesAndExpiresAt(t *testing.T) {
	end := time.Unix(1800003600, 0)
	for _, expires := range []time.Time{{}, end} {
		c := testClient(t, func(r *http.Request) (*http.Response, error) {
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			f := r.PostForm
			if f.Get("line_items[0][price]") != "price_1" || f.Get("line_items[1][price]") != "price_m1" || f.Has("line_items[1][quantity]") ||
				f.Get("line_items[2][price]") != "price_once1" || f.Get("line_items[2][quantity]") != "1" ||
				f.Get("line_items[3][price]") != "price_once2" || f.Get("line_items[3][quantity]") != "1" || f.Has("line_items[4][price]") {
				t.Errorf("form = %s", f.Encode())
			}
			if expires.IsZero() && f.Has("expires_at") {
				t.Errorf("a zero ExpiresAt sent expires_at: %s", f.Encode())
			}
			if !expires.IsZero() && f.Get("expires_at") != "1800003600" {
				t.Errorf("expires_at = %q, want 1800003600", f.Get("expires_at"))
			}
			return answer(200, `{"id":"cs_test_1","status":"open","expires_at":1800003600}`), nil
		})
		got, err := c.CreateCheckoutSession(t.Context(), CheckoutParams{Customer: "cus_1", Price: "price_1", MeteredPrices: []string{"price_m1"},
			OneTimePrices: []string{"price_once1", "price_once2"}, ExpiresAt: expires, SuccessURL: "https://app/s", CancelURL: "https://app/c"}, "")
		if err != nil || got.ExpiresAt != 1800003600 {
			t.Fatalf("session = %+v, %v", got, err)
		}
	}
}

func TestExpireCheckoutSessionRequest(t *testing.T) {
	c := testClient(t, func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/checkout/sessions/cs_test_1/expire" || len(body) != 0 || r.Header.Get("Idempotency-Key") == "" {
			t.Errorf("request = %s %s %q", r.Method, r.URL.Path, body)
		}
		return answer(200, `{"id":"cs_test_1","status":"expired","url":null}`), nil
	})
	got, err := c.ExpireCheckoutSession(t.Context(), "cs_test_1")
	if err != nil || got.Status != "expired" || got.URL != "" {
		t.Fatalf("session = %+v, %v", got, err)
	}
}

func invoiceEvent(version, object string) Event {
	e := Event{ID: "evt_1", Type: "invoice.paid", APIVersion: version}
	e.Data.Object = json.RawMessage(object)
	return e
}

func TestEventInvoiceWirePlaces(t *testing.T) {
	object := `{"id":"in_1","object":"invoice","customer":{"id":"cus_1"},"status":"open","billing_reason":"subscription_cycle","currency":"usd",
		"total":60,"amount_due":60,"amount_paid":0,"amount_remaining":60,"attempt_count":1,"next_payment_attempt":1800086400,
		"period_start":1800000000,"period_end":1802592000,"subscription":"sub_wrong_place",
		"parent":{"type":"subscription_details","subscription_details":{"subscription":"sub_1"}},
		"lines":{"object":"list","data":[
			{"id":"il_1","amount":60,"currency":"usd","description":"130 x Calls","quantity":130,"price":"price_wrong_place",
			 "period":{"start":1800000000,"end":1802592000},"pricing":{"type":"price_details","price_details":{"price":"price_calls","product":"prod_1"}}},
			{"id":"il_2","amount":0,"currency":"usd","description":null,"quantity":null,"period":{"start":0,"end":0},"pricing":null}]}}`
	got, err := invoiceEvent(APIVersion, object).Invoice()
	if err != nil {
		t.Fatal(err)
	}
	want := Invoice{ID: "in_1", Customer: "cus_1", Subscription: "sub_1", Status: "open", BillingReason: "subscription_cycle", Currency: "usd",
		Total: 60, AmountDue: 60, AmountRemaining: 60, AttemptCount: 1, NextPaymentAttempt: time.Unix(1800086400, 0).UTC(),
		PeriodStart: time.Unix(1800000000, 0).UTC(), PeriodEnd: time.Unix(1802592000, 0).UTC(),
		Lines: []InvoiceLine{{ID: "il_1", Description: "130 x Calls", Currency: "usd", Price: "price_calls", Amount: 60, Quantity: 130,
			PeriodStart: time.Unix(1800000000, 0).UTC(), PeriodEnd: time.Unix(1802592000, 0).UTC()}, {ID: "il_2", Currency: "usd"}}}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("invoice =\n%s\nwant\n%s", gotJSON, wantJSON)
	}
	// No try is planned: next_payment_attempt is null.
	got, err = invoiceEvent(APIVersion, `{"object":"invoice","next_payment_attempt":null}`).Invoice()
	if err != nil || !got.NextPaymentAttempt.IsZero() || got.Subscription != "" || got.Lines != nil {
		t.Fatalf("invoice = %+v, %v", got, err)
	}
}

func TestEventInvoiceErrors(t *testing.T) {
	const marker = "MARKER_7731"
	for name, tc := range map[string]struct {
		event Event
		want  []string
	}{
		"not an invoice":          {invoiceEvent(APIVersion, `{"object":"customer","id":"`+marker+`"}`), []string{"not an invoice", "\nTry: "}},
		"not an object":           {invoiceEvent(APIVersion, `"`+marker+`"`), []string{"not an invoice", "\nTry: "}},
		"invalid JSON":            {invoiceEvent(APIVersion, `{"object":"invoice",`+marker), []string{"not an invoice", "\nTry: "}},
		"another version":         {invoiceEvent("2025-03-31.basil", `{"object":"invoice","id":"`+marker+`","description":"`+marker+`"}`), []string{`"2025-03-31.basil"`, `"` + APIVersion + `"`, "\nTry: set the API version of the webhook endpoint at the vendor to the version of the kit"}},
		"a field of a wrong type": {invoiceEvent(APIVersion, `{"object":"invoice","total":"`+marker+`"}`), []string{"\nTry: "}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tc.event.Invoice()
			if err == nil {
				t.Fatal("no error")
			}
			if strings.Contains(err.Error(), marker) {
				t.Fatalf("the error holds text of the object: %v", err)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error %q does not hold %q", err, want)
				}
			}
		})
	}
}
