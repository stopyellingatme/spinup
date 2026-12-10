package auth

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	netmail "net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/mail"
)

// TeamOption configures the member and invitation routes of TeamRoutes.
type TeamOption func(*teamOptions)

type teamOptions struct {
	mailer        mail.Mailer
	from, baseURL string
	templates     fs.FS
}

// WithTeamMailer sends the invitation mail with m. Without a mailer,
// POST /api/tenant/invitations answers 501 and writes no row. The other routes
// work without a mailer.
func WithTeamMailer(m mail.Mailer) TeamOption { return func(o *teamOptions) { o.mailer = m } }

// WithInviteURL sets the trusted public URL of the invitation page, such as
// https://app.example/invite. The link of the mail is baseURL + "#" + token. A
// browser never sends the fragment to a server. The URL never comes from a
// request header.
func WithInviteURL(baseURL string) TeamOption { return func(o *teamOptions) { o.baseURL = baseURL } }

// WithTeamFrom sets the sender address of the invitation mail.
func WithTeamFrom(from string) TeamOption { return func(o *teamOptions) { o.from = from } }

// WithInviteTemplates uses the embedded files invitation.subject.tmpl,
// invitation.txt.tmpl, and invitation.html.tmpl. Each template gets
// InvitationData.
func WithInviteTemplates(files fs.FS) TeamOption {
	return func(o *teamOptions) { o.templates = files }
}

// teamHandler serves the member and invitation routes.
type teamHandler struct {
	auth *Auth
	opts teamOptions
}

// TeamRoutes registers the member routes and the invitation routes of ADR 0043
// section 13. Call it once before serving, and install Auth.Middleware on the mux.
//
//	PUT    /api/tenant                         {"name"}          -> 200 {"tenant"}, 401, 403, 422
//	GET    /api/tenant/members                                    -> 200 {"members","roles","can_manage","can_invite"}, 401, 403
//	PUT    /api/tenant/members/{user_id}       {"role"}          -> 200 {"member"}, 401, 403, 404, 409, 422
//	DELETE /api/tenant/members/{user_id}                          -> 204, 401, 403, 404, 409
//	GET    /api/tenant/invitations                                -> 200 {"invitations"}, 401, 403
//	POST   /api/tenant/invitations             {"email","role"}  -> 201 {"invitation"}, 401, 403, 409, 422, 501
//	DELETE /api/tenant/invitations/{id}                           -> 204, 401, 403, 404
//	POST   /api/auth/invitations/lookup        {"token"}         -> 200 {"email","tenant_name","role","account_exists"}, 404
//	POST   /api/auth/invitations/accept        {"token","password"} -> 200 or 201 with the body of GET /api/session, 401, 404, 409, 422
//
// Each route under /api/tenant acts on the active tenant of the session. A
// request with an API key gets 403. Only a member with the admin role changes
// the tenant, a member, or an invitation. A member can remove the own
// membership. Without WithTeamMailer, POST /api/tenant/invitations answers 501.
// With a mailer, TeamRoutes checks the invite URL, the sender, and the templates,
// and returns an error that ends with a Try line when one of them is not valid.
// The two public routes use the rate limit of POST /api/auth/reset/confirm.
func (a *Auth) TeamRoutes(mux *http.ServeMux, opts ...TeamOption) error {
	var o teamOptions
	for _, opt := range opts {
		opt(&o)
	}
	if o.mailer != nil {
		u, err := url.Parse(o.baseURL)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
			return errors.New("auth: cannot enable invitations: the public invite URL is not valid\nTry: pass the public /invite URL to auth.WithInviteURL")
		}
		o.baseURL = strings.TrimRight(o.baseURL, "/")
		if _, err := netmail.ParseAddress(o.from); err != nil {
			return errors.New("auth: cannot enable invitations: the sender is not valid\nTry: set MAIL_FROM to a valid sender address and pass it to auth.WithTeamFrom")
		}
		if o.templates == nil {
			return errors.New("auth: cannot enable invitations: no invitation templates are set\nTry: pass the mail templates to auth.WithInviteTemplates")
		}
		if _, err := invitationMessage(o, "check@example.com", "token", InvitationData{TenantName: "check", InviterEmail: "check@example.com", Role: "check"}); err != nil {
			return fmt.Errorf("auth: cannot enable invitations: %s\nTry: check MAIL_FROM and the invitation templates", firstLine(err))
		}
	}
	h := &teamHandler{auth: a, opts: o}
	mux.Handle("PUT /api/tenant", RefuseInEntry(a.endpoint(h.renameTenant)))
	mux.Handle("GET /api/tenant/members", a.endpoint(h.listMembers))
	mux.Handle("PUT /api/tenant/members/{user_id}", RefuseInEntry(a.endpoint(h.setMemberRole)))
	mux.Handle("DELETE /api/tenant/members/{user_id}", RefuseInEntry(a.endpoint(h.removeMember)))
	mux.Handle("GET /api/tenant/invitations", a.endpoint(h.listInvitations))
	mux.Handle("POST /api/tenant/invitations", RefuseInEntry(a.endpoint(h.invite)))
	mux.Handle("DELETE /api/tenant/invitations/{id}", RefuseInEntry(a.endpoint(h.deleteInvitation)))
	mux.Handle("POST "+pathInviteLookup, a.endpoint(h.lookup))
	mux.Handle("POST "+pathInviteAccept, RefuseInEntry(a.endpoint(h.accept)))
	return nil
}

// firstLine returns the first line of the error text, without its Try line.
func firstLine(err error) string {
	text, _, _ := strings.Cut(err.Error(), "\n")
	return text
}

// member is one member of a tenant in the body of GET /api/tenant/members.
type member struct {
	UserID    int64     `json:"user_id"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

// caller returns the user of a member route. It answers 401 with no user or
// no active tenant, and 403 for a request with an API key.
func (h *teamHandler) caller(w http.ResponseWriter, r *http.Request) (User, bool) {
	user, ok := UserFrom(r.Context())
	if !ok || user.TenantID == 0 {
		unauthorized(w, r)
		return User{}, false
	}
	if viaBearer(r.Context()) {
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusForbidden, Detail: "An API key cannot manage the members of a tenant. Try: sign in with an account and use the session."})
		return User{}, false
	}
	return user, true
}

// admin returns the user of a route that needs the admin role in the active
// tenant. It answers 403 for each other role.
func (h *teamHandler) admin(w http.ResponseWriter, r *http.Request) (User, bool) {
	user, ok := h.caller(w, r)
	if !ok {
		return User{}, false
	}
	if user.Role != h.auth.roles.Admin {
		notAdmin(w, r)
		return User{}, false
	}
	return user, true
}

func notAdmin(w http.ResponseWriter, r *http.Request) {
	httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusForbidden, Detail: "Only an admin of this tenant can do this. Try: ask an admin of the tenant."})
}

// decodeBody reads one JSON object into dst. It writes the problem and returns
// false when the body is not application/json or not one object with known fields.
func decodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusUnsupportedMediaType, Detail: "The request body must be application/json."})
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := httpx.DecodeJSON(r, dst); err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return false
	}
	return true
}

// pathID reads a positive ID from the path value name. It answers 404 and
// returns false for each other value.
func pathID(w http.ResponseWriter, r *http.Request, name, detail string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id <= 0 {
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusNotFound, Detail: detail})
		return 0, false
	}
	return id, true
}

const noMemberDetail = "This account is not a member of the tenant. Try: reload the member list."

func (h *teamHandler) renameTenant(w http.ResponseWriter, r *http.Request) {
	user, ok := h.admin(w, r)
	if !ok {
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.Name)
	if n := utf8.RuneCountInString(name); n < 1 || n > maxEmailLength || !utf8.ValidString(name) || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		invalid(w, r, []httpx.FieldError{{Field: "name", Message: fmt.Sprintf("Use between 1 and %d characters, with no control character.", maxEmailLength)}})
		return
	}
	var tenant Tenant
	err := h.auth.pool.QueryRow(r.Context(), `UPDATE tenants SET name = $2, updated_at = now() WHERE id = $1
RETURNING id, name, coalesce(personal_user_id = $3, false)`, user.TenantID, name, user.ID).Scan(&tenant.ID, &tenant.Name, &tenant.Personal)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusNotFound, Detail: "The active tenant does not exist. Try: sign in again."})
		return
	}
	if err != nil {
		h.auth.internalError(w, r, "rename a tenant", schemaHint(err))
		return
	}
	_ = httpx.WriteJSON(w, http.StatusOK, struct {
		Tenant Tenant `json:"tenant"`
	}{tenant})
}

func (h *teamHandler) listMembers(w http.ResponseWriter, r *http.Request) {
	user, ok := h.caller(w, r)
	if !ok {
		return
	}
	rows, err := h.auth.pool.Query(r.Context(), `SELECT u.id, u.email, m.role, coalesce(t.personal_user_id = m.user_id, false), m.created_at
FROM memberships AS m JOIN users AS u ON u.id = m.user_id JOIN tenants AS t ON t.id = m.tenant_id
WHERE m.tenant_id = $1
ORDER BY u.email, u.id`, user.TenantID)
	if err != nil {
		h.auth.internalError(w, r, "list the members", schemaHint(err))
		return
	}
	members, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (member, error) {
		var m member
		var personal bool
		err := row.Scan(&m.UserID, &m.Email, &m.Role, &personal, &m.CreatedAt)
		m.Role = h.auth.memberRole(m.Role, personal)
		return m, err
	})
	if err != nil {
		h.auth.internalError(w, r, "list the members", err)
		return
	}
	if members == nil {
		members = []member{}
	}
	manage := user.Role == h.auth.roles.Admin
	_ = httpx.WriteJSON(w, http.StatusOK, struct {
		Members   []member `json:"members"`
		Roles     []string `json:"roles"`
		CanManage bool     `json:"can_manage"`
		CanInvite bool     `json:"can_invite"`
	}{members, h.auth.Roles().Names, manage, manage && h.opts.mailer != nil})
}

func (h *teamHandler) setMemberRole(w http.ResponseWriter, r *http.Request) {
	user, ok := h.admin(w, r)
	if !ok {
		return
	}
	target, ok := pathID(w, r, "user_id", noMemberDetail)
	if !ok {
		return
	}
	var in struct {
		Role string `json:"role"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if !h.auth.roles.Valid(in.Role) {
		unknownRole(w, r, h.auth.roles)
		return
	}
	ctx := r.Context()
	var changed member
	err := h.auth.accountTx(ctx, "set member role", `id = $1`, target, func(tx pgx.Tx, subject User) error {
		if err := h.auth.setMemberRoleTx(ctx, tx, "set member role", user.TenantID, subject, in.Role); err != nil {
			return err
		}
		changed = member{UserID: subject.ID, Email: subject.Email, Role: in.Role}
		return tx.QueryRow(ctx, `SELECT created_at FROM memberships WHERE tenant_id = $1 AND user_id = $2`, user.TenantID, subject.ID).Scan(&changed.CreatedAt)
	})
	if err != nil {
		h.memberError(w, r, "change the role of a member", err)
		return
	}
	_ = httpx.WriteJSON(w, http.StatusOK, struct {
		Member member `json:"member"`
	}{changed})
}

func (h *teamHandler) removeMember(w http.ResponseWriter, r *http.Request) {
	user, ok := h.caller(w, r)
	if !ok {
		return
	}
	target, ok := pathID(w, r, "user_id", noMemberDetail)
	if !ok {
		return
	}
	// A member can leave a tenant. Only an admin removes another member.
	if target != user.ID && user.Role != h.auth.roles.Admin {
		notAdmin(w, r)
		return
	}
	ctx := r.Context()
	err := h.auth.accountTx(ctx, "remove member", `id = $1`, target, func(tx pgx.Tx, subject User) error {
		return h.auth.removeMemberTx(ctx, tx, "remove member", user.TenantID, subject)
	})
	if err != nil {
		h.memberError(w, r, "remove a member", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// memberError answers an error of a member change.
func (h *teamHandler) memberError(w http.ResponseWriter, r *http.Request, action string, err error) {
	switch {
	case errors.Is(err, ErrNotMember), errors.Is(err, ErrUserNotFound):
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusNotFound, Detail: noMemberDetail})
	case errors.Is(err, ErrLastAdmin):
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusConflict, Detail: fmt.Sprintf("The change would leave the tenant with no member with the role %s. Try: give the role %s to another member first.", h.auth.roles.Admin, h.auth.roles.Admin)})
	case errors.Is(err, ErrPersonalMember):
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusConflict, Detail: "A member cannot leave the own personal tenant. Try: keep this membership."})
	case errors.Is(err, ErrUnknownRole):
		unknownRole(w, r, h.auth.roles)
	default:
		h.auth.internalError(w, r, action, err)
	}
}

func unknownRole(w http.ResponseWriter, r *http.Request, roles Roles) {
	invalid(w, r, []httpx.FieldError{{Field: "role", Message: "Use one of the roles " + strings.Join(roles.Names, ", ") + "."}})
}

// sessionResponse is the body of GET /api/session (ADR 0043 section 4.11).
type sessionEntry struct {
	ID         int64      `json:"id"`
	TenantID   int64      `json:"tenant_id"`
	TenantName string     `json:"tenant_name"`
	ExpiresAt  time.Time  `json:"expires_at"`
	WriteUntil *time.Time `json:"write_until"`
}

type sessionResponse struct {
	TenantState string        `json:"tenant_state"`
	DeleteAfter *time.Time    `json:"delete_after"`
	Entry       *sessionEntry `json:"entry"`
	User        User          `json:"user"`
	// Tenant is the active tenant, or null when the request has none.
	Tenant *Tenant `json:"tenant"`
	// Tenants lists the memberships of the user in the order of section 4.5.
	Tenants []Membership `json:"tenants"`
}

// sessionBody returns the body of GET /api/session for user. A request with an
// API key gets only the tenant of the key, with the role of the key, and the kit
// reads no membership for it.
func (a *Auth) sessionBody(ctx context.Context, user User) (sessionResponse, error) {
	body := sessionResponse{User: user, Tenants: []Membership{}, TenantState: "active"}
	if user.TenantID != 0 {
		if l := lookupFrom(ctx); l != nil && l.member && l.user.TenantID == user.TenantID {
			body.TenantState, body.DeleteAfter = l.tenantState, l.deleteAfter
		} else if !viaBearer(ctx) {
			if err := a.pool.QueryRow(ctx, `SELECT state, delete_after FROM tenants WHERE id=$1`, user.TenantID).Scan(&body.TenantState, &body.DeleteAfter); err != nil {
				return sessionResponse{}, schemaHint(err)
			}
		}
	}
	if viaBearer(ctx) {
		if user.TenantID == 0 {
			return body, nil
		}
		tenant := Tenant{ID: user.TenantID}
		err := a.pool.QueryRow(ctx, `SELECT name, coalesce(personal_user_id = $2, false), state, delete_after FROM tenants WHERE id = $1`, user.TenantID, user.ID).Scan(&tenant.Name, &tenant.Personal, &body.TenantState, &body.DeleteAfter)
		if errors.Is(err, pgx.ErrNoRows) {
			return body, nil
		}
		if err != nil {
			return sessionResponse{}, schemaHint(err)
		}
		body.Tenant = &tenant
		body.Tenants = []Membership{{Tenant: tenant, Role: user.Role}}
		return body, nil
	}
	list, err := a.Memberships(ctx, user.ID)
	if err != nil {
		return sessionResponse{}, err
	}
	body.Tenants = list
	if e, ok := EntryFrom(ctx); ok {
		tenant := Tenant{ID: e.TenantID}
		if err := a.pool.QueryRow(ctx, `SELECT name, coalesce(personal_user_id=$2,false) FROM tenants WHERE id=$1`, e.TenantID, user.ID).Scan(&tenant.Name, &tenant.Personal); err != nil {
			return sessionResponse{}, schemaHint(err)
		}
		body.Tenant = &tenant
		body.Entry = &sessionEntry{ID: e.ID, TenantID: e.TenantID, TenantName: tenant.Name, ExpiresAt: e.ExpiresAt}
		if e.Write(a.now()) {
			until := e.WriteUntil
			body.Entry.WriteUntil = &until
		}
	}
	for _, m := range list {
		if m.ID == user.TenantID {
			tenant := m.Tenant
			body.Tenant = &tenant
		}
	}
	return body, nil
}

// writeSession answers with the body of GET /api/session for user.
func (a *Auth) writeSession(w http.ResponseWriter, r *http.Request, status int, user User) {
	body, err := a.sessionBody(r.Context(), user)
	if err != nil {
		a.internalError(w, r, "read the memberships", err)
		return
	}
	_ = httpx.WriteJSON(w, status, body)
}
