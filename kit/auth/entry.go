package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/stopyellingatme/spinup/kit/httpx"
)

const sessionEntryKey = "auth.entry_id"

type entryContextKey struct{}
type entryEndKey struct{}

// Entry is the operator entry of a session.
type Entry struct {
	ID         int64
	TenantID   int64
	OperatorID int64
	ExpiresAt  time.Time
	// WriteUntil is zero when the write mode is off.
	WriteUntil time.Time
}

// Write reports whether the write mode is on at now.
func (e Entry) Write(now time.Time) bool {
	return now.Before(e.ExpiresAt) && now.Before(e.WriteUntil)
}

// EntryFrom returns the entry of the request. A bearer request has no entry.
func EntryFrom(ctx context.Context) (e Entry, ok bool) {
	if viaBearer(ctx) {
		return Entry{}, false
	}
	e, ok = ctx.Value(entryContextKey{}).(Entry)
	return e, ok
}

// ContextWithEntry stores e in ctx. Use it only in tests.
func ContextWithEntry(ctx context.Context, e Entry) context.Context {
	return context.WithValue(ctx, entryContextKey{}, e)
}

// WithEntry enables operator entries. New fails without WithEvents.
func WithEntry() Option { return func(o *options) { o.entry = true } }

// RefuseInEntry refuses a request in an operator entry, including the write mode.
func RefuseInEntry(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := EntryFrom(r.Context()); ok {
			if l := lookupFrom(r.Context()); l != nil {
				l.entryReadOnly = true
			}
			entryProblem(w, r, 403, "An operator in a tenant cannot do this. Try: exit the tenant, and ask an admin of the tenant to do it.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func entryProblem(w http.ResponseWriter, r *http.Request, status int, detail string) {
	noStore(w)
	httpx.WriteProblem(w, r, httpx.Problem{Status: status, Detail: detail})
}

func entryControl(r *http.Request) bool {
	switch r.Method + " " + r.URL.Path {
	case "POST /api/admin/entry/write", "DELETE /api/admin/entry/write", "POST /api/admin/entry/exit", "POST /api/auth/logout":
		return true
	}
	return false
}

// entryMiddleware checks the mode before a handler or an event can run.
func (a *Auth) entryMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e, ok := EntryFrom(r.Context())
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/session/tenant" {
			entryProblem(w, r, 409, "This session is in a tenant as an operator. Try: exit the tenant first.")
			return
		}
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/admin/tenants/") && strings.HasSuffix(r.URL.Path, "/enter") {
			entryProblem(w, r, 409, "This session is already in a tenant. Try: exit the tenant first.")
			return
		}
		safe := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
		write := e.Write(a.now())
		if !safe && !write && !entryControl(r) {
			lookupFrom(r.Context()).entryReadOnly = true
			noStore(w)
			httpx.WriteProblem(w, r, httpx.Problem{Status: 403, Type: "urn:auth:entry_read_only", Detail: "An operator in a tenant can only read. Try: start the write mode with a reason, or exit the tenant."})
			return
		}
		name := ""
		if r.Method == http.MethodGet && r.URL.Path != "/api/session" && !strings.HasPrefix(r.URL.Path, "/api/admin/entry/") {
			name = "admin.tenant.viewed"
		}
		if !safe && write && !strings.HasPrefix(r.URL.Path, "/api/admin/entry/") {
			name = "admin.tenant.write"
		}
		if name != "" {
			user, _ := UserFrom(r.Context())
			ev := Event{Name: name, User: user, TenantID: e.TenantID, EntryID: e.ID, HTTPMethod: r.Method, Path: entryPath(r.URL.Path)}
			if name == "admin.tenant.write" {
				ev.Reason = lookupFrom(r.Context()).writeReason
			}
			if err := a.rowEvent(r.Context(), a.pool, ev); err != nil {
				a.entryUnavailable(w, r, err)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func entryPath(path string) string {
	if len(path) > 256 {
		return path[:256]
	}
	return path
}

func (a *Auth) entryUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	a.logger.ErrorContext(r.Context(), "auth: cannot record or change an operator entry", "error", err)
	entryProblem(w, r, 503, "The operator entry failed because its record could not be stored. Try: check the audit store, then repeat the request.")
}

// ErrSessionChanged indicates that the session, user, tenant, or entry changed.
var ErrSessionChanged = errors.New("auth: the session changed")

// Recheck reads the session from the database and compares it with r.
// A bearer request has no session. The key middleware checks the key on each connect.
// The maximum stream age still ends the stream.
func (a *Auth) Recheck(ctx context.Context, r *http.Request) error {
	if viaBearer(r.Context()) {
		return nil
	}
	user, ok := UserFrom(r.Context())
	if !ok {
		return ErrSessionChanged
	}
	cookie, err := r.Cookie(CookieName)
	if err != nil {
		return ErrSessionChanged
	}
	sum := sha256.Sum256([]byte(cookie.Value))
	l := &sessionLookup{}
	ctx = context.WithValue(ctx, installedContextKey, l)
	data, found, err := (sessionStore{a: a}).FindCtx(ctx, base64.RawURLEncoding.EncodeToString(sum[:]))
	if err != nil {
		return err
	}
	if !found || !l.found || !l.member {
		return ErrSessionChanged
	}
	_, values, err := a.sessions.Codec.Decode(data)
	if err != nil {
		return err
	}
	version, ok := values[sessionVersionKey].(int64)
	if !ok {
		version = 1
	}
	entryID, _ := values[sessionEntryKey].(int64)
	oldEntry, _ := EntryFrom(r.Context())
	if l.version != version || l.user.ID != user.ID || l.user.TenantID != user.TenantID || l.entry.ID != oldEntry.ID || entryID != l.entry.ID || (entryID != 0 && (!a.entry || !a.now().Before(l.entry.ExpiresAt))) {
		return ErrSessionChanged
	}
	return nil
}
