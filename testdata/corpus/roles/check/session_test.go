package upgrade_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/alexedwards/scs/v2"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/db"
)

// TestUpgradedUsersDefaultRole checks existing sessions without a network listener.
// The users of app migration 00004 come after kit migration 00012, so they have
// no tenant. Each user gets a personal tenant as a session start gives it (ADR
// 0043 section 4.5). The membership role stays empty, as the backfill of 00012
// writes it. An empty role in a personal tenant reads as the admin role (section 2.3).
func TestUpgradedUsersDefaultRole(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is not set")
	}
	ctx := t.Context()
	pool, err := db.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	a, err := auth.New(pool, auth.WithSecureCookie(false))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := a.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	mux := http.NewServeMux()
	a.Routes(mux)
	handler := a.Middleware()(mux)
	for _, email := range []string{"one@example.com", "two@example.com"} {
		var id int64
		var storedRole string
		if err := pool.QueryRow(ctx, "SELECT id, role FROM users WHERE email = $1", email).Scan(&id, &storedRole); err != nil {
			t.Fatal(err)
		}
		if storedRole != "" {
			t.Fatalf("%s: stored role = %q, want empty", email, storedRole)
		}
		var tenantID int64
		if err := pool.QueryRow(ctx, "INSERT INTO tenants (name, personal_user_id) VALUES ($1, $2) ON CONFLICT (personal_user_id) DO UPDATE SET name = EXCLUDED.name RETURNING id", email, id).Scan(&tenantID); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, "INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, '') ON CONFLICT (tenant_id, user_id) DO NOTHING", tenantID, id); err != nil {
			t.Fatal(err)
		}
		// The test leaves the database as the migrations left it. A tenant that
		// outlives its user would stop the rollback of kit migration 00012.
		defer func() {
			if _, err := pool.Exec(context.Background(), "DELETE FROM tenants WHERE id = $1", tenantID); err != nil {
				t.Error(err)
			}
		}()
		// The session holds the values and the columns that a sign-in writes.
		expiry := time.Now().Add(time.Hour)
		codec := scs.New().Codec
		data, err := codec.Encode(expiry, map[string]any{"auth.user_id": id, "auth.version": int64(1), "auth.tenant_id": tenantID})
		if err != nil {
			t.Fatal(err)
		}
		token := "upgrade-existing-user-" + strconv.FormatInt(id, 10)
		hash := sha256.Sum256([]byte(token))
		defer func() {
			if _, err := pool.Exec(context.Background(), "DELETE FROM sessions WHERE token = $1", base64.RawURLEncoding.EncodeToString(hash[:])); err != nil {
				t.Error(err)
			}
		}()
		if _, err := pool.Exec(ctx, "INSERT INTO sessions (token,data,expiry,user_id,tenant_id) VALUES ($1,$2,$3,$4,$5) ON CONFLICT (token) DO UPDATE SET data=$2,expiry=$3,user_id=$4,tenant_id=$5", base64.RawURLEncoding.EncodeToString(hash[:]), data, expiry, id, tenantID); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/session", nil)
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if out.Code != http.StatusOK {
			t.Fatalf("session: %d %s", out.Code, out.Body.String())
		}
		var session struct {
			User auth.User `json:"user"`
		}
		if err := json.Unmarshal(out.Body.Bytes(), &session); err != nil {
			t.Fatal(err)
		}
		if want := (auth.User{ID: id, Email: email, Role: auth.DefaultRoles().Admin, TenantID: tenantID}); session.User != want {
			t.Fatalf("session user = %+v, want %+v", session.User, want)
		}
	}
}
