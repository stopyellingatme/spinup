package auth

import (
	"context"
	"errors"
	"math"
	"mime"
	"net/http"
	"net/mail"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/httpx"
)

// maxBody limits the JSON body of the auth endpoints.
const maxBody = 16 << 10

// maxEmailLength is the longest email address that fits in SMTP (RFC 5321).
const maxEmailLength = 254

type credentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type userResponse struct {
	User User `json:"user"`
}

// Routes registers the auth endpoints (ADR 0008 §3). They need Middleware.
//
//	POST /api/auth/register  {"email","password"} -> 201 {"user"}, 403, 409, 422, 429, 503
//	POST /api/auth/login     {"email","password"} -> 200 {"user"}, 401, 422, 429, 503
//	POST /api/auth/logout                         -> 204
//	GET  /api/session                             -> 200 {"user","tenant","tenants"}, 401
//	POST /api/session/tenant {"tenant_id"}        -> 200 {"user","tenant","tenants"}, 401, 403, 404, 422
//
// The user holds the active tenant (tenant_id) and the operator mark (operator).
// The session body also holds the active tenant (tenant) and the memberships of
// the user (tenants), in the order of ADR 0043 section 4.5. A request with an API
// key gets only the tenant of the key, with the role of the key.
// POST /api/session/tenant makes another tenant of the user the active tenant
// of the session. It renews the session token, so the old token stops working.
// It answers 403 for a request with an API key, and 404 when the user is not a
// member of the tenant (ADR 0043 section 4.10).
//
// Errors are problem details. A 422 problem lists field errors for "email" and
// "password". Register and login set the session cookie with a new token.
// When every password hash slot is busy, they answer 503 with Retry-After.
// A 429 from login is either the lockout of one email or the rate limit of one
// client. Middleware applies the rate limit to register, login, the password
// reset routes, and the OIDC callback (see [RateLimits]).
func (a *Auth) Routes(mux *http.ServeMux) {
	a.entryRoutes(mux)
	a.oidcRoutes(mux)
	mux.Handle("POST "+pathRegister, RefuseInEntry(a.endpoint(a.register)))
	mux.Handle("POST "+pathLogin, RefuseInEntry(a.endpoint(a.login)))
	mux.Handle("POST /api/auth/logout", a.endpoint(a.logout))
	mux.Handle("GET /api/session", a.endpoint(a.session))
	mux.Handle("POST /api/session/tenant", a.endpoint(a.switchTenant))
}

func (a *Auth) endpoint(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.installed(w, r) {
			return
		}
		noStore(w)
		h(w, r)
	})
}

func (a *Auth) register(w http.ResponseWriter, r *http.Request) {
	if a.registration == RegistrationClosed {
		registrationClosed(w, r)
		return
	}
	in, ok := decodeCredentials(w, r)
	if !ok {
		return
	}
	email, emailOK := normalizeEmail(in.Email)
	var fields []httpx.FieldError
	if !emailOK {
		fields = append(fields, httpx.FieldError{Field: "email", Message: "Enter a valid email address."})
	}
	switch n := passwordLength(in.Password); {
	case n < MinPasswordLength:
		fields = append(fields, httpx.FieldError{Field: "password", Message: "Use at least " + strconv.Itoa(MinPasswordLength) + " characters."})
	case n > MaxPasswordLength:
		fields = append(fields, httpx.FieldError{Field: "password", Message: "Use at most " + strconv.Itoa(MaxPasswordLength) + " characters."})
	}
	if len(fields) > 0 {
		invalid(w, r, fields)
		return
	}
	hash, err := a.hash(r.Context(), in.Password)
	if err != nil {
		a.hashFailed(w, r, "hash a password", err)
		return
	}
	user, version, created, err := a.createUser(r.Context(), email, hash)
	if errors.Is(err, errRegistrationClosed) {
		registrationClosed(w, r)
		return
	}
	if err != nil {
		a.internalError(w, r, "create a user", err)
		return
	}
	if !created {
		httpx.WriteProblem(w, r, httpx.Problem{
			Status: http.StatusConflict,
			Detail: "An account with this email address already exists.",
			Errors: []httpx.FieldError{{Field: "email", Message: "This email address is already registered."}},
		})
		return
	}
	if user, err = a.startSession(r.Context(), user, version); err != nil {
		a.internalError(w, r, "start a session", err)
		return
	}
	a.notify(r.Context(), Event{Name: EventSignIn, User: user, Method: "password"})
	_ = httpx.WriteJSON(w, http.StatusCreated, userResponse{User: user})
}

func (a *Auth) login(w http.ResponseWriter, r *http.Request) {
	in, ok := decodeCredentials(w, r)
	if !ok {
		return
	}
	email, emailOK := normalizeEmail(in.Email)
	var fields []httpx.FieldError
	if !emailOK {
		fields = append(fields, httpx.FieldError{Field: "email", Message: "Enter a valid email address."})
	}
	switch n := passwordLength(in.Password); {
	case n == 0:
		fields = append(fields, httpx.FieldError{Field: "password", Message: "Enter your password."})
	case n > MaxPasswordLength:
		fields = append(fields, httpx.FieldError{Field: "password", Message: "Use at most " + strconv.Itoa(MaxPasswordLength) + " characters."})
	}
	if len(fields) > 0 {
		invalid(w, r, fields)
		return
	}
	// Take a place in the hash queue before any database work. Thus a burst of
	// logins that the queue refuses never waits for, or holds, a pool connection.
	leave, err := a.slots.admit()
	if err != nil {
		a.busy(w, r)
		return
	}
	defer leave()
	ctx := r.Context()
	now := a.now()
	until, attempt, last, err := a.reserveAttempt(ctx, email, now)
	if err != nil {
		a.internalError(w, r, "reserve a login attempt", err)
		return
	}
	if !until.IsZero() {
		wait := max(1, int(math.Ceil(until.Sub(now).Seconds())))
		w.Header().Set("Retry-After", strconv.Itoa(wait))
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusTooManyRequests, Detail: "Too many failed logins for this email address. Try again later."})
		return
	}
	user, version, stored, found, err := a.credentialsByEmail(ctx, email)
	if err != nil {
		a.internalError(w, r, "read a user", err)
		return
	}
	var match bool
	var used params
	var verifyErr error
	if err := a.slots.runAdmitted(ctx, func() {
		if !found {
			// Spend the same work as a real check, so the time does not reveal accounts.
			stored = a.dummy()
		}
		match, used, verifyErr = a.verify(stored, in.Password)
	}); err != nil {
		// No password was checked, so this attempt must not count toward the lockout.
		if releaseErr := a.releaseAttempt(context.WithoutCancel(ctx), attempt); releaseErr != nil {
			a.logger.WarnContext(ctx, "auth: cannot release a login attempt", "error", releaseErr, "request_id", httpx.RequestIDFrom(ctx))
		}
		a.hashFailed(w, r, "verify a password", err)
		return
	}
	if verifyErr != nil {
		a.internalError(w, r, "verify a password", verifyErr)
		return
	}
	if !found || !match {
		if found && last {
			// This failure reached the threshold: the lockout of an existing
			// account starts. An unknown email writes nothing.
			a.notify(ctx, Event{Name: EventLockout, User: user})
		}
		noStore(w)
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusUnauthorized, Detail: "The email address or password is incorrect."})
		return
	}
	if err := a.clearFailures(ctx, email); err != nil {
		a.internalError(w, r, "clear failed logins", err)
		return
	}
	if used != a.params {
		a.rehash(ctx, user, stored, in.Password)
	}
	// The session stores the auth version of the credential read. A password
	// reset that commits after that read increments the version, so loadUser
	// rejects this session, even when its commit comes after the reset.
	if user, err = a.startSession(ctx, user, version); err != nil {
		a.internalError(w, r, "start a session", err)
		return
	}
	a.notify(ctx, Event{Name: EventSignIn, User: user, Method: "password"})
	_ = httpx.WriteJSON(w, http.StatusOK, userResponse{User: user})
}

func (a *Auth) logout(w http.ResponseWriter, r *http.Request) {
	// Destroy deletes the session row and expires the cookie, also for a session
	// that has no user.
	user, signedIn := UserFrom(r.Context())
	ctx := r.Context()
	if _, ok := EntryFrom(ctx); ok {
		ctx = context.WithValue(ctx, entryEndKey{}, true)
	}
	if err := a.sessions.Destroy(ctx); err != nil {
		if _, ok := EntryFrom(ctx); ok {
			a.entryUnavailable(w, r, err)
		} else {
			a.internalError(w, r, "destroy a session", err)
		}
		return
	}
	if signedIn {
		a.notify(r.Context(), Event{Name: EventSignOut, User: user})
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *Auth) session(w http.ResponseWriter, r *http.Request) {
	user, ok := UserFrom(r.Context())
	if !ok {
		unauthorized(w, r)
		return
	}
	a.writeSession(w, r, http.StatusOK, user)
}

// switchTenant makes the tenant of the body the active tenant of the session
// (ADR 0043 section 4.10). It checks the membership, renews the session token
// by the rule of startSession, and answers with the body of GET /api/session.
func (a *Auth) switchTenant(w http.ResponseWriter, r *http.Request) {
	if _, ok := EntryFrom(r.Context()); ok {
		entryProblem(w, r, 409, "This session is in a tenant as an operator. Try: exit the tenant first.")
		return
	}
	user, ok := UserFrom(r.Context())
	if !ok {
		unauthorized(w, r)
		return
	}
	if viaBearer(r.Context()) {
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusForbidden, Detail: "An API key cannot change the active tenant. Try: sign in with an account and use the session."})
		return
	}
	tenantID, ok := decodeTenantSwitch(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	var role string
	var personal bool
	err := a.pool.QueryRow(ctx, `SELECT m.role, coalesce(t.personal_user_id = m.user_id, false)
FROM memberships AS m JOIN tenants AS t ON t.id = m.tenant_id
WHERE m.tenant_id = $1 AND m.user_id = $2 AND t.state <> 'removing'`, tenantID, user.ID).Scan(&role, &personal)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusNotFound, Detail: "You are not a member of this tenant. Try: ask an admin of the tenant for an invitation."})
		return
	}
	if err != nil {
		a.internalError(w, r, "read a membership", schemaHint(err))
		return
	}
	version, ok := a.sessions.Get(ctx, sessionVersionKey).(int64)
	if !ok {
		version = 1 // a session from before auth versions
	}
	user.TenantID, user.Role = tenantID, a.memberRole(role, personal)
	if err := a.putSession(ctx, user, version); err != nil {
		a.internalError(w, r, "renew the session", err)
		return
	}
	a.notify(ctx, Event{Name: EventTenantSwitch, User: user})
	a.writeSession(w, r, http.StatusOK, user)
}

// decodeTenantSwitch reads the body of the switch endpoint. It writes the
// problem and returns false when the body is not one JSON object with one
// positive integer field tenant_id.
func decodeTenantSwitch(w http.ResponseWriter, r *http.Request) (int64, bool) {
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusUnsupportedMediaType, Detail: "The request body must be application/json."})
		return 0, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	var in struct {
		TenantID *int64 `json:"tenant_id"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		if p := httpx.ProblemFrom(err); p.Status != http.StatusBadRequest {
			httpx.WriteProblem(w, r, p)
			return 0, false
		}
		in.TenantID = nil
	}
	if in.TenantID == nil || *in.TenantID <= 0 {
		invalid(w, r, []httpx.FieldError{{Field: "tenant_id", Message: "Send a JSON object with one field, tenant_id, that holds the ID of a tenant."}})
		return 0, false
	}
	return *in.TenantID, true
}

// startSession signs user in on a new session token. The old token stops working,
// which prevents session fixation. version is the auth version of user that the
// login read. loadUser accepts the session only while users.auth_version equals it.
// It picks the active tenant of the session (ADR 0043 section 4.5) and returns
// user with that tenant and the role of the membership in it.
func (a *Auth) startSession(ctx context.Context, user User, version int64) (User, error) {
	user, err := a.sessionTenant(ctx, user)
	if err != nil {
		return User{}, err
	}
	return user, a.putSession(ctx, user, version)
}

// putSession puts user, its tenant, and version on a new session token.
func (a *Auth) putSession(ctx context.Context, user User, version int64) error {
	if err := a.sessions.Clear(ctx); err != nil {
		return err
	}
	if err := a.sessions.RenewToken(ctx); err != nil {
		return err
	}
	a.sessions.Put(ctx, sessionUserKey, user.ID)
	a.sessions.Put(ctx, sessionVersionKey, version)
	a.sessions.Put(ctx, sessionTenantKey, user.TenantID)
	return nil
}

// hash computes the hash of password in a hash slot.
func (a *Auth) hash(ctx context.Context, password string) (string, error) {
	var hash string
	err := a.slots.run(ctx, func() { hash = hashPassword(a.params, password) })
	return hash, err
}

// rehash stores a hash with the current parameters after a successful login with
// older ones. The login already holds a place in the hash queue, so rehash uses
// that place and does not take a second one. A failure only logs: the old hash
// still works.
func (a *Auth) rehash(ctx context.Context, user User, old, password string) {
	var hash string
	err := a.slots.runAdmitted(ctx, func() { hash = hashPassword(a.params, password) })
	if err == nil {
		err = a.updatePasswordHash(ctx, user, old, hash)
	}
	if err != nil {
		a.logger.WarnContext(ctx, "auth: cannot rehash a password with the current parameters", "error", err, "request_id", httpx.RequestIDFrom(ctx))
	}
}

// hashFailed answers an error from the hash slots. A busy queue gets 503.
func (a *Auth) hashFailed(w http.ResponseWriter, r *http.Request, what string, err error) {
	if errors.Is(err, errHashBusy) {
		a.busy(w, r)
		return
	}
	a.internalError(w, r, what, err)
}

// busy answers 503 with Retry-After when every hash slot and queue place is taken.
// The request did no password work, so it gives its rate limit tokens back.
func (a *Auth) busy(w http.ResponseWriter, r *http.Request) {
	a.refundLimit(r)
	w.Header().Set("Retry-After", "1")
	httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusServiceUnavailable, Detail: "The server is busy. Try again in a moment."})
}

// decodeCredentials reads the JSON body. It writes the problem and returns false
// when the body is not one JSON object with known fields.
func decodeCredentials(w http.ResponseWriter, r *http.Request) (credentials, bool) {
	var in credentials
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusUnsupportedMediaType, Detail: "The request body must be application/json."})
		return in, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return in, false
	}
	return in, true
}

func invalid(w http.ResponseWriter, r *http.Request, fields []httpx.FieldError) {
	httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusUnprocessableEntity, Detail: "The request has invalid fields.", Errors: fields})
}

// normalizeEmail trims and lower-cases s. ok is false unless the result is a bare
// address (no display name, no angle brackets) that net/mail accepts.
func normalizeEmail(s string) (email string, ok bool) {
	email = strings.ToLower(strings.TrimSpace(s))
	if email == "" || len(email) > maxEmailLength {
		return email, false
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Name != "" || addr.Address != email {
		return email, false
	}
	return email, true
}
