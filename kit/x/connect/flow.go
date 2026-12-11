package connect

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/crypt"
	"github.com/stopyellingatme/spinup/kit/db"
)

// stateLife is the life of an open flow (ADR 0049 section 6.8).
const stateLife = 10 * time.Minute

// The error codes of the callback (ADR 0049 section 6.5).
const (
	codeSession   = "session"
	codeState     = "state"
	codeDenied    = "denied"
	codeExchange  = "exchange"
	codeScope     = "scope"
	codeIdentity  = "identity"
	codeNoRefresh = "no_refresh"
	codeStore     = "store"
)

var b64 = base64.RawURLEncoding

// redirectURL is the callback address that the owner registers at the provider (5.5).
func (s *Service) redirectURL(provider string) string {
	return s.origin + SessionPrefix + provider + "/callback"
}

func stateContext(tenantID int64, digest [32]byte) crypt.Context {
	return crypt.Context{Table: "connect_states", Column: "verifier", TenantID: tenantID, Row: hex.EncodeToString(digest[:])}
}

// start runs the steps of ADR 0049 section 6.4 and returns the authorize URL.
func (s *Service) start(ctx context.Context, u auth.User, p Provider) (string, error) {
	state := make([]byte, 32)
	if _, err := io.ReadFull(s.random, state); err != nil {
		return "", fmt.Errorf("connect: cannot read a random value: %w\nTry: check the random source of the host", err)
	}
	var verifier, challenge string
	if p.UsesPKCE() {
		raw := make([]byte, 32)
		if _, err := io.ReadFull(s.random, raw); err != nil {
			return "", fmt.Errorf("connect: cannot read a random value: %w\nTry: check the random source of the host", err)
		}
		verifier = b64.EncodeToString(raw)
		sum := sha256.Sum256([]byte(verifier))
		challenge = b64.EncodeToString(sum[:])
	}
	digest := sha256.Sum256(state)
	sealed := ""
	if verifier != "" {
		v, err := s.keys.Seal(stateContext(u.TenantID, digest), []byte(verifier))
		if err != nil {
			return "", err
		}
		sealed = v
	}
	authURL, err := p.AuthURL(AuthParams{State: b64.EncodeToString(state), RedirectURL: s.redirectURL(p.Name()), Challenge: challenge})
	if err != nil {
		return "", err
	}
	now := s.now()
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM connect_states WHERE tenant_id = $1 AND (expires_at <= $2 OR (user_id = $3 AND provider = $4))`,
			u.TenantID, now, u.ID, p.Name()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO connect_states (state_digest, tenant_id, user_id, provider, verifier, expires_at) VALUES ($1, $2, $3, $4, $5, $6)`,
			digest[:], u.TenantID, u.ID, p.Name(), sealed, now.Add(stateLife))
		return err
	})
	if err != nil {
		return "", dbError("store the state of the flow", err)
	}
	return authURL, nil
}

// flowError is a failure of the callback: the code of the redirect and the error for the log.
type flowError struct {
	code string
	err  error
}

func fail(code string, err error) *flowError { return &flowError{code: code, err: err} }

// callback runs the steps 2 to 8 of ADR 0049 section 6.5. Step 1 ran in the handler.
// It returns nil on success.
func (s *Service) callback(ctx context.Context, u auth.User, providerName string, q url.Values) *flowError {
	// Step 2: the state row is gone before the code is used, also when a later step fails.
	raw, err := b64.Strict().DecodeString(q.Get("state"))
	if err != nil || len(raw) != 32 {
		return fail(codeState, errors.New("the state parameter is missing or has another form"))
	}
	digest := sha256.Sum256(raw)
	var (
		userID          int64
		provider, field string
		expires         = s.now()
	)
	err = s.pool.QueryRow(ctx, `DELETE FROM connect_states WHERE state_digest = $1 AND tenant_id = $2 RETURNING user_id, provider, verifier, expires_at`,
		digest[:], u.TenantID).Scan(&userID, &provider, &field, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return fail(codeState, errors.New("no open flow of the tenant has the state"))
	}
	if err != nil {
		return fail(codeState, dbError("read the state of the flow", err))
	}
	// Step 3.
	p, known := s.providers[providerName]
	if !expires.After(s.now()) || userID != u.ID || provider != providerName || !known {
		return fail(codeState, errors.New("the state is past its end, or it belongs to another user, tenant, or provider"))
	}
	// Step 4.
	if q.Get("error") != "" || q.Get("code") == "" {
		return fail(codeDenied, errors.New("the provider returned no code"))
	}
	verifier := ""
	if field != "" {
		plain, err := s.keys.Open(stateContext(u.TenantID, digest), field)
		if err != nil {
			return fail(codeState, fmt.Errorf("connect: cannot open the verifier of the flow: %w", err))
		}
		verifier = string(plain)
	}
	// Step 5.
	t, err := p.Exchange(ctx, ExchangeParams{Code: q.Get("code"), RedirectURL: s.redirectURL(providerName), Verifier: verifier})
	if err != nil {
		return fail(codeExchange, err)
	}
	// Step 6: the scope check. An answer with no scope field grants the scopes of the provider.
	granted := t.Scopes
	if granted == nil {
		granted = p.Scopes()
	}
	for _, want := range p.Scopes() {
		if !slices.Contains(granted, want) {
			return fail(codeScope, fmt.Errorf("the grant lacks the scope %s", want))
		}
	}
	granted = slices.Clone(granted)
	slices.Sort(granted)
	granted = slices.Compact(granted)
	// Step 7.
	acc, err := p.Identity(ctx, t)
	if err != nil {
		return fail(codeIdentity, err)
	}
	if acc.ID == "" || len(acc.ID) > 200 || !utf8.ValidString(acc.ID) {
		return fail(codeIdentity, errors.New("the account ID is empty, longer than 200 bytes, or not UTF-8"))
	}
	acc.Label = cutLabel(acc.Label)
	// Step 8.
	return s.store(ctx, u, p, acc, t, granted)
}

// cutLabel keeps a label of at most 200 bytes of valid UTF-8.
func cutLabel(label string) string {
	if !utf8.ValidString(label) {
		return ""
	}
	for len(label) > 200 {
		_, size := utf8.DecodeLastRuneInString(label)
		label = label[:len(label)-size]
	}
	return label
}

// store is step 8 of ADR 0049 section 6.5: the account lock, the refresh token check of 6.6,
// and the insert or update by the key of 2.4 with the audit event.
func (s *Service) store(ctx context.Context, u auth.User, p Provider, acc Account, t Token, scopes []string) *flowError {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fail(codeStore, dbError("start the store", err))
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := db.TenantActive(ctx, tx, u.TenantID); err != nil {
		if errors.Is(err, db.ErrTenantNotActive) {
			return fail(codeSession, err)
		}
		return fail(codeStore, err)
	}
	if err := s.lockAccount(ctx, tx, p.Name(), acc.ID); err != nil {
		return fail(codeStore, err)
	}
	var (
		id         int64
		status     string
		hasRefresh bool
	)
	err = tx.QueryRow(ctx, `SELECT id, status, refresh_token IS NOT NULL FROM connect_connections
WHERE tenant_id = $1 AND provider = $2 AND account_id = $3 FOR UPDATE`, u.TenantID, p.Name(), acc.ID).Scan(&id, &status, &hasRefresh)
	exists := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fail(codeStore, dbError("read the connection", err))
	}
	if !t.Expiry.IsZero() && t.Refresh == "" && (!exists || status != statusActive || !hasRefresh) {
		return fail(codeNoRefresh, errors.New("the token has an end and the answer holds no refresh token"))
	}
	sealedAccess, err := s.keys.Seal(sealContext("access_token", u.TenantID, p.Name(), acc.ID), []byte(t.Access))
	if err != nil {
		return fail(codeStore, err)
	}
	var sealedRefresh *string
	if t.Refresh != "" {
		v, err := s.keys.Seal(sealContext("refresh_token", u.TenantID, p.Name(), acc.ID), []byte(t.Refresh))
		if err != nil {
			return fail(codeStore, err)
		}
		sealedRefresh = &v
	}
	now := s.now()
	action := actionConnected
	if exists {
		action = actionReconnected
		_, err = tx.Exec(ctx, `UPDATE connect_connections SET account_label = $3, scopes = $4, status = 'active', reason = '',
    generation = generation + 1, access_token = $5, refresh_token = coalesce($6, refresh_token), expires_at = $7, retry_at = NULL,
    connected_by = $8, updated_at = $9 WHERE tenant_id = $1 AND id = $2`,
			u.TenantID, id, acc.Label, scopes, sealedAccess, sealedRefresh, nullTime(t.Expiry), u.ID, now)
	} else {
		err = tx.QueryRow(ctx, `INSERT INTO connect_connections (tenant_id, provider, account_id, account_label, scopes, access_token, refresh_token,
    expires_at, connected_by, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10) RETURNING id`,
			u.TenantID, p.Name(), acc.ID, acc.Label, scopes, sealedAccess, sealedRefresh, nullTime(t.Expiry), u.ID, now).Scan(&id)
	}
	if err != nil {
		return fail(codeStore, dbError("store the connection", err))
	}
	if err := s.event(ctx, tx, action, u.TenantID, id, p.Name(), statusActive, ""); err != nil {
		return fail(codeStore, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fail(codeStore, dbError("store the connection", err))
	}
	s.logger.InfoContext(ctx, "connect: the account is connected", "connection_id", id, "provider", p.Name(), "reconnect", exists)
	return nil
}
