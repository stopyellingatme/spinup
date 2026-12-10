package auth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

func requireDB(t *testing.T) {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is not set")
	}
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func queryInt(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (f *fixture) userID(t *testing.T, email string) int64 {
	t.Helper()
	return queryInt(t, f.pool, `SELECT id FROM users WHERE email = $1`, email)
}

// personalTenant returns the personal tenant of the user and the stored role of its membership.
func (f *fixture) personalTenant(t *testing.T, userID int64) (int64, string) {
	t.Helper()
	var tenant int64
	var role string
	if err := f.pool.QueryRow(t.Context(), `SELECT t.id, m.role FROM tenants AS t JOIN memberships AS m ON m.tenant_id = t.id AND m.user_id = t.personal_user_id WHERE t.personal_user_id = $1`, userID).Scan(&tenant, &role); err != nil {
		t.Fatalf("personal tenant of %d: %v", userID, err)
	}
	return tenant, role
}

// sessionUser returns the user of GET /api/session, or false for 401.
func (f *fixture) sessionUser(t *testing.T, cookie string) (User, bool) {
	t.Helper()
	rec := f.do(t, request{method: http.MethodGet, path: "/api/session", cookie: cookie})
	if rec.Code == http.StatusUnauthorized {
		return User{}, false
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/session: %d %s", rec.Code, rec.Body)
	}
	return testkit.DecodeJSON[userResponse](t, rec).User, true
}

func (f *fixture) login(t *testing.T, email string) (User, string) {
	t.Helper()
	rec := f.do(t, request{method: http.MethodPost, path: "/api/auth/login", body: creds(email, goodPassword)})
	if rec.Code != http.StatusOK || sessionCookie(rec) == nil {
		t.Fatalf("login %s: %d %s", email, rec.Code, rec.Body)
	}
	return testkit.DecodeJSON[userResponse](t, rec).User, sessionCookie(rec).Value
}

func TestTenantsMigration(t *testing.T) {
	t.Parallel()
	requireDB(t)
	for _, withAudit := range []bool{false, true} {
		t.Run(map[bool]string{false: "auth", true: "auth and audit"}[withAudit], func(t *testing.T) {
			t.Parallel()
			// The test runs the Down part of 00012, so it stops before the later migrations.
			kit := packsql.Before(packsql.Kit(t, "auth"), "00013")
			if withAudit {
				// The fixture stops at 00012, so each KitDown below runs the Down part of 00012.
				kit = packsql.Before(packsql.Kit(t, "auth", "audit"), "00013")
			}
			pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Before(kit, "00012")))
			ctx := t.Context()
			insert := func(email, role string) int64 {
				t.Helper()
				return queryInt(t, pool, `INSERT INTO users (email, password_hash, role) VALUES ($1, 'unused', $2) RETURNING id`, email, role)
			}
			open := insert("open@example.com", "")
			manager := insert("manager@example.com", "manager")
			quiet := insert("quiet@example.com", "")
			longest := strings.Repeat("a", 254-len("@example.com")) + "@example.com"
			long := insert(longest, "")
			tooLong := strings.Repeat("b", 300-len("@example.com")) + "@example.com"
			tooLongID := insert(tooLong, "")
			exec(t, pool, `INSERT INTO sessions (token, data, expiry, user_id) VALUES ('open', '\x00', now() + interval '1 day', $1)`, open)
			exec(t, pool, `INSERT INTO sessions (token, data, expiry) VALUES ('old', '\x00', now() + interval '1 day')`)
			var events int64
			if withAudit {
				events = queryInt(t, pool, `SELECT count(*) FROM audit_events`)
			}

			m, err := db.NewMigrator(testkit.URL(t, pool), fstest.MapFS{}, db.WithKitMigrations(kit), db.WithOutput(io.Discard))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = m.Close() })
			if err := m.KitUp(ctx); err != nil {
				t.Fatalf("up: %v", err)
			}

			for id, name := range map[int64]string{open: "open@example.com", manager: "manager@example.com", quiet: "quiet@example.com", long: longest, tooLongID: tooLong[:254]} {
				var tenant int64
				var got, role string
				if err := pool.QueryRow(ctx, `SELECT t.id, t.name, m.role FROM tenants AS t JOIN memberships AS m ON m.tenant_id = t.id WHERE t.personal_user_id = $1 AND m.user_id = $1`, id).Scan(&tenant, &got, &role); err != nil {
					t.Fatalf("user %d: %v", id, err)
				}
				if got != name || role != "" {
					t.Errorf("user %d: tenant name %q role %q, want %q and an empty role", id, got, role, name)
				}
				if n := queryInt(t, pool, `SELECT count(*) FROM memberships WHERE user_id = $1`, id); n != 1 {
					t.Errorf("user %d has %d memberships, want 1", id, n)
				}
			}
			if n := queryInt(t, pool, `SELECT count(*) FROM tenants`); n != 5 {
				t.Errorf("tenants = %d, want 5", n)
			}
			if n := queryInt(t, pool, `SELECT count(*) FROM sessions AS s JOIN tenants AS t ON t.id = s.tenant_id WHERE s.token = 'open' AND t.personal_user_id = $1`, open); n != 1 {
				t.Error("the open session did not move into the personal tenant of its user")
			}
			if n := queryInt(t, pool, `SELECT count(*) FROM sessions WHERE token = 'old' AND tenant_id IS NULL`); n != 1 {
				t.Error("the session with no user_id got a tenant")
			}
			if n := queryInt(t, pool, `SELECT count(*) FROM users WHERE operator`); n != 0 {
				t.Errorf("operators after the migration = %d, want 0", n)
			}
			triggers := queryInt(t, pool, `SELECT count(*) FROM pg_trigger WHERE tgrelid = 'memberships'::regclass AND tgname IN ('memberships_audit', 'memberships_audit_truncate')`)
			if withAudit {
				if n := queryInt(t, pool, `SELECT count(*) FROM audit_events`); n != events {
					t.Errorf("audit events after the backfill = %d, want %d", n, events)
				}
				if triggers != 2 {
					t.Errorf("memberships triggers = %d, want 2", triggers)
				}
			} else if triggers != 0 {
				t.Errorf("memberships triggers without audit = %d, want 0", triggers)
			}

			// The Down part copies the roles of personal memberships into users.role.
			exec(t, pool, `UPDATE memberships SET role = 'staff' WHERE user_id = $1`, manager)
			exec(t, pool, `UPDATE memberships SET role = 'manager' WHERE user_id = $1`, quiet)
			role := func(id int64) string {
				t.Helper()
				var r string
				if err := pool.QueryRow(ctx, `SELECT role FROM users WHERE id = $1`, id).Scan(&r); err != nil {
					t.Fatal(err)
				}
				return r
			}
			tables := func() int64 {
				return queryInt(t, pool, `SELECT count(*) FROM pg_class WHERE relname IN ('tenants', 'memberships') AND relkind = 'r'`)
			}
			columns := func() int64 {
				return queryInt(t, pool, `SELECT count(*) FROM information_schema.columns WHERE (table_name, column_name) IN (('users', 'operator'), ('sessions', 'tenant_id'))`)
			}
			refuse := func(setup, undo string, args ...any) {
				t.Helper()
				exec(t, pool, setup, args...)
				err := m.KitDown(ctx)
				if err == nil || !strings.Contains(err.Error(), "Try:") {
					t.Fatalf("down after %q = %v, want an error with a Try line", setup, err)
				}
				if tables() != 2 || columns() != 2 || role(manager) != "manager" || role(quiet) != "" {
					t.Fatalf("a refused down changed the schema or a role: tables %d, columns %d, roles %q %q", tables(), columns(), role(manager), role(quiet))
				}
				exec(t, pool, undo, args...)
			}
			refuse(`INSERT INTO tenants (name) VALUES ('team')`, `DELETE FROM tenants WHERE name = 'team'`)
			refuse(`INSERT INTO memberships (tenant_id, user_id, role) SELECT id, $1, 'staff' FROM tenants WHERE personal_user_id <> $1 LIMIT 1`,
				`DELETE FROM memberships AS m USING tenants AS t WHERE t.id = m.tenant_id AND m.user_id = $1 AND t.personal_user_id <> $1`, open)

			if err := m.KitDown(ctx); err != nil {
				t.Fatalf("down: %v", err)
			}
			if role(manager) != "staff" || role(quiet) != "manager" || role(open) != "" {
				t.Errorf("roles after down = %q %q %q, want staff, manager, and empty", role(manager), role(quiet), role(open))
			}
			if tables() != 0 || columns() != 0 {
				t.Errorf("after down: tables %d, columns %d, want 0 and 0", tables(), columns())
			}
		})
	}
}

func TestSessionTenant(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	roles := f.auth.roles
	cookie := f.register(t, "member@example.com")
	id := f.userID(t, "member@example.com")
	personal, stored := f.personalTenant(t, id)
	if stored != roles.Admin {
		t.Fatalf("membership role after register = %q, want %q", stored, roles.Admin)
	}
	user, ok := f.sessionUser(t, cookie)
	if want := (User{ID: id, Email: "member@example.com", Role: roles.Admin, TenantID: personal}); !ok || user != want {
		t.Fatalf("session user = %+v, want %+v", user, want)
	}
	// users.role and users.operator: only the operator mark counts.
	exec(t, f.pool, `UPDATE users SET role = $2, operator = true WHERE id = $1`, id, roles.Default)
	if user, _ = f.sessionUser(t, cookie); user.Role != roles.Admin || !user.Operator {
		t.Fatalf("session user after users.role and operator = %+v", user)
	}
	// An empty membership role is the admin role in the personal tenant.
	exec(t, f.pool, `UPDATE memberships SET role = '' WHERE user_id = $1`, id)
	if user, _ = f.sessionUser(t, cookie); user.Role != roles.Admin {
		t.Fatalf("empty role in the personal tenant = %q, want %q", user.Role, roles.Admin)
	}
	// An empty membership role is the default role in each other tenant.
	team := queryInt(t, f.pool, `INSERT INTO tenants (name) VALUES ('team') RETURNING id`)
	exec(t, f.pool, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, '')`, team, id)
	exec(t, f.pool, `UPDATE sessions SET tenant_id = $1 WHERE user_id = $2`, team, id)
	if user, _ = f.sessionUser(t, cookie); user.Role != roles.Default || user.TenantID != team {
		t.Fatalf("empty role in another tenant = %+v, want %q in %d", user, roles.Default, team)
	}
	exec(t, f.pool, `UPDATE memberships SET role = 'manager' WHERE tenant_id = $1`, team)
	if user, _ = f.sessionUser(t, cookie); user.Role != "manager" {
		t.Fatalf("membership role = %q, want manager", user.Role)
	}
	// The end of the membership ends the session at the next request.
	exec(t, f.pool, `DELETE FROM memberships WHERE tenant_id = $1`, team)
	if _, ok := f.sessionUser(t, cookie); ok {
		t.Fatal("the session of an ended membership still has a user")
	}
	if n := queryInt(t, f.pool, `SELECT count(*) FROM sessions WHERE user_id = $1`, id); n != 0 {
		t.Fatalf("session rows after the end of the membership = %d, want 0", n)
	}
}

// sqlTracer records the SQL of each query of a pool.
type sqlTracer struct {
	mu  sync.Mutex
	sql []string
}

func (tr *sqlTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.sql = append(tr.sql, data.SQL)
	return ctx
}

func (tr *sqlTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (tr *sqlTracer) take() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	out := tr.sql
	tr.sql = nil
	return out
}

// traced replaces the pool of f.auth with a pool that records each query.
func (f *fixture) traced(t *testing.T) *sqlTracer {
	t.Helper()
	tracer := &sqlTracer{}
	cfg := f.pool.Config()
	cfg.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	f.auth.pool = pool
	return tracer
}

// A session from before kit migration 00007 has no user_id and no tenant_id. It ends,
// and the kit reads no user for it (ADR 0043 sections 2.6 and 4.3).
func TestSessionWithoutUserEnds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cookie := f.register(t, "old@example.com")
	exec(t, f.pool, `UPDATE sessions SET user_id = NULL, tenant_id = NULL`)
	tracer := f.traced(t)
	if rec := f.do(t, request{method: http.MethodGet, path: "/api/private", cookie: cookie}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old session: %d %s", rec.Code, rec.Body)
	}
	for _, sql := range tracer.take() {
		if strings.Contains(sql, "users") && sql != findSessionSQL {
			t.Errorf("the kit read the users table for an old session: %s", sql)
		}
	}
	if n := queryInt(t, f.pool, `SELECT count(*) FROM sessions WHERE octet_length(data) > 0`); n != 0 {
		t.Fatalf("live session rows = %d, want 0", n)
	}
}

func TestCommitKeepsTenant(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	store := sessionStore{a: f.auth}
	ctx := t.Context()
	expiry := time.Now().Add(time.Hour)
	commit := func(values map[string]any) {
		t.Helper()
		data, err := f.auth.sessions.Codec.Encode(expiry, values)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.CommitCtx(ctx, "token", data, expiry); err != nil {
			t.Fatal(err)
		}
	}
	tenant := func() *int64 {
		t.Helper()
		var id *int64
		if err := f.pool.QueryRow(ctx, `SELECT tenant_id FROM sessions WHERE token = 'token'`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	commit(map[string]any{sessionUserKey: int64(1)})
	if got := tenant(); got != nil {
		t.Fatalf("tenant of a new session with no key = %v, want NULL", *got)
	}
	commit(map[string]any{sessionUserKey: int64(1), sessionTenantKey: int64(5)})
	if got := tenant(); got == nil || *got != 5 {
		t.Fatalf("tenant = %v, want 5", got)
	}
	// A session from before kit migration 00012 has no key: the column stays.
	commit(map[string]any{sessionUserKey: int64(1)})
	if got := tenant(); got == nil || *got != 5 {
		t.Fatalf("tenant after a commit with no key = %v, want 5", got)
	}
	commit(map[string]any{sessionUserKey: int64(1), sessionTenantKey: int64(9)})
	if got := tenant(); got == nil || *got != 9 {
		t.Fatalf("tenant = %v, want 9", got)
	}
}

// signUps lists the three paths that insert a user.
var signUps = []struct {
	name   string
	create func(t *testing.T, f *fixture, email string) error
}{
	{"register", func(t *testing.T, f *fixture, email string) error {
		rec := f.do(t, request{method: http.MethodPost, path: "/api/auth/register", body: creds(email, goodPassword)})
		if rec.Code != http.StatusCreated {
			return errors.New(rec.Body.String())
		}
		return nil
	}},
	{"oidc", func(t *testing.T, f *fixture, email string) error {
		_, _, err := f.auth.oidcUser(t.Context(), "test", "subject-"+email, email, true)
		return err
	}},
	{"create user", func(t *testing.T, f *fixture, email string) error {
		_, err := f.auth.CreateUser(t.Context(), email, goodPassword, f.auth.roles.Admin)
		return err
	}},
}

func TestSignUpMakesPersonalTenant(t *testing.T) {
	t.Parallel()
	for _, path := range signUps {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			f := oidcDBFixture(t)
			email := strings.Repeat("c", 254-len("@example.com")) + "@example.com"
			if err := path.create(t, f, email); err != nil {
				t.Fatal(err)
			}
			id := f.userID(t, email)
			var name string
			var personalUser int64
			if err := f.pool.QueryRow(t.Context(), `SELECT name, personal_user_id FROM tenants`).Scan(&name, &personalUser); err != nil {
				t.Fatal(err)
			}
			if name != email || personalUser != id {
				t.Errorf("tenant = %q of user %d, want %q of user %d", name, personalUser, email, id)
			}
			if _, role := f.personalTenant(t, id); role != f.auth.roles.Admin {
				t.Errorf("membership role = %q, want %q", role, f.auth.roles.Admin)
			}
			var mirror string
			if err := f.pool.QueryRow(t.Context(), `SELECT role FROM users WHERE id = $1`, id).Scan(&mirror); err != nil || mirror != "" {
				t.Errorf("users.role = %q (%v), want an empty role", mirror, err)
			}
		})
	}
}

func TestSignUpFailsWithMembership(t *testing.T) {
	t.Parallel()
	for _, path := range signUps {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			f := oidcDBFixture(t)
			exec(t, f.pool, `CREATE FUNCTION refuse_membership() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
			exec(t, f.pool, `CREATE TRIGGER refuse BEFORE INSERT ON memberships FOR EACH ROW EXECUTE FUNCTION refuse_membership()`)
			if err := path.create(t, f, "refused@example.com"); err == nil {
				t.Fatal("the sign-up passed with a failed membership insert")
			}
			if n := queryInt(t, f.pool, `SELECT (SELECT count(*) FROM users) + (SELECT count(*) FROM tenants)`); n != 0 {
				t.Fatalf("users and tenants after the failure = %d, want 0", n)
			}
		})
	}
}

func TestSignUpRegistrationModes(t *testing.T) {
	t.Parallel()
	t.Run("first-user", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, WithRegistration(RegistrationFirstUser))
		f.register(t, "first@example.com")
		id := f.userID(t, "first@example.com")
		if _, role := f.personalTenant(t, id); role != f.auth.roles.Admin {
			t.Fatalf("first account role = %q, want %q", role, f.auth.roles.Admin)
		}
		if n := queryInt(t, f.pool, `SELECT count(*) FROM users WHERE operator`); n != 0 {
			t.Fatal("the first account got the operator mark")
		}
		assertRegistrationClosed(t, f.do(t, request{method: http.MethodPost, path: pathRegister, body: creds("second@example.com", goodPassword)}))
	})
	t.Run("open", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.register(t, "a@example.com")
		f.register(t, "b@example.com")
		a, _ := f.personalTenant(t, f.userID(t, "a@example.com"))
		b, _ := f.personalTenant(t, f.userID(t, "b@example.com"))
		if a == b {
			t.Fatal("two accounts share one tenant")
		}
		if n := queryInt(t, f.pool, `SELECT count(*) FROM memberships`); n != 2 {
			t.Fatalf("memberships = %d, want 2", n)
		}
	})
	t.Run("long email", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		email := strings.Repeat("d", 255-len("@example.com")) + "@example.com"
		if rec := f.do(t, request{method: http.MethodPost, path: pathRegister, body: creds(email, goodPassword)}); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("register with 255 bytes: %d %s", rec.Code, rec.Body)
		}
		if n := queryInt(t, f.pool, `SELECT count(*) FROM tenants`); n != 0 {
			t.Fatalf("tenants = %d, want 0", n)
		}
	})
}

func TestSignInTenant(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	roles := f.auth.roles
	member := func(email string) (int64, int64) {
		t.Helper()
		f.register(t, email)
		id := f.userID(t, email)
		personal, _ := f.personalTenant(t, id)
		return id, personal
	}
	team := queryInt(t, f.pool, `INSERT INTO tenants (name) VALUES ('team') RETURNING id`)

	t.Run("personal tenant first", func(t *testing.T) {
		id, personal := member("both@example.com")
		exec(t, f.pool, `INSERT INTO memberships (tenant_id, user_id, role, created_at) VALUES ($1, $2, $3, now() - interval '1 day')`, team, id, roles.Default)
		user, cookie := f.login(t, "both@example.com")
		if user.TenantID != personal || user.Role != roles.Admin {
			t.Fatalf("login user = %+v, want the personal tenant %d", user, personal)
		}
		if got, _ := f.sessionUser(t, cookie); got != user {
			t.Fatalf("session user = %+v, want %+v", got, user)
		}
	})
	t.Run("oldest membership", func(t *testing.T) {
		id, personal := member("team@example.com")
		other := queryInt(t, f.pool, `INSERT INTO tenants (name) VALUES ('newer') RETURNING id`)
		exec(t, f.pool, `INSERT INTO memberships (tenant_id, user_id, role, created_at) VALUES ($1, $2, 'manager', now() + interval '1 day')`, other, id)
		exec(t, f.pool, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, $3)`, team, id, roles.Default)
		exec(t, f.pool, `DELETE FROM memberships WHERE tenant_id = $1 AND user_id = $2`, personal, id)
		user, cookie := f.login(t, "team@example.com")
		if user.TenantID != team || user.Role != roles.Default {
			t.Fatalf("login user = %+v, want tenant %d with %q", user, team, roles.Default)
		}
		if got, _ := f.sessionUser(t, cookie); got != user {
			t.Fatalf("session user = %+v, want %+v", got, user)
		}
		if n := queryInt(t, f.pool, `SELECT count(*) FROM memberships WHERE tenant_id = $1`, personal); n != 0 {
			t.Fatal("the sign-in added a membership in the personal tenant")
		}
	})
	t.Run("no tenant", func(t *testing.T) {
		id, personal := member("lost@example.com")
		exec(t, f.pool, `DELETE FROM tenants WHERE id = $1`, personal)
		user, _ := f.login(t, "lost@example.com")
		again, role := f.personalTenant(t, id)
		if again == personal || user.TenantID != again || role != roles.Admin || user.Role != roles.Admin {
			t.Fatalf("login user = %+v, new personal tenant %d with %q", user, again, role)
		}
	})
	t.Run("no membership", func(t *testing.T) {
		id, personal := member("alone@example.com")
		exec(t, f.pool, `DELETE FROM memberships WHERE user_id = $1`, id)
		exec(t, f.pool, `UPDATE users SET role = $2 WHERE id = $1`, id, roles.Default)
		user, _ := f.login(t, "alone@example.com")
		again, role := f.personalTenant(t, id)
		if again != personal || user.TenantID != personal || role != roles.Admin {
			t.Fatalf("login user = %+v, personal tenant %d with %q, want %d with %q", user, again, role, personal, roles.Admin)
		}
		if n := queryInt(t, f.pool, `SELECT count(*) FROM users WHERE id = $1 AND role = $2`, id, roles.Default); n != 1 {
			t.Fatal("the new membership wrote users.role")
		}
	})
}

func TestSessionBodyHasTenant(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cookie := f.register(t, "body@example.com")
	rec := f.do(t, request{method: http.MethodGet, path: "/api/session", cookie: cookie})
	var body struct {
		User map[string]json.RawMessage `json:"user"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	personal, _ := f.personalTenant(t, f.userID(t, "body@example.com"))
	if string(body.User["operator"]) != "false" || string(body.User["tenant_id"]) != json.Number(itoa(personal)).String() {
		t.Fatalf("user = %s, want tenant_id %d and operator false", rec.Body, personal)
	}
}

func itoa(n int64) string {
	data, _ := json.Marshal(n)
	return string(data)
}

func TestTenantFrom(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want int64
		ok   bool
	}{
		{"no user", context.Background(), 0, false},
		{"no tenant", WithUser(context.Background(), User{ID: 3}), 0, false},
		{"tenant", WithUser(context.Background(), User{ID: 3, TenantID: 12}), 12, true},
	} {
		if got, ok := TenantFrom(tc.ctx); got != tc.want || ok != tc.ok {
			t.Errorf("%s: TenantFrom = %d, %v, want %d, %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

func TestRequireOperator(t *testing.T) {
	t.Parallel()
	a := &Auth{}
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for _, tc := range []struct {
		name   string
		ctx    func(context.Context) context.Context
		status int
		detail string
	}{
		{"no user", func(ctx context.Context) context.Context { return ctx }, http.StatusUnauthorized, "No user is signed in."},
		{"no mark", func(ctx context.Context) context.Context {
			return WithUser(ctx, User{ID: 1, Role: "manager", TenantID: 2})
		}, http.StatusForbidden,
			"This route needs an operator account. Try: ask an operator of this app."},
		{"operator", func(ctx context.Context) context.Context {
			return WithUser(ctx, User{ID: 1, TenantID: 2, Operator: true})
		}, http.StatusNoContent, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequestWithContext(tc.ctx(t.Context()), http.MethodGet, "/api/admin/x", nil)
			rec := httptest.NewRecorder()
			a.RequireOperator(ok).ServeHTTP(rec, r)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			if tc.detail != "" && problemOf(t, rec).Detail != tc.detail {
				t.Fatalf("detail = %q, want %q", problemOf(t, rec).Detail, tc.detail)
			}
		})
	}
	t.Run("bearer", func(t *testing.T) {
		t.Parallel()
		f := newBearerFixture(t, WithBearer(fakeBearer(func(ctx context.Context, _ string) (context.Context, User, error) {
			return ctx, User{ID: 5, Role: "manager", TenantID: 7, Operator: true}, nil
		})))
		mux := http.NewServeMux()
		mux.Handle("GET /api/admin/x", f.auth.RequireOperator(ok))
		f.handler = f.auth.Middleware()(mux)
		rec := f.do(t, request{method: http.MethodGet, path: "/api/admin/x", headers: map[string]string{"Authorization": "Bearer key"}})
		if rec.Code != http.StatusForbidden || !strings.Contains(problemOf(t, rec).Detail, "Try:") {
			t.Fatalf("bearer: %d %s", rec.Code, rec.Body)
		}
	})
}

func TestRequireRoleReadsMembership(t *testing.T) {
	t.Parallel()
	a := &Auth{roles: DefaultRoles()}
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for _, tc := range []struct {
		name   string
		user   User
		status int
	}{
		{"membership role", User{ID: 1, Role: "manager", TenantID: 2}, http.StatusNoContent},
		{"operator with another role", User{ID: 1, Role: "staff", TenantID: 2, Operator: true}, http.StatusForbidden},
	} {
		r := httptest.NewRequestWithContext(WithUser(t.Context(), tc.user), http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()
		a.RequireRole("manager")(ok).ServeHTTP(rec, r)
		if rec.Code != tc.status {
			t.Errorf("%s: status = %d, want %d", tc.name, rec.Code, tc.status)
		}
	}
}

// The bearer path keeps the role and the tenant of the key, and drops the
// operator mark (ADR 0043 sections 4.1 and 4.15).
func TestBearerTenant(t *testing.T) {
	t.Parallel()
	var got User
	f := newBearerFixture(t, WithBearer(fakeBearer(func(ctx context.Context, _ string) (context.Context, User, error) {
		return ctx, User{ID: 5, Role: "staff", TenantID: 7, Operator: true}, nil
	})))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/x", func(w http.ResponseWriter, r *http.Request) {
		got, _ = UserFrom(r.Context())
		w.WriteHeader(http.StatusNoContent)
	})
	f.handler = f.auth.Middleware()(mux)
	if rec := f.do(t, request{method: http.MethodGet, path: "/api/x", headers: map[string]string{"Authorization": "Bearer key"}}); rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rec.Code)
	}
	if want := (User{ID: 5, Role: "staff", TenantID: 7}); got != want {
		t.Fatalf("user = %+v, want %+v", got, want)
	}
}

func TestRolesRank(t *testing.T) {
	t.Parallel()
	roles := Roles{Names: []string{"staff", "owner", "manager", "viewer"}, Admin: "owner", Default: "viewer"}
	for _, tc := range []struct {
		role string
		want int
	}{
		{"owner", 0}, {"staff", 1}, {"manager", 2}, {"viewer", 3}, {"unknown", -1}, {"", -1},
	} {
		if got := roles.Rank(tc.role); got != tc.want {
			t.Errorf("Rank(%q) = %d, want %d", tc.role, got, tc.want)
		}
	}
	for _, tc := range []struct {
		role, limit string
		want        bool
	}{
		{"owner", "owner", true},
		{"staff", "owner", true},
		{"viewer", "owner", true},
		{"owner", "staff", false},
		{"staff", "staff", true},
		{"manager", "staff", true},
		{"staff", "manager", false},
		{"viewer", "viewer", true},
		{"unknown", "owner", false},
		{"", "owner", false},
		{"staff", "unknown", false},
		{"staff", "", false},
	} {
		if got := roles.AtMost(tc.role, tc.limit); got != tc.want {
			t.Errorf("AtMost(%q, %q) = %v, want %v", tc.role, tc.limit, got, tc.want)
		}
	}
}

// No write of a membership role writes users.role. The column keeps an empty
// role (ADR 0043 section 4.14).
func TestRoleMirror(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	roles := f.auth.roles
	ctx := t.Context()
	mirror := func(email string) (string, string) {
		t.Helper()
		id := f.userID(t, email)
		_, member := f.personalTenant(t, id)
		var stored string
		if err := f.pool.QueryRow(ctx, `SELECT role FROM users WHERE id = $1`, id).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		return member, stored
	}
	user, err := f.auth.CreateUser(ctx, "made@example.com", goodPassword, roles.Default)
	if err != nil {
		t.Fatal(err)
	}
	if personal, _ := f.personalTenant(t, user.ID); user.TenantID != personal || user.Role != roles.Default {
		t.Fatalf("CreateUser = %+v, want tenant %d", user, personal)
	}
	if member, stored := mirror("made@example.com"); member != roles.Default || stored != "" {
		t.Fatalf("after CreateUser: membership %q, users.role %q, want an empty users.role", member, stored)
	}
	if err := f.auth.SetRole(ctx, "made@example.com", roles.Admin); err != nil {
		t.Fatal(err)
	}
	if member, stored := mirror("made@example.com"); member != roles.Admin || stored != "" {
		t.Fatalf("after SetRole: membership %q, users.role %q, want an empty users.role", member, stored)
	}
	// BackfillRoles resolves an empty role: the admin role in a personal tenant,
	// the default role in each other tenant.
	exec(t, f.pool, `UPDATE memberships SET role = ''`)
	team := queryInt(t, f.pool, `INSERT INTO tenants (name) VALUES ('team') RETURNING id`)
	exec(t, f.pool, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, '')`, team, user.ID)
	n, err := f.auth.BackfillRoles(ctx)
	if err != nil || n != 2 {
		t.Fatalf("BackfillRoles = %d, %v, want 2", n, err)
	}
	if member, stored := mirror("made@example.com"); member != roles.Admin || stored != "" {
		t.Fatalf("after BackfillRoles: membership %q, users.role %q, want an empty users.role", member, stored)
	}
	var teamRole string
	if err := f.pool.QueryRow(ctx, `SELECT role FROM memberships WHERE tenant_id = $1`, team).Scan(&teamRole); err != nil || teamRole != roles.Default {
		t.Fatalf("team role after BackfillRoles = %q (%v), want %q", teamRole, err, roles.Default)
	}
	if n, err := f.auth.BackfillRoles(ctx); err != nil || n != 0 {
		t.Fatalf("second BackfillRoles = %d, %v", n, err)
	}
	// SetRole needs one membership.
	if err := f.auth.SetRole(ctx, "made@example.com", roles.Default); !errors.Is(err, ErrManyMemberships) || !strings.Contains(err.Error(), "\nTry:") {
		t.Fatalf("SetRole with two memberships = %v, want ErrManyMemberships", err)
	}
	// ListUsers gives the first membership in the order of the sign-in.
	users, err := f.auth.ListUsers(ctx)
	if personal, _ := f.personalTenant(t, user.ID); err != nil || len(users) != 1 || users[0].TenantID != personal || users[0].Role != roles.Admin {
		t.Fatalf("ListUsers = %+v, %v", users, err)
	}
}

// ErrLastAdmin counts the administrators of one tenant (ADR 0043 section 4.12).
func TestLastAdminOfTenant(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	roles := f.auth.roles
	ctx := t.Context()
	team := queryInt(t, f.pool, `INSERT INTO tenants (name) VALUES ('team') RETURNING id`)
	for _, m := range []struct{ email, role string }{{"boss@example.com", roles.Admin}, {"crew@example.com", roles.Default}} {
		user, err := f.auth.CreateUser(ctx, m.email, goodPassword, roles.Admin)
		if err != nil {
			t.Fatal(err)
		}
		// The two accounts are members of the team only.
		exec(t, f.pool, `DELETE FROM memberships WHERE user_id = $1`, user.ID)
		exec(t, f.pool, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, $3)`, team, user.ID, m.role)
	}
	if err := f.auth.SetRole(ctx, "boss@example.com", roles.Default); !errors.Is(err, ErrLastAdmin) || !strings.Contains(err.Error(), "\nTry:") {
		t.Fatalf("demote the last admin of the team = %v, want ErrLastAdmin", err)
	}
	if err := f.auth.SetRole(ctx, "crew@example.com", roles.Admin); err != nil {
		t.Fatal(err)
	}
	if err := f.auth.SetRole(ctx, "boss@example.com", roles.Default); err != nil {
		t.Fatalf("demote one of two admins of the team: %v", err)
	}
	// No membership change writes users.role.
	var stored string
	if err := f.pool.QueryRow(ctx, `SELECT role FROM users WHERE email = 'boss@example.com'`).Scan(&stored); err != nil || stored != "" {
		t.Fatalf("users.role of a team member = %q (%v), want an empty role", stored, err)
	}
	// A personal tenant with one member keeps its admin.
	if _, err := f.auth.CreateUser(ctx, "solo@example.com", goodPassword, roles.Admin); err != nil {
		t.Fatal(err)
	}
	if err := f.auth.SetRole(ctx, "solo@example.com", roles.Default); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("demote the one member of a personal tenant = %v, want ErrLastAdmin", err)
	}
}
