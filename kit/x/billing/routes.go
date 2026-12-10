package billing

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/x/apikeys"
	"github.com/stopyellingatme/spinup/kit/x/billing/stripe"
)

// catalogTTL is how long the plans route keeps the Stripe prices.
const catalogTTL = 5 * time.Minute

// bodyLimit is the largest JSON body of a session route.
const bodyLimit = 16 << 10

// Routes registers the session routes, the public plans route, and the
// webhook. The session routes act on the active tenant (ADR 0043 section 12.3).
// GET answers for each member. Checkout, the portal, and the sync need the
// admin role of a.Roles() in the tenant. Without a jobs client or a webhook
// secret, it does not register the webhook and logs an error once.
func (s *Service) Routes(a *auth.Auth) func(*http.ServeMux) {
	admin := a.Roles().Admin
	return func(m *http.ServeMux) {
		session := func(pattern string, manage bool, h func(http.ResponseWriter, *http.Request, auth.User)) {
			inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u, ok := member(w, r)
				if !ok {
					return
				}
				if manage && u.Role != admin {
					problem(w, r, http.StatusForbidden, fmt.Sprintf("Only a member with the role %q can manage the billing of the tenant. Try: ask a member with that role.", admin))
					return
				}
				h(w, r, u)
			})
			m.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "no-store")
				a.RequireUser(sessionOnly(inner)).ServeHTTP(w, r)
			}))
		}
		session("GET "+SessionPrefix, false, func(w http.ResponseWriter, r *http.Request, u auth.User) {
			s.getBilling(w, r, u, u.Role == admin)
		})
		session("POST "+SessionPrefix+"/checkout", true, s.checkout)
		session("POST "+SessionPrefix+"/portal", true, s.portal)
		session("POST "+SessionPrefix+"/sync", true, s.syncRoute)
		m.HandleFunc("GET /api/billing/plans", s.plans)
		if s.jobs == nil || len(s.secrets) == 0 {
			s.webhookOnce.Do(func() {
				s.logger.Error("billing: the webhook route is not registered: it needs a jobs client and a webhook secret. Try: pass billing.WithJobs and billing.WithWebhookSecrets(STRIPE_WEBHOOK_SECRET).",
					"jobs", s.jobs != nil, "secrets", len(s.secrets))
			})
			return
		}
		m.HandleFunc("POST "+WebhookPath, s.webhook)
	}
}

// sessionOnly answers 403 for a request with an API key. The apikeys
// middleware already blocks SessionPrefix; this is defense in depth.
func sessionOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := apikeys.KeyFrom(r.Context()); ok {
			problem(w, r, http.StatusForbidden, "An API key cannot call the billing routes. Try: sign in with a browser session.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// member returns the user of a session route with an active tenant. With no
// tenant it answers 401 and returns false.
func member(w http.ResponseWriter, r *http.Request) (auth.User, bool) {
	u, ok := auth.UserFrom(r.Context())
	if !ok || u.TenantID == 0 {
		problem(w, r, http.StatusUnauthorized, "The session has no active tenant. Try: sign in again.")
		return auth.User{}, false
	}
	return u, true
}

// billingJSON is the body of GET /api/me/billing. CanManage is true when the
// caller holds the admin role in the active tenant.
type billingJSON struct {
	Plan              string     `json:"plan"`
	Features          []string   `json:"features"`
	Status            string     `json:"status"`
	CurrentPeriodEnd  *time.Time `json:"current_period_end"`
	CancelAtPeriodEnd bool       `json:"cancel_at_period_end"`
	HasCustomer       bool       `json:"has_customer"`
	CanManage         bool       `json:"can_manage"`
}

func billingView(e Entitlement) billingJSON {
	v := billingJSON{Plan: e.Plan, Features: nonNil(e.Features), Status: e.Status, CancelAtPeriodEnd: e.CancelAtPeriodEnd, HasCustomer: e.HasCustomer}
	if !e.CurrentPeriodEnd.IsZero() {
		t := e.CurrentPeriodEnd
		v.CurrentPeriodEnd = &t
	}
	return v
}

func (s *Service) internal(w http.ResponseWriter, r *http.Request, action string, err error) {
	s.logger.ErrorContext(r.Context(), "billing: cannot "+action, "error", err, "request_id", httpx.RequestIDFrom(r.Context()))
	problem(w, r, http.StatusInternalServerError, "The request failed. Try: retry later. Check the server logs.")
}

func (s *Service) stripeFailed(w http.ResponseWriter, r *http.Request, action string, err error) {
	s.logger.ErrorContext(r.Context(), "billing: Stripe failed to "+action, "error", err, "request_id", httpx.RequestIDFrom(r.Context()))
	var se *stripe.Error
	if errors.As(err, &se) && se.Status == http.StatusBadRequest && strings.Contains(se.Message, "Managed Payments") {
		problem(w, r, http.StatusBadGateway, "Stripe Managed Payments requires a tax code on each product. Try: turn off the Managed Payments default in the Stripe Dashboard, or set a tax code on each product.")
		return
	}
	problem(w, r, http.StatusBadGateway, "Stripe did not answer the request. Try: retry later.")
}

func (s *Service) getBilling(w http.ResponseWriter, r *http.Request, u auth.User, canManage bool) {
	e, err := s.Entitlement(r.Context(), u.TenantID)
	if err != nil {
		s.internal(w, r, "read the entitlement", err)
		return
	}
	v := billingView(e)
	v.CanManage = canManage
	_ = httpx.WriteJSON(w, http.StatusOK, v)
}

// decodeBody reads a strict JSON body (ADR 0027). An empty body is allowed
// when no field is required.
func decodeBody(w http.ResponseWriter, r *http.Request, dst any, required, known []string) bool {
	r.Body = http.MaxBytesReader(w, r.Body, bodyLimit)
	if len(required) == 0 && r.ContentLength == 0 && r.Header.Get("Content-Type") == "" {
		return true
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		problem(w, r, http.StatusUnsupportedMediaType, "The request body must be application/json. Try: send JSON.")
		return false
	}
	if err := httpx.CheckJSONBody(r, httpx.BodyRules{Required: required, Known: known}); err != nil {
		w.Header().Set("Cache-Control", "no-store")
		httpx.WriteProblem(w, r, withTry(httpx.ProblemFrom(err)))
		return false
	}
	if err := httpx.DecodeJSON(r, dst); err != nil {
		w.Header().Set("Cache-Control", "no-store")
		httpx.WriteProblem(w, r, withTry(httpx.ProblemFrom(err)))
		return false
	}
	return true
}

// withTry adds a Try: line to a decode problem that has none.
func withTry(p httpx.Problem) httpx.Problem {
	if !strings.Contains(p.Detail, "Try:") {
		p.Detail = strings.TrimSpace(p.Detail + " Try: send a JSON object with the documented fields.")
	}
	return p
}

// customerOf returns the Stripe customer of the tenant, or "".
func (s *Service) customerOf(ctx context.Context, tenantID int64) (string, error) {
	var id string
	err := s.pool.QueryRow(ctx, `SELECT customer_id FROM billing_customers WHERE tenant_id=$1`, tenantID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// ensureCustomer returns the Stripe customer of the tenant and creates it when
// it is missing (ADR 0043 section 12.2). The customer gets the email of the
// caller, the name of the tenant, and the metadata tenant_id. The idempotency
// key customer:tenant:<tenant id> makes a race safe.
func (s *Service) ensureCustomer(ctx context.Context, tenantID int64, email string) (string, error) {
	id, err := s.customerOf(ctx, tenantID)
	if err != nil || id != "" {
		return id, err
	}
	var name string
	if err := s.pool.QueryRow(ctx, `SELECT name FROM tenants WHERE id=$1`, tenantID).Scan(&name); err != nil {
		return "", err
	}
	tenant := strconv.FormatInt(tenantID, 10)
	c, err := s.client.CreateCustomer(ctx, stripe.CustomerParams{Email: email, Name: name, Metadata: map[string]string{"tenant_id": tenant}}, "customer:tenant:"+tenant)
	if err != nil {
		return "", err
	}
	err = audit.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO billing_customers(tenant_id,customer_id) VALUES($1,$2) ON CONFLICT (tenant_id) DO NOTHING`, tenantID, c.ID)
		return err
	})
	if err != nil {
		return "", err
	}
	return s.customerOf(ctx, tenantID)
}

func (s *Service) hasLiveSubscription(ctx context.Context, tenantID int64) (bool, error) {
	var found bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM billing_subscriptions WHERE tenant_id=$1 AND status = ANY($2::text[]))`, tenantID, liveStatuses).Scan(&found)
	return found, err
}

func (s *Service) checkout(w http.ResponseWriter, r *http.Request, u auth.User) {
	if !s.configured(w, r) {
		return
	}
	var in struct {
		Price string `json:"price"`
	}
	if !decodeBody(w, r, &in, []string{"price"}, []string{"price"}) {
		return
	}
	ctx := r.Context()
	if _, ok := s.cfg.planOfPrice(in.Price); !ok {
		w.Header().Set("Cache-Control", "no-store")
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusBadRequest, Detail: "The price is not a declared plan price. Try: select a price from GET /api/billing/plans.",
			Errors: []httpx.FieldError{{Field: "price", Message: "Use a declared price lookup key."}}})
		return
	}
	found, err := s.hasLiveSubscription(ctx, u.TenantID)
	if err != nil {
		s.internal(w, r, "read the subscriptions", err)
		return
	}
	if found {
		problem(w, r, http.StatusConflict, "The tenant already has a subscription. Try: open the billing portal to change the plan.")
		return
	}
	prices, err := s.catalog(ctx)
	if err != nil {
		s.stripeFailed(w, r, "list the prices", err)
		return
	}
	price, ok := prices[in.Price]
	if !ok {
		s.warnOnce(ctx, "price:"+in.Price, "billing: a declared price lookup key is not an active Stripe price. Try: run billing check.", "lookup_key", in.Price)
		problem(w, r, http.StatusServiceUnavailable, "The price is not available now. Try: retry later, or ask the operator to run billing check.")
		return
	}
	plan, _ := s.cfg.planOfPrice(in.Price)
	chosenMetered := isMetered(price)
	// The declared configuration decides the roles, not the Stripe catalog.
	// A plan is a pure usage plan only when every declared price is active and metered.
	pureMetered, missing, hasLicensed := true, false, false
	var metered []stripe.Price
	for _, key := range plan.Prices {
		other, ok := prices[key]
		if !ok {
			pureMetered, missing = false, true
			s.warnOnce(ctx, "price:"+key, "billing: a declared price lookup key is not an active Stripe price. Try: run billing check.", "lookup_key", key)
			continue
		}
		if isMetered(other) {
			metered = append(metered, other)
		} else {
			pureMetered, hasLicensed = false, true
		}
	}
	var meteredIDs []string
	switch {
	case chosenMetered && pureMetered:
		// A pure usage plan: the metered price is the only way to buy it.
		// Other metered prices of the plan join when they share its cycle.
		for _, other := range metered {
			if other.ID != price.ID && sameCycle(price, other) {
				meteredIDs = append(meteredIDs, other.ID)
			}
		}
	case chosenMetered:
		// The plan declares a licensed price, or one is missing from Stripe.
		if missing && !hasLicensed {
			problem(w, r, http.StatusServiceUnavailable, "A price of the plan is not available now. Try: retry later, or ask the operator to run billing check.")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusBadRequest, Detail: "The price is a metered price. A metered price is not bought alone when the plan has a licensed price. Try: select a licensed price of the plan from GET /api/billing/plans.",
			Errors: []httpx.FieldError{{Field: "price", Message: "Use a licensed price lookup key."}}})
		return
	default:
		// A licensed price. Stripe needs one interval and currency for all items.
		for _, other := range metered {
			if sameCycle(price, other) {
				meteredIDs = append(meteredIDs, other.ID)
			}
		}
		if len(metered) > 0 && len(meteredIDs) == 0 {
			s.warnOnce(ctx, "cycle:"+in.Price, "billing: no metered price of the plan has the interval and currency of the licensed price. Try: add a metered price with the same interval and currency, then run billing check.", "lookup_key", in.Price)
			problem(w, r, http.StatusServiceUnavailable, "The price cannot be bought now, because the metered price of the plan has another billing interval or currency. Try: ask the operator to run billing check.")
			return
		}
	}
	customer, err := s.ensureCustomer(ctx, u.TenantID, u.Email)
	if err != nil {
		var se *stripe.Error
		if errors.As(err, &se) {
			s.stripeFailed(w, r, "create the customer", err)
			return
		}
		s.internal(w, r, "store the customer", err)
		return
	}
	tenant := strconv.FormatInt(u.TenantID, 10)
	session, err := s.client.CreateCheckoutSession(ctx, stripe.CheckoutParams{
		Customer:            customer,
		Price:               price.ID,
		ClientReferenceID:   tenant,
		SuccessURL:          s.origin + "/settings/billing?session_id={CHECKOUT_SESSION_ID}",
		CancelURL:           s.origin + "/pricing",
		TrialDays:           s.cfg.TrialDays,
		AutomaticTax:        s.cfg.AutomaticTax,
		ManagedPayments:     s.managedPayments,
		AllowPromotionCodes: s.cfg.AllowPromotionCodes,
		Metadata:            map[string]string{"tenant_id": tenant},
		Metered:             chosenMetered,
		MeteredPrices:       meteredIDs,
	}, "")
	if err != nil {
		s.stripeFailed(w, r, "create the Checkout session", err)
		return
	}
	_ = httpx.WriteJSON(w, http.StatusOK, struct {
		URL string `json:"url"`
	}{session.URL})
}

func (s *Service) portal(w http.ResponseWriter, r *http.Request, u auth.User) {
	if !s.configured(w, r) {
		return
	}
	var in struct{}
	if !decodeBody(w, r, &in, nil, []string{}) {
		return
	}
	ctx := r.Context()
	customer, err := s.customerOf(ctx, u.TenantID)
	if err != nil {
		s.internal(w, r, "read the customer", err)
		return
	}
	if customer == "" {
		problem(w, r, http.StatusConflict, "The tenant has no billing account yet. Try: subscribe to a plan on /pricing first.")
		return
	}
	session, err := s.client.CreatePortalSession(ctx, customer, s.origin+"/settings/billing")
	if err != nil {
		s.stripeFailed(w, r, "create the portal session", err)
		return
	}
	_ = httpx.WriteJSON(w, http.StatusOK, struct {
		URL string `json:"url"`
	}{session.URL})
}

// syncRoute applies the return from Checkout. The reference of the session must
// be the active tenant, so a session from before the move to tenants, with a
// user ID as its reference, fails the check (ADR 0043 section 12.3). The webhook
// still applies its subscription.
func (s *Service) syncRoute(w http.ResponseWriter, r *http.Request, u auth.User) {
	if !s.configured(w, r) {
		return
	}
	var in struct {
		SessionID string `json:"session_id"`
	}
	if !decodeBody(w, r, &in, []string{"session_id"}, []string{"session_id"}) {
		return
	}
	ctx := r.Context()
	notFound := func() {
		problem(w, r, http.StatusNotFound, "The checkout session was not found. Try: open the link from the Stripe Checkout page again.")
	}
	if !strings.HasPrefix(in.SessionID, "cs_") || len(in.SessionID) > 255 || strings.ContainsAny(in.SessionID, "/?#% ") {
		notFound()
		return
	}
	customer, err := s.customerOf(ctx, u.TenantID)
	if err != nil {
		s.internal(w, r, "read the customer", err)
		return
	}
	if customer == "" {
		notFound()
		return
	}
	session, err := s.client.GetCheckoutSession(ctx, in.SessionID)
	if err != nil {
		var se *stripe.Error
		if errors.As(err, &se) && se.Code == "resource_missing" {
			notFound()
			return
		}
		s.stripeFailed(w, r, "read the Checkout session", err)
		return
	}
	// A Checkout of this code sets the reference and the metadata tenant_id to
	// the tenant. A Checkout from before the tenant move has a user ID as its
	// reference and no tenant_id, so the reference alone does not pass when
	// that user ID equals the tenant ID (ADR 0043 section 12.3).
	tenant := strconv.FormatInt(u.TenantID, 10)
	if session.ClientReferenceID != tenant || session.Metadata["tenant_id"] != tenant || session.Customer != customer {
		notFound()
		return
	}
	if err := s.Sync(ctx, customer); err != nil {
		var se *stripe.Error
		if errors.As(err, &se) {
			s.stripeFailed(w, r, "list the subscriptions", err)
			return
		}
		s.internal(w, r, "sync the customer", err)
		return
	}
	e, err := s.Entitlement(ctx, u.TenantID)
	if err != nil {
		s.internal(w, r, "read the entitlement", err)
		return
	}
	v := billingView(e)
	v.CanManage = true
	_ = httpx.WriteJSON(w, http.StatusOK, v)
}

// catalog returns the active Stripe prices of the declared lookup keys. It
// keeps them for catalogTTL. The mutex makes concurrent misses share one
// Stripe call. When Stripe fails, it returns the old prices if it has them.
func (s *Service) catalog(ctx context.Context) (map[string]stripe.Price, error) {
	s.catalogMu.Lock()
	defer s.catalogMu.Unlock()
	if s.catalogPrices != nil && s.now().Sub(s.catalogAt) < catalogTTL {
		return s.catalogPrices, nil
	}
	prices, err := s.listPrices(ctx, s.cfg.lookupKeys())
	if err != nil {
		if s.catalogPrices != nil {
			s.logger.WarnContext(ctx, "billing: cannot refresh the Stripe prices, so the plans route uses the old prices", "error", err)
			return s.catalogPrices, nil
		}
		return nil, err
	}
	byKey := make(map[string]stripe.Price, len(prices))
	for _, p := range prices {
		if p.LookupKey != "" {
			byKey[p.LookupKey] = p
		}
	}
	s.catalogPrices, s.catalogAt = byKey, s.now()
	return byKey, nil
}

// listPrices asks for at most 10 lookup keys in each call, the Stripe limit.
func (s *Service) listPrices(ctx context.Context, keys []string) ([]stripe.Price, error) {
	var out []stripe.Price
	for chunk := range slices.Chunk(keys, 10) {
		prices, err := s.client.ListPrices(ctx, chunk)
		if err != nil {
			return nil, err
		}
		out = append(out, prices...)
	}
	return out, nil
}

type priceJSON struct {
	LookupKey     string `json:"lookup_key"`
	Currency      string `json:"currency"`
	UnitAmount    int64  `json:"unit_amount"`
	Interval      string `json:"interval"`
	IntervalCount int    `json:"interval_count"`
	UsageType     string `json:"usage_type"`
	ProductName   string `json:"product_name"`
}

type planJSON struct {
	Name     string      `json:"name"`
	Features []string    `json:"features"`
	Prices   []priceJSON `json:"prices"`
}

func (s *Service) plans(w http.ResponseWriter, r *http.Request) {
	if !s.configured(w, r) {
		return
	}
	ctx := r.Context()
	prices, err := s.catalog(ctx)
	if err != nil {
		s.logger.ErrorContext(ctx, "billing: cannot list the Stripe prices", "error", err, "request_id", httpx.RequestIDFrom(ctx))
		problem(w, r, http.StatusServiceUnavailable, "The plans are not available now. Try: retry in a minute.")
		return
	}
	out := make([]planJSON, 0, len(s.cfg.Plans))
	for _, p := range s.cfg.Plans {
		view := planJSON{Name: p.Name, Features: nonNil(slices.Clone(p.Features)), Prices: []priceJSON{}}
		for _, key := range p.Prices {
			price, ok := prices[key]
			if !ok {
				s.warnOnce(ctx, "price:"+key, "billing: a declared price lookup key is not an active Stripe price, so the plans route leaves it out. Try: run billing check.", "lookup_key", key)
				continue
			}
			pv := priceJSON{LookupKey: key, Currency: price.Currency, UnitAmount: price.UnitAmount, ProductName: price.Product.Name}
			if price.Recurring != nil {
				pv.Interval, pv.IntervalCount, pv.UsageType = price.Recurring.Interval, price.Recurring.IntervalCount, price.Recurring.UsageType
			}
			view.Prices = append(view.Prices, pv)
		}
		out = append(out, view)
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	_ = httpx.WriteJSON(w, http.StatusOK, struct {
		Plans []planJSON `json:"plans"`
	}{out})
}

// configured answers 503 when the service has no Stripe client.
func (s *Service) configured(w http.ResponseWriter, r *http.Request) bool {
	if s.client != nil {
		return true
	}
	problem(w, r, http.StatusServiceUnavailable, "Billing is not configured on this server. Try: set STRIPE_SECRET_KEY and restart the API.")
	return false
}

// isMetered reports whether the price bills reported usage.
func isMetered(p stripe.Price) bool {
	return p.Recurring != nil && p.Recurring.UsageType == "metered"
}

// sameCycle reports whether two prices have the same interval, interval count
// (0 means 1) and currency. Stripe needs this for all items of a subscription.
func sameCycle(a, b stripe.Price) bool {
	if a.Recurring == nil || b.Recurring == nil {
		return false
	}
	count := func(r *stripe.Recurring) int {
		if r.IntervalCount <= 0 {
			return 1
		}
		return r.IntervalCount
	}
	return a.Recurring.Interval == b.Recurring.Interval && count(a.Recurring) == count(b.Recurring) && a.Currency == b.Currency
}
