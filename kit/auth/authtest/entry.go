package authtest

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"testing"
	"time"

	"github.com/alexedwards/scs/v2"
	"github.com/stopyellingatme/spinup/kit/auth"
)

// AsEntry returns a session cookie for an operator entry into tenantID.
// The fixture must come from TwoTenants. The operator must have the operator mark.
func AsEntry(t testing.TB, f *Fixture, operator auth.User, tenantID int64, write bool) *http.Cookie {
	t.Helper()
	if f == nil || f.pool == nil {
		t.Fatal("authtest: cannot create an entry without a fixture pool\nTry: use the fixture from TwoTenants")
	}
	ctx := t.Context()
	var version int64
	if err := f.pool.QueryRow(ctx, `SELECT auth_version FROM users WHERE id=$1 AND operator`, operator.ID).Scan(&version); err != nil {
		t.Fatalf("authtest: cannot read the operator: %v\nTry: give the account the operator mark", err)
	}
	var entryID int64
	var writeReason *string
	var writeUntil *time.Time
	if write {
		reason := "Change a test record"
		until := time.Now().Add(15 * time.Minute)
		writeReason = &reason
		writeUntil = &until
	}
	if err := f.pool.QueryRow(ctx, `INSERT INTO operator_entries(tenant_id,operator_id,home_tenant_id,reason,expires_at,write_reason,write_until) VALUES($1,$2,$3,'Inspect a test record',current_timestamp+interval '30 minutes',$4,$5) RETURNING id`, tenantID, operator.ID, operator.TenantID, writeReason, writeUntil).Scan(&entryID); err != nil {
		t.Fatalf("authtest: cannot create the entry: %v\nTry: apply the auth kit migrations", err)
	}
	token := rand.Text()
	expiry := time.Now().Add(time.Hour)
	data, err := (scs.GobCodec{}).Encode(expiry, map[string]any{"auth.user_id": operator.ID, "auth.version": version, "auth.tenant_id": tenantID, "auth.entry_id": entryID})
	if err != nil {
		t.Fatalf("authtest: cannot encode the entry session: %v\nTry: check the session values", err)
	}
	sum := sha256.Sum256([]byte(token))
	if _, err := f.pool.Exec(ctx, `INSERT INTO sessions(token,data,expiry,user_id,tenant_id,entry_id) VALUES($1,$2,$3,$4,$5,$6)`, base64.RawURLEncoding.EncodeToString(sum[:]), data, expiry, operator.ID, tenantID, entryID); err != nil {
		t.Fatalf("authtest: cannot create the entry session: %v\nTry: apply the auth kit migrations", err)
	}
	return &http.Cookie{Name: auth.CookieName, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Expires: expiry}
}
