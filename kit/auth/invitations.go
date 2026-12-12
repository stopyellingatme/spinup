package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/mail"
)

// InvitationLifetime is the validity period of an invitation token.
const InvitationLifetime = 7 * 24 * time.Hour

// InvitationData is the data of the invitation mail templates. It never holds
// the token outside URL.
type InvitationData struct {
	// URL is the trusted public invitation link, with the one-use token in the
	// URL fragment.
	URL string
	// TenantName is the name of the tenant of the invitation.
	TenantName string
	// InviterEmail is the email of the admin that sent the invitation.
	InviterEmail string
	// Role is the role of the new membership.
	Role string
}

// invitation is one open invitation in the body of GET /api/tenant/invitations.
type invitation struct {
	ID        int64     `json:"id"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

const (
	noMailerDetail      = "This app sends no invitation mail. Try: ask an operator of this app to add the member."
	inviteInvalidDetail = "The invitation link is not valid, is used, or is expired. Try: ask an admin of the tenant for a new invitation."
	otherEmailDetail    = "This invitation is for another email address. Try: sign out, then open the link again."
	signInDetail        = "Sign in to accept this invitation. Try: sign in, then open the link again."
)

// invitationMessage renders the invitation mail with the link baseURL#token.
func invitationMessage(o teamOptions, to, token string, data InvitationData) (mail.Message, error) {
	data.URL = o.baseURL + "#" + token
	return mail.Render(o.templates, "invitation", o.from, to, data)
}

// newInviteToken returns a token of 32 random bytes and its SHA-256 hash.
func newInviteToken() (token string, digest []byte) {
	var raw [32]byte
	_, _ = rand.Read(raw[:])
	sum := sha256.Sum256(raw[:])
	return base64.RawURLEncoding.EncodeToString(raw[:]), sum[:]
}

// inviteDigest returns the SHA-256 hash of a token. ok is false when the token
// is not the URL-safe base64 form of 32 bytes.
func inviteDigest(token string) (digest []byte, ok bool) {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) != 32 {
		return nil, false
	}
	sum := sha256.Sum256(raw)
	return sum[:], true
}

func (h *teamHandler) listInvitations(w http.ResponseWriter, r *http.Request) {
	user, ok := h.admin(w, r)
	if !ok {
		return
	}
	rows, err := h.auth.pool.Query(r.Context(), `SELECT id, email, role, created_at, expires_at FROM invitations
WHERE tenant_id = $1 AND accepted_at IS NULL AND expires_at > $2
ORDER BY created_at, id`, user.TenantID, h.auth.now())
	if err != nil {
		h.auth.internalError(w, r, "list the invitations", inviteHint(err))
		return
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (invitation, error) {
		var i invitation
		err := row.Scan(&i.ID, &i.Email, &i.Role, &i.CreatedAt, &i.ExpiresAt)
		return i, err
	})
	if err != nil {
		h.auth.internalError(w, r, "list the invitations", err)
		return
	}
	if list == nil {
		list = []invitation{}
	}
	_ = httpx.WriteJSON(w, http.StatusOK, struct {
		Invitations []invitation `json:"invitations"`
	}{list})
}

// invite stores a new invitation and sends its mail in one transaction. A
// failed mail stores no row. A second invitation for the same email replaces
// the first one, so the first token stops working.
func (h *teamHandler) invite(w http.ResponseWriter, r *http.Request) {
	user, ok := h.admin(w, r)
	if !ok {
		return
	}
	if h.opts.mailer == nil {
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusNotImplemented, Detail: noMailerDetail})
		return
	}
	var in struct {
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	email, valid := normalizeEmail(in.Email)
	if !valid {
		invalid(w, r, []httpx.FieldError{{Field: "email", Message: "Enter a valid email address."}})
		return
	}
	role := in.Role
	if role == "" {
		role = h.auth.roles.Default
	}
	if !h.auth.roles.Valid(role) {
		unknownRole(w, r, h.auth.roles)
		return
	}
	ctx := r.Context()
	now := h.auth.now()
	sent := invitation{Email: email, Role: role, CreatedAt: now, ExpiresAt: now.Add(InvitationLifetime)}
	err := h.auth.inTx(ctx, func(tx pgx.Tx) error {
		if err := bindActor(ctx, tx, user); err != nil {
			return err
		}
		var member bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM memberships AS m JOIN users AS u ON u.id = m.user_id
WHERE m.tenant_id = $1 AND u.email = $2)`, user.TenantID, email).Scan(&member); err != nil {
			return schemaHint(err)
		}
		if member {
			return ErrAlreadyMember
		}
		var tenantName string
		if err := tx.QueryRow(ctx, `SELECT name FROM tenants WHERE id = $1`, user.TenantID).Scan(&tenantName); err != nil {
			return schemaHint(err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM invitations WHERE tenant_id = $1 AND email = $2 AND accepted_at IS NULL`, user.TenantID, email); err != nil {
			return inviteHint(err)
		}
		token, digest := newInviteToken()
		if err := tx.QueryRow(ctx, `INSERT INTO invitations (tenant_id, email, role, token_hash, invited_by, created_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`, user.TenantID, email, role, digest, user.ID, sent.CreatedAt, sent.ExpiresAt).Scan(&sent.ID); err != nil {
			return inviteHint(err)
		}
		msg, err := invitationMessage(h.opts, email, token, InvitationData{TenantName: tenantName, InviterEmail: user.Email, Role: role})
		if err != nil {
			return err
		}
		return h.opts.mailer.Send(ctx, msg)
	})
	switch {
	case errors.Is(err, ErrAlreadyMember):
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusConflict, Detail: "This email address is already a member of the tenant. Try: change the role of the member instead.",
			Errors: []httpx.FieldError{{Field: "email", Message: "This email address is already a member."}}})
		return
	case pgCode(err) == "23505": // unique_violation: a concurrent invitation of the same email
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusConflict, Detail: "Another invitation for this email address is in progress. Try: reload the invitation list."})
		return
	case err != nil:
		// Never log the token or the mail content.
		h.auth.internalError(w, r, "send an invitation", errors.New(firstLine(err)))
		return
	}
	h.auth.notify(ctx, Event{Name: EventInvitationSend, User: user})
	_ = httpx.WriteJSON(w, http.StatusCreated, struct {
		Invitation invitation `json:"invitation"`
	}{sent})
}

func (h *teamHandler) deleteInvitation(w http.ResponseWriter, r *http.Request) {
	user, ok := h.admin(w, r)
	if !ok {
		return
	}
	const missing = "The invitation does not exist in this tenant. Try: reload the invitation list."
	id, ok := pathID(w, r, "id", missing)
	if !ok {
		return
	}
	ctx := r.Context()
	var deleted int64
	err := h.auth.inTx(ctx, func(tx pgx.Tx) error {
		if err := bindActor(ctx, tx, user); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM invitations WHERE id = $1 AND tenant_id = $2`, id, user.TenantID)
		deleted = tag.RowsAffected()
		return inviteHint(err)
	})
	if err != nil {
		h.auth.internalError(w, r, "delete an invitation", err)
		return
	}
	if deleted == 0 {
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusNotFound, Detail: missing})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// bindActor binds the session user as the audit actor of tx, so the trigger of
// invitations names the user of a route (ADR 0043 section 3.4). The value is
// the JSON object of the setting spinup.audit (ADR 0025 decision 4.2), with the
// fields that authsink.ActorContext gives a signed-in user. kit/auth does not
// import kit/audit, so it writes the setting itself. Without the audit module
// no trigger reads the setting, and it ends with the transaction.
func bindActor(ctx context.Context, tx pgx.Tx, user User) error {
	value, err := json.Marshal(struct {
		Kind      string `json:"kind"`
		ID        int64  `json:"id,omitempty"`
		Email     string `json:"email,omitempty"`
		Role      string `json:"role,omitempty"`
		Source    string `json:"source"`
		RequestID string `json:"request_id,omitempty"`
	}{"user", user.ID, user.Email, user.Role, "api", httpx.RequestIDFrom(ctx)})
	if err != nil {
		return fmt.Errorf("auth: encode the audit actor: %w\nTry: report this error, because the actor always encodes", err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('spinup.audit', $1, true)`, string(value)); err != nil {
		return fmt.Errorf("auth: bind the audit actor: %w\nTry: check the database connection and retry", err)
	}
	return nil
}

// openInvitation is an invitation as the lookup and the accept path read it.
type openInvitation struct {
	id, tenantID        int64
	email, role, tenant string
	state               string
	expires             time.Time
	accepted            *time.Time
	accountExists       bool
}

// valid reports whether the invitation is not used and not expired at now.
func (i openInvitation) valid(now time.Time) bool {
	return i.accepted == nil && now.Before(i.expires)
}

const readInvitationSQL = `SELECT i.id, i.tenant_id, i.email, i.role, i.expires_at, i.accepted_at, t.name, t.state,
    EXISTS (SELECT 1 FROM users AS u WHERE u.email = i.email)
FROM invitations AS i JOIN tenants AS t ON t.id = i.tenant_id
WHERE i.token_hash = $1 AND t.state <> 'removing'`

// rowQuerier runs a query that returns one row. A *pgxpool.Pool and a pgx.Tx
// satisfy it.
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// readInvitation reads the invitation with the token hash digest. With lock
// set, it locks the row. It returns pgx.ErrNoRows for an unknown token.
func readInvitation(ctx context.Context, q rowQuerier, digest []byte, lock bool) (openInvitation, error) {
	query := readInvitationSQL
	if lock {
		query += ` FOR UPDATE OF i FOR SHARE OF t`
	}
	var i openInvitation
	err := q.QueryRow(ctx, query, digest).Scan(&i.id, &i.tenantID, &i.email, &i.role, &i.expires, &i.accepted, &i.tenant, &i.state, &i.accountExists)
	return i, inviteHint(err)
}

// decodeToken reads the token field of the body. It answers 404 and returns
// false for a token that cannot be valid.
func decodeToken(w http.ResponseWriter, r *http.Request, token string) ([]byte, bool) {
	digest, ok := inviteDigest(token)
	if !ok {
		inviteInvalid(w, r)
	}
	return digest, ok
}

func inviteInvalid(w http.ResponseWriter, r *http.Request) {
	httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusNotFound, Detail: inviteInvalidDetail})
}

func (h *teamHandler) lookup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	digest, ok := decodeToken(w, r, in.Token)
	if !ok {
		return
	}
	inv, err := readInvitation(r.Context(), h.auth.pool, digest, false)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !inv.valid(h.auth.now())) {
		inviteInvalid(w, r)
		return
	}
	if err != nil {
		h.auth.internalError(w, r, "read an invitation", err)
		return
	}
	_ = httpx.WriteJSON(w, http.StatusOK, struct {
		Email         string `json:"email"`
		TenantName    string `json:"tenant_name"`
		Role          string `json:"role"`
		AccountExists bool   `json:"account_exists"`
	}{inv.email, inv.tenant, inv.role, inv.accountExists})
}

// errInviteInvalid, errInviteOtherEmail, and errInviteSignIn end an accept
// transaction with no change.
var (
	errInviteMarked     = errors.New("auth: the tenant is marked for removal")
	errInviteInvalid    = errors.New("auth: the invitation is not valid")
	errInviteOtherEmail = errors.New("auth: the invitation is for another email")
	errInviteSignIn     = errors.New("auth: the invitation needs a sign-in")
)

// accept accepts an invitation (ADR 0043 section 13.6). With a session of the
// email of the invitation, it adds the membership and switches the session to
// the tenant. With no session and no account, it makes the account, the
// membership, and the mark in one transaction, with no personal tenant, and
// starts a session in the tenant. The registration mode does not apply.
func (h *teamHandler) accept(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	digest, ok := decodeToken(w, r, in.Token)
	if !ok {
		return
	}
	if user, signedIn := UserFrom(r.Context()); signedIn {
		h.acceptSignedIn(w, r, digest, user)
		return
	}
	ctx := r.Context()
	var inv openInvitation
	err := h.auth.inTx(ctx, func(tx pgx.Tx) error {
		var err error
		inv, err = h.readAcceptInvitation(ctx, tx, digest)
		return err
	})
	if err != nil {
		h.acceptError(w, r, err)
		return
	}
	if inv.accountExists {
		noStore(w)
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusUnauthorized, Detail: signInDetail})
		return
	}
	switch n := passwordLength(in.Password); {
	case n < MinPasswordLength:
		invalid(w, r, []httpx.FieldError{{Field: "password", Message: fmt.Sprintf("Use at least %d characters.", MinPasswordLength)}})
		return
	case n > MaxPasswordLength:
		invalid(w, r, []httpx.FieldError{{Field: "password", Message: fmt.Sprintf("Use at most %d characters.", MaxPasswordLength)}})
		return
	}
	hash, err := h.auth.hash(ctx, in.Password)
	if err != nil {
		h.auth.hashFailed(w, r, "hash the password of an invitation", err)
		return
	}
	var user User
	var version int64
	err = h.auth.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockUsers(ctx, tx); err != nil {
			return err
		}
		inv, err := h.readAcceptInvitation(ctx, tx, digest)
		if err != nil {
			return err
		}
		if inv.accountExists {
			return errInviteSignIn
		}
		if err := h.auth.checkInviteAdmin(ctx, tx, inv); err != nil {
			return err
		}
		user = User{Email: inv.email, Role: inv.role, TenantID: inv.tenantID}
		if err := h.auth.rowEvent(ctx, tx, Event{Name: EventInvitationAccept, User: user}); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO users (email, password_hash) VALUES ($1, $2) RETURNING id, auth_version`, inv.email, hash).Scan(&user.ID, &version); err != nil {
			return schemaHint(err)
		}
		return h.auth.joinTenant(ctx, tx, inv, user.ID)
	})
	if err != nil {
		h.acceptError(w, r, err)
		return
	}
	if err := h.auth.putSession(ctx, user, version); err != nil {
		h.auth.internalError(w, r, "start a session", err)
		return
	}
	h.auth.notify(ctx, Event{Name: EventSignIn, User: user, Method: "password"})
	h.auth.writeSession(w, r, http.StatusCreated, user)
}

// acceptSignedIn accepts an invitation for the user of the session.
func (h *teamHandler) acceptSignedIn(w http.ResponseWriter, r *http.Request, digest []byte, user User) {
	ctx := r.Context()
	err := h.auth.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockUsers(ctx, tx); err != nil {
			return err
		}
		inv, err := h.readAcceptInvitation(ctx, tx, digest)
		if err != nil {
			return err
		}
		if inv.email != user.Email {
			return errInviteOtherEmail
		}
		if err := h.auth.checkInviteAdmin(ctx, tx, inv); err != nil {
			return err
		}
		user.TenantID, user.Role = inv.tenantID, inv.role
		if err := h.auth.rowEvent(ctx, tx, Event{Name: EventInvitationAccept, User: user}); err != nil {
			return err
		}
		if err := h.auth.joinTenant(ctx, tx, inv, user.ID); err != nil {
			return err
		}
		// A member that an operator added before the accept keeps the role.
		var role string
		var personal bool
		if err := tx.QueryRow(ctx, `SELECT m.role, coalesce(t.personal_user_id = m.user_id, false)
FROM memberships AS m JOIN tenants AS t ON t.id = m.tenant_id
WHERE m.tenant_id = $1 AND m.user_id = $2`, inv.tenantID, user.ID).Scan(&role, &personal); err != nil {
			return schemaHint(err)
		}
		user.Role = h.auth.memberRole(role, personal)
		return nil
	})
	if err != nil {
		h.acceptError(w, r, err)
		return
	}
	version, ok := h.auth.sessions.Get(ctx, sessionVersionKey).(int64)
	if !ok {
		version = 1 // a session from before auth versions
	}
	if err := h.auth.putSession(ctx, user, version); err != nil {
		h.auth.internalError(w, r, "renew the session", err)
		return
	}
	h.auth.writeSession(w, r, http.StatusOK, user)
}

// checkInviteAdmin returns errInviteInvalid when the tenant of the invitation
// has no member with the admin role and the invitation gives another role. So
// an accept never makes a tenant with members and no admin (ADR 0043 section
// 4.12). An example: the only admin sends an invitation, then leaves the tenant
// as its last member. The caller holds the lock of lockUsers, as each member
// function does, and memberRows locks the memberships of the tenant.
func (a *Auth) checkInviteAdmin(ctx context.Context, tx pgx.Tx, inv openInvitation) error {
	if inv.role == a.roles.Admin {
		return nil
	}
	members, err := memberRows(ctx, tx, `m.tenant_id = $1`, inv.tenantID)
	if err != nil {
		return fmt.Errorf("auth: cannot read the members of tenant %d: %w\nTry: check the database schema and connection", inv.tenantID, schemaHint(err))
	}
	for _, m := range members {
		if a.memberRole(m.role, m.personal) == a.roles.Admin {
			return nil
		}
	}
	return errInviteInvalid
}

// joinTenant adds the membership of the invitation and marks the invitation as
// accepted, in the transaction of the accept.
func (a *Auth) joinTenant(ctx context.Context, tx pgx.Tx, inv openInvitation, userID int64) error {
	if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, $3) ON CONFLICT (tenant_id, user_id) DO NOTHING`, inv.tenantID, userID, inv.role); err != nil {
		return schemaHint(err)
	}
	_, err := tx.Exec(ctx, `UPDATE invitations SET accepted_at = $2 WHERE id = $1`, inv.id, a.now())
	return inviteHint(err)
}

// acceptError answers an error of the accept transaction.
func (h *teamHandler) acceptError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errInviteMarked):
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusConflict, Detail: inviteMarkedDetail})
	case errors.Is(err, errInviteInvalid):
		inviteInvalid(w, r)
	case errors.Is(err, errInviteOtherEmail):
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusConflict, Detail: otherEmailDetail})
	case errors.Is(err, errInviteSignIn):
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusUnauthorized, Detail: signInDetail})
	case pgCode(err) == "23505": // unique_violation: a concurrent sign-up of the same email
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusUnauthorized, Detail: signInDetail})
	default:
		h.auth.internalError(w, r, "accept an invitation", err)
	}
}

// inviteHint adds a Try line to the error of a query on a database without
// the table invitations.
func inviteHint(err error) error {
	if code := pgCode(err); code == "42P01" { // undefined_table
		return fmt.Errorf("auth: the database lacks the table of the auth migration 00018_invitations.sql: %w\nTry: run spinup db migrate up, then start the API again", err)
	}
	return schemaHint(err)
}

// readAcceptInvitation locks the invitation and tenant before it checks admission.
func (h *teamHandler) readAcceptInvitation(ctx context.Context, tx pgx.Tx, digest []byte) (openInvitation, error) {
	inv, err := readInvitation(ctx, tx, digest, true)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !inv.valid(h.auth.now())) {
		return inv, errInviteInvalid
	}
	if err != nil {
		return inv, err
	}
	if inv.state == "marked" {
		return inv, errInviteMarked
	}
	return inv, nil
}
