package auth

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/stopyellingatme/spinup/kit/httpx"
)

func (a *Auth) entryRoutes(mux *http.ServeMux) {
	if !a.entry {
		return
	}
	mux.Handle("POST /api/admin/tenants/{id}/enter", a.endpoint(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := EntryFrom(r.Context()); ok {
			entryProblem(w, r, 409, "This session is already in a tenant. Try: exit the tenant first.")
			return
		}
		a.RequireOperator(http.HandlerFunc(a.enterTenant)).ServeHTTP(w, r)
	}))
	mux.Handle("POST /api/admin/entry/write", a.endpoint(a.entryWrite))
	mux.Handle("DELETE /api/admin/entry/write", a.endpoint(a.entryWrite))
	mux.Handle("POST /api/admin/entry/exit", a.endpoint(a.exitEntry))
}

func decodeEntry(w http.ResponseWriter, r *http.Request, low, high, def int) (string, int, bool) {
	var in struct {
		Reason  string `json:"reason"`
		Minutes *int   `json:"minutes"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := httpx.DecodeJSON(r, &in); err != nil {
		entryProblem(w, r, 422, "The entry request failed because its body is invalid. Try: send a JSON reason and minutes.")
		return "", 0, false
	}
	reason := strings.TrimSpace(in.Reason)
	n := utf8.RuneCountInString(reason)
	if n < 10 || n > 500 {
		noStore(w)
		httpx.WriteProblem(w, r, httpx.Problem{Status: 422, Detail: "The entry reason must have 10 to 500 characters. Try: enter a reason within that limit.", Errors: []httpx.FieldError{{Field: "reason", Message: "The reason must have 10 to 500 characters. Try: enter a reason within that limit."}}})
		return "", 0, false
	}
	minutes := def
	if in.Minutes != nil {
		minutes = *in.Minutes
	}
	if minutes < low || minutes > high {
		entryProblem(w, r, 422, "The entry duration is outside its limit. Try: use "+strconv.Itoa(low)+" to "+strconv.Itoa(high)+" minutes.")
		return "", 0, false
	}
	return reason, minutes, true
}

func (a *Auth) enterTenant(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	tenantID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || tenantID <= 0 {
		entryProblem(w, r, 404, "The tenant entry failed because the tenant was not found. Try: select an available tenant.")
		return
	}
	reason, minutes, ok := decodeEntry(w, r, 5, 60, 30)
	if !ok {
		return
	}
	ctx := r.Context()
	e := Entry{TenantID: tenantID, OperatorID: user.ID}
	version, _ := a.sessions.Get(ctx, sessionVersionKey).(int64)
	if version == 0 {
		version = 1
	}
	renewal := &entryRenewal{user: user}
	renewCtx := context.WithValue(ctx, entryRenewalKey{}, renewal)
	renewing := false
	err = a.inTx(ctx, func(tx pgx.Tx) error {
		// The user lock serializes an entry with SetOperator.
		var marked bool
		var liveVersion int64
		if err := tx.QueryRow(ctx, `SELECT operator,auth_version FROM users WHERE id=$1 FOR UPDATE`, user.ID).Scan(&marked, &liveVersion); err != nil {
			return err
		}
		if !marked || liveVersion != version {
			return ErrSessionChanged
		}
		var tenant int64
		if err := tx.QueryRow(ctx, `SELECT id FROM tenants WHERE id=$1 AND state <> 'removing' FOR SHARE`, tenantID).Scan(&tenant); err != nil {
			return err
		}
		var started time.Time
		if err := tx.QueryRow(ctx, `SELECT current_timestamp`).Scan(&started); err != nil {
			return err
		}
		e.ExpiresAt = started.Add(time.Duration(minutes) * time.Minute)
		if err := tx.QueryRow(ctx, `INSERT INTO operator_entries(tenant_id,operator_id,home_tenant_id,reason,started_at,expires_at) VALUES($1,$2,$3,$4,$5,$6) RETURNING id`, tenantID, user.ID, user.TenantID, reason, started, e.ExpiresAt).Scan(&e.ID); err != nil {
			return err
		}
		if err := a.rowEvent(ctx, tx, Event{Name: "admin.tenant.entered", User: user, TenantID: tenantID, EntryID: e.ID, Reason: reason, Until: e.ExpiresAt}); err != nil {
			return err
		}
		renewal.tx = tx
		renewing = true
		entered := user
		entered.TenantID, entered.Role, entered.Operator = tenantID, a.roles.Admin, false
		if err := a.putSession(renewCtx, entered, version); err != nil {
			return err
		}
		a.sessions.Put(renewCtx, sessionEntryKey, e.ID)
		if _, _, err := a.sessions.Commit(renewCtx); err != nil {
			return err
		}
		// Use the wall clock because a transaction can wait past the source expiry.
		var live bool
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()<$1`, renewal.sourceExpiry).Scan(&live); err != nil {
			return err
		}
		if !live {
			return ErrSessionChanged
		}
		return nil
	})
	if err != nil && renewing {
		renewal.aborted = true
		// Clear the in-memory renewal so the response cannot save a rolled-back session.
		_ = a.sessions.Destroy(renewCtx)
	}
	if errors.Is(err, ErrSessionChanged) {
		entryProblem(w, r, 409, "The tenant entry failed because the source session changed or expired.\nTry: sign in again, then enter the tenant.")
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		entryProblem(w, r, 404, "The tenant entry failed because the tenant was not found. Try: select an available tenant.")
		return
	}
	if err != nil {
		a.entryUnavailable(w, r, err)
		return
	}
	user.TenantID, user.Role, user.Operator = tenantID, a.roles.Admin, false
	r = r.WithContext(ContextWithEntry(ctx, e))
	a.writeSession(w, r, 200, user)
}

func entryCaller(w http.ResponseWriter, r *http.Request) (User, Entry, bool) {
	user, ok := UserFrom(r.Context())
	if !ok {
		unauthorized(w, r)
		return User{}, Entry{}, false
	}
	if viaBearer(r.Context()) {
		entryProblem(w, r, 403, "An API key cannot use an operator entry. Try: sign in with an operator account.")
		return User{}, Entry{}, false
	}
	e, ok := EntryFrom(r.Context())
	if !ok {
		entryProblem(w, r, 403, "The request needs an operator entry. Try: enter a tenant first.")
		return User{}, Entry{}, false
	}
	return user, e, true
}

func (a *Auth) entryWrite(w http.ResponseWriter, r *http.Request) {
	user, e, ok := entryCaller(w, r)
	if !ok {
		return
	}
	reason := ""
	minutes := 0
	start := r.Method == http.MethodPost
	if start {
		reason, minutes, ok = decodeEntry(w, r, 1, 15, 15)
		if !ok {
			return
		}
	}
	ctx := r.Context()
	err := a.inTx(ctx, func(tx pgx.Tx) error {
		var expires time.Time
		if err := tx.QueryRow(ctx, `SELECT expires_at FROM operator_entries WHERE id=$1 AND operator_id=$2 AND ended_at IS NULL AND expires_at>current_timestamp FOR UPDATE`, e.ID, user.ID).Scan(&expires); err != nil {
			return err
		}
		e.ExpiresAt = expires
		var until *time.Time
		var storedReason *string
		if start {
			end := minTime(a.now().Add(time.Duration(minutes)*time.Minute), expires)
			until = &end
			storedReason = &reason
			e.WriteUntil = end
		} else {
			e.WriteUntil = time.Time{}
		}
		if _, err := tx.Exec(ctx, `UPDATE operator_entries SET write_until=$2,write_reason=$3 WHERE id=$1`, e.ID, until, storedReason); err != nil {
			return err
		}
		if start {
			return a.rowEvent(ctx, tx, Event{Name: "admin.tenant.write_started", User: user, TenantID: e.TenantID, EntryID: e.ID, Reason: reason, Until: e.WriteUntil})
		}
		return nil
	})
	if err != nil {
		a.entryUnavailable(w, r, err)
		return
	}
	a.writeSession(w, r.WithContext(ContextWithEntry(ctx, e)), 200, user)
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (a *Auth) exitEntry(w http.ResponseWriter, r *http.Request) {
	user, e, ok := entryCaller(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	home := User{ID: user.ID, Email: user.Email, Operator: true}
	err := a.inTx(ctx, func(tx pgx.Tx) error {
		var homeID *int64
		if err := tx.QueryRow(ctx, `SELECT home_tenant_id FROM operator_entries WHERE id=$1 AND ended_at IS NULL FOR UPDATE`, e.ID).Scan(&homeID); err != nil {
			return err
		}
		if err := a.endEntries(ctx, tx, user, e.ID, "exit"); err != nil {
			return err
		}
		var role string
		var personal bool
		var err error
		if homeID != nil {
			err = tx.QueryRow(ctx, `SELECT m.tenant_id,m.role,coalesce(t.personal_user_id=m.user_id,false) FROM memberships m JOIN tenants t ON t.id=m.tenant_id WHERE m.tenant_id=$1 AND m.user_id=$2`, *homeID, user.ID).Scan(&home.TenantID, &role, &personal)
		} else {
			err = pgx.ErrNoRows
		}
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, pickTenantSQL, user.ID).Scan(&home.TenantID, &role, &personal)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		home.Role = a.memberRole(role, personal)
		return nil
	})
	if err != nil {
		a.entryUnavailable(w, r, err)
		return
	}
	if home.TenantID == 0 {
		if err := a.sessions.Destroy(ctx); err != nil {
			a.entryUnavailable(w, r, err)
			return
		}
		unauthorized(w, r)
		return
	}
	version, _ := a.sessions.Get(ctx, sessionVersionKey).(int64)
	if version == 0 {
		version = 1
	}
	if err := a.putSession(ctx, home, version); err != nil {
		a.entryUnavailable(w, r, err)
		return
	}
	// A zero entry clears the request view for this response.
	ctx = context.WithValue(ctx, entryContextKey{}, nil)
	a.writeSession(w, r.WithContext(ctx), 200, home)
}

// endEntries ends one entry, or each open entry of user when id is zero.
func (a *Auth) endEntries(ctx context.Context, tx pgx.Tx, user User, id int64, cause string) error {
	rows, err := tx.Query(ctx, `UPDATE operator_entries SET ended_at=current_timestamp,end_cause=$3 WHERE operator_id=$1 AND ($2::bigint=0 OR id=$2) AND ended_at IS NULL RETURNING id,tenant_id`, user.ID, id, cause)
	if err != nil {
		return err
	}
	var ended []Entry
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.TenantID); err != nil {
			rows.Close()
			return err
		}
		ended = append(ended, e)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, e := range ended {
		if err := a.rowEvent(ctx, tx, Event{Name: "admin.tenant.exited", User: user, TenantID: e.TenantID, EntryID: e.ID, Cause: cause}); err != nil {
			return err
		}
	}
	return nil
}
