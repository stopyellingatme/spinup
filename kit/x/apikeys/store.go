package apikeys

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"

	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth"
)

var (
	// ErrUnknownPlan means the requested plan has no declaration.
	ErrUnknownPlan = &storeError{message: "apikeys: the plan is not declared.\nTry: use a declared plan."}
	// ErrKeyNotFound means the key is missing, revoked, or in another tenant, or
	// the caller cannot revoke it.
	ErrKeyNotFound = &storeError{message: "apikeys: the key was not found.\nTry: list the active keys and use their ID."}
	// ErrUserNotFound means no user has the requested ID or email.
	ErrUserNotFound = &storeError{message: "apikeys: the user was not found.\nTry: run user list and use an existing account."}
	// ErrTenantNotFound means no tenant has the requested ID.
	ErrTenantNotFound = &storeError{message: "apikeys: the tenant was not found.\nTry: run user list and use the ID of an existing tenant."}
	// ErrNotMember means the maker of a new key is not a member of the tenant of the key.
	ErrNotMember = &storeError{message: "apikeys: the user is not a member of the tenant.\nTry: make the key in a tenant where the user is a member."}
	// ErrUnknownRole means the role of a new key is not a declared role.
	ErrUnknownRole = &storeError{message: "apikeys: the role of the key is not declared.\nTry: use a role of [auth] roles in spinup.toml."}
	// ErrRoleTooHigh means the role of a new key is higher than the role of its maker.
	ErrRoleTooHigh = &storeError{message: "apikeys: the role of the key is higher than the role of its maker.\nTry: pick the role of the maker or a lower one."}
	// ErrTooManyKeys means the tenant already has MaxKeys active keys.
	ErrTooManyKeys = &storeError{message: "apikeys: the tenant has the maximum number of keys.\nTry: revoke a key first."}
	// ErrInvalidKey means the key name, scope, or expiry is invalid.
	ErrInvalidKey = &storeError{message: "apikeys: the key input is invalid.\nTry: correct the key name, scope, or expiry."}
)

// sentinels are the errors that storeFailure keeps as they are.
var sentinels = []error{ErrUnknownPlan, ErrKeyNotFound, ErrUserNotFound, ErrTenantNotFound, ErrNotMember, ErrUnknownRole, ErrRoleTooHigh, ErrTooManyKeys, ErrInvalidKey}

type storeError struct {
	message string
	cause   error
}

func (e *storeError) Error() string { return e.message }
func (e *storeError) Unwrap() error { return e.cause }
func storeFailure(action string, err error) error {
	for _, sentinel := range sentinels {
		if errors.Is(err, sentinel) {
			return err
		}
	}
	return &storeError{cause: err, message: fmt.Sprintf("apikeys: cannot %s: %v\nTry: check the database connection and run spinup db migrate up, then retry.", action, err)}
}

// Store manages keys, plans, quotas, and pending usage. It is safe for concurrent use.
type Store struct {
	pool         *pgxpool.Pool
	cfg          Config
	logger       *slog.Logger
	now          func() time.Time
	rpcPath      string
	sessionOnly  []string
	counter      metric.Int64Counter
	mu           sync.Mutex
	warned       map[string]bool
	lastErr      error
	started      bool
	closed       bool
	closeFlushed bool
	cancel       context.CancelFunc
	done         chan struct{}
	closeMu      sync.Mutex
	flushMu      sync.Mutex
	quotaMu      sync.Mutex
	minute       map[int64]int64
	days         map[tenantDay]*dayUsage
	pending      map[keyDay]int64
	roles        auth.Roles
}

var _ auth.Bearer = (*Store)(nil)

type storeOptions struct {
	logger *slog.Logger
	now    func() time.Time
	rpc    string
	only   []string
	roles  *auth.Roles
}

// StoreOption configures NewStore.
type StoreOption func(*storeOptions)

// WithLogger selects the store logger. The default is slog.Default().
func WithLogger(l *slog.Logger) StoreOption { return func(o *storeOptions) { o.logger = l } }

// WithClock selects the clock used for expiry and quota calculations.
func WithClock(now func() time.Time) StoreOption { return func(o *storeOptions) { o.now = now } }

// WithRoles selects the declared roles. The store needs them for the role of a
// new key and for an empty role. [Store.Routes] sets the roles of its
// auth.Auth. Without both, the store uses auth.DefaultRoles.
func WithRoles(r auth.Roles) StoreOption {
	r.Names = slices.Clone(r.Names)
	return func(o *storeOptions) { o.roles = &r }
}

// WithRPCPath lets a read key send POST to path (an exact match). The handler
// at path must enforce the read scope itself. The quotas still apply.
func WithRPCPath(path string) StoreOption { return func(o *storeOptions) { o.rpc = path } }

// WithSessionOnly blocks every request with an API key whose path starts with
// one of the prefixes. The answer is 403. Several calls add prefixes. An empty
// prefix is ignored.
func WithSessionOnly(prefixes ...string) StoreOption {
	return func(o *storeOptions) {
		for _, p := range prefixes {
			if p != "" {
				o.only = append(o.only, p)
			}
		}
	}
}

// NewStore validates cfg without accessing the database or starting a loop.
func NewStore(pool *pgxpool.Pool, cfg Config, opts ...StoreOption) (*Store, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if pool == nil {
		return nil, &storeError{message: "apikeys: cannot create the store without a database pool.\nTry: pass the application database pool."}
	}
	o := storeOptions{logger: slog.Default(), now: time.Now}
	for _, opt := range opts {
		opt(&o)
	}
	if o.logger == nil {
		o.logger = slog.Default()
	}
	if o.now == nil {
		o.now = time.Now
	}
	cfg.Plans = maps.Clone(cfg.Plans)
	roles := auth.DefaultRoles()
	if o.roles != nil {
		roles = *o.roles
		roles.Names = slices.Clone(roles.Names)
	}
	s := &Store{pool: pool, cfg: cfg, logger: o.logger, now: o.now, rpcPath: o.rpc, sessionOnly: slices.Clone(o.only), roles: roles, warned: map[string]bool{}, minute: map[int64]int64{}, days: map[tenantDay]*dayUsage{}, pending: map[keyDay]int64{}, lastErr: &storeError{message: "apikeys: usage has not been flushed.\nTry: start the store and check the database connection."}}
	s.initCounter()
	return s, nil
}

// setRoles replaces the declared roles.
func (s *Store) setRoles(r auth.Roles) {
	r.Names = slices.Clone(r.Names)
	s.mu.Lock()
	s.roles = r
	s.mu.Unlock()
}

// roleSet returns the declared roles.
func (s *Store) roleSet() auth.Roles {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.roles
	r.Names = slices.Clone(r.Names)
	return r
}

// memberRole resolves a stored membership role by the rule of ADR 0043 section
// 2.3: an empty role is the admin role in the personal tenant of the user, and
// the default role in each other tenant.
func memberRole(roles auth.Roles, role string, personal bool) string {
	switch {
	case role != "":
		return role
	case personal:
		return roles.Admin
	default:
		return roles.Default
	}
}

func (s *Store) resolvePlan(ctx context.Context, name string) (string, Plan) {
	if p, ok := s.cfg.Plans[name]; ok {
		return name, p
	}
	if name != "" {
		s.mu.Lock()
		first := !s.warned[name]
		s.warned[name] = true
		s.mu.Unlock()
		if first {
			s.logger.WarnContext(ctx, "apikeys: a stored plan has no declaration. Try: declare the plan or assign a declared plan.", "plan", name)
		}
	}
	return s.cfg.DefaultPlan, s.cfg.Plans[s.cfg.DefaultPlan]
}

// keyColumns are the columns of a key with the email of its maker. The query
// names the key table k and the user table u.
const keyColumns = `k.id, k.user_id, k.tenant_id, k.role, u.email, k.name, k.scope, k.display, k.created_at, k.last_used_at, k.expires_at, k.revoked_at`

func scanKey(row pgx.Row) (k Key, err error) {
	err = row.Scan(&k.ID, &k.UserID, &k.TenantID, &k.Role, &k.MakerEmail, &k.Name, &k.Scope, &k.Display, &k.CreatedAt, &k.LastUsedAt, &k.ExpiresAt, &k.RevokedAt)
	return k, err
}

// AuthenticateBearer reads the key and the plan of its tenant in one query,
// without a token cache. It reads no row of users and no row of memberships: the
// key is the principal (ADR 0043 section 9.4). The user has the ID of the maker,
// the role of the key, and the tenant of the key. Email is empty. An empty key
// role reads as the default role.
func (s *Store) AuthenticateBearer(ctx context.Context, token string) (context.Context, auth.User, error) {
	if !wellFormedToken(token) {
		return ctx, auth.User{}, auth.ErrBearerInvalid
	}
	hash := sha256.Sum256([]byte(token))
	var k Key
	var name string
	err := s.pool.QueryRow(ctx, `SELECT k.id,k.user_id,k.tenant_id,k.role,k.name,k.scope,k.display,k.created_at,k.last_used_at,k.expires_at,k.revoked_at,COALESCE(p.plan,'')
 FROM api_keys k LEFT JOIN api_key_plans p ON p.tenant_id=k.tenant_id
 WHERE k.token_hash=$1 AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at>$2)`, hash[:], s.now()).Scan(&k.ID, &k.UserID, &k.TenantID, &k.Role, &k.Name, &k.Scope, &k.Display, &k.CreatedAt, &k.LastUsedAt, &k.ExpiresAt, &k.RevokedAt, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return ctx, auth.User{}, auth.ErrBearerInvalid
	}
	if err != nil {
		return ctx, auth.User{}, storeFailure("authenticate the key", err)
	}
	if k.Role == "" {
		k.Role = s.roleSet().Default
	}
	name, plan := s.resolvePlan(ctx, name)
	u := auth.User{ID: k.UserID, Role: k.Role, TenantID: k.TenantID}
	return context.WithValue(ctx, requestKey{}, Request{Key: k, PlanName: name, Plan: plan}), u, nil
}

// Create stores a new key of the maker userID and returns its token once. The
// key is in the tenant in.TenantID, or in the personal tenant of the maker when
// in.TenantID is zero. The maker must be a member of the tenant. With no
// in.Role, the key gets the membership role of the maker. Otherwise the role
// must be declared and not higher than that role (ADR 0043 section 9.3). The
// role of a key never changes. The lock on the tenant row serializes the key
// limit of the tenant.
func (s *Store) Create(ctx context.Context, userID int64, in CreateInput) (Key, string, error) {
	if err := validateCreate(in); err != nil {
		return Key{}, "", err
	}
	token, hash, display, err := newToken(s.cfg.Prefix)
	if err != nil {
		return Key{}, "", err
	}
	roles := s.roleSet()
	var k Key
	err = audit.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1)`, userID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrUserNotFound
		}
		tenantID := in.TenantID
		var err error
		if tenantID == 0 {
			if tenantID, err = ensurePersonalTenant(ctx, tx, userID); err != nil {
				return err
			}
		}
		err = tx.QueryRow(ctx, `SELECT id FROM tenants WHERE id=$1 FOR UPDATE`, tenantID).Scan(&tenantID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTenantNotFound
		}
		if err != nil {
			return err
		}
		var stored string
		var personal bool
		err = tx.QueryRow(ctx, `SELECT m.role, t.personal_user_id IS NOT DISTINCT FROM m.user_id FROM memberships m JOIN tenants t ON t.id=m.tenant_id WHERE m.tenant_id=$1 AND m.user_id=$2`, tenantID, userID).Scan(&stored, &personal)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotMember
		}
		if err != nil {
			return err
		}
		role := memberRole(roles, stored, personal)
		if in.Role != "" {
			if !roles.Valid(in.Role) {
				return ErrUnknownRole
			}
			if !roles.AtMost(in.Role, role) {
				return ErrRoleTooHigh
			}
			role = in.Role
		}
		var count int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM api_keys WHERE tenant_id=$1 AND revoked_at IS NULL`, tenantID).Scan(&count); err != nil {
			return err
		}
		if count >= s.cfg.MaxKeys {
			return ErrTooManyKeys
		}
		var expires *time.Time
		if in.ExpiresIn > 0 {
			t := s.now().Add(in.ExpiresIn)
			expires = &t
		}
		k, err = scanKey(tx.QueryRow(ctx, `WITH k AS (INSERT INTO api_keys(user_id,tenant_id,role,name,scope,token_hash,display,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING *)
 SELECT `+keyColumns+` FROM k JOIN users u ON u.id=k.user_id`, userID, tenantID, role, in.Name, in.Scope, hash[:], display, expires))
		return err
	})
	if err != nil {
		return Key{}, "", storeFailure("create the key", err)
	}
	return k, token, nil
}

// List returns the keys of the tenant that are not revoked, ordered by ID. A
// makerID of zero lists each key of the tenant. Otherwise it lists only the
// keys of that maker.
func (s *Store) List(ctx context.Context, tenantID, makerID int64) ([]Key, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+keyColumns+` FROM api_keys k JOIN users u ON u.id=k.user_id
 WHERE k.tenant_id=$1 AND ($2::bigint=0 OR k.user_id=$2) AND k.revoked_at IS NULL ORDER BY k.id`, tenantID, makerID)
	if err != nil {
		return nil, storeFailure("list the keys", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Key, error) { return scanKey(row) })
	if err != nil {
		return nil, storeFailure("list the keys", err)
	}
	def := s.roleSet().Default
	for i := range out {
		out[i].Role = cmp.Or(out[i].Role, def)
	}
	return out, nil
}

// Revoke marks a key revoked. A tenantID of zero permits a key of any tenant,
// and a makerID of zero permits a key of any maker. A key outside these limits
// gives ErrKeyNotFound.
func (s *Store) Revoke(ctx context.Context, tenantID, makerID, keyID int64) error {
	err := audit.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE api_keys SET revoked_at=$4 WHERE id=$1 AND ($2::bigint=0 OR tenant_id=$2) AND ($3::bigint=0 OR user_id=$3) AND revoked_at IS NULL`, keyID, tenantID, makerID, s.now())
		if err == nil && tag.RowsAffected() == 0 {
			return ErrKeyNotFound
		}
		return err
	})
	if err != nil {
		return storeFailure("revoke the key", err)
	}
	return nil
}

// PlanOfTenant returns the effective plan of an existing tenant.
func (s *Store) PlanOfTenant(ctx context.Context, tenantID int64) (string, Plan, error) {
	var name string
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(p.plan,'') FROM tenants t LEFT JOIN api_key_plans p ON p.tenant_id=t.id WHERE t.id=$1`, tenantID).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", Plan{}, ErrTenantNotFound
	}
	if err != nil {
		return "", Plan{}, storeFailure("read the plan", err)
	}
	name, p := s.resolvePlan(ctx, name)
	return name, p, nil
}

// PlanOf returns the effective plan of the personal tenant of an existing user.
// It stays until kit/x/billing reads the plan of a tenant (ADR 0043 section 9.6).
func (s *Store) PlanOf(ctx context.Context, userID int64) (string, Plan, error) {
	var tenantID *int64
	err := s.pool.QueryRow(ctx, `SELECT t.id FROM users u LEFT JOIN tenants t ON t.personal_user_id=u.id WHERE u.id=$1`, userID).Scan(&tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", Plan{}, ErrUserNotFound
	}
	if err != nil {
		return "", Plan{}, storeFailure("read the plan", err)
	}
	if tenantID == nil {
		// A user with no personal tenant has no plan row.
		name, p := s.resolvePlan(ctx, "")
		return name, p, nil
	}
	return s.PlanOfTenant(ctx, *tenantID)
}

// ensurePersonalTenant returns the personal tenant of an existing user. A user
// row that a test or an old tool inserted can have no personal tenant. Then it
// makes the tenant and the membership with the role of users.role, as kit auth
// does at sign-up (ADR 0043 section 4.6). It stays with the user wrappers, and
// M1f removes it. A concurrent call of the same user is safe.
func ensurePersonalTenant(ctx context.Context, tx pgx.Tx, userID int64) (int64, error) {
	var tenantID int64
	err := tx.QueryRow(ctx, `SELECT id FROM tenants WHERE personal_user_id=$1`, userID).Scan(&tenantID)
	if err == nil || !errors.Is(err, pgx.ErrNoRows) {
		return tenantID, err
	}
	var email, role string
	err = tx.QueryRow(ctx, `SELECT email, role FROM users WHERE id=$1`, userID).Scan(&email, &role)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrUserNotFound
	}
	if err != nil {
		return 0, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO tenants(name, personal_user_id) VALUES(left($2, 254), $1) ON CONFLICT (personal_user_id) DO NOTHING RETURNING id`, userID, email).Scan(&tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		// A concurrent call committed the row. A new statement sees it.
		err = tx.QueryRow(ctx, `SELECT id FROM tenants WHERE personal_user_id=$1`, userID).Scan(&tenantID)
	}
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO memberships(tenant_id, user_id, role) VALUES($1, $2, $3) ON CONFLICT (tenant_id, user_id) DO NOTHING`, tenantID, userID, role)
	return tenantID, err
}

func (s *Store) unknownPlan(plan string) error {
	return &storeError{cause: ErrUnknownPlan, message: fmt.Sprintf("apikeys: the plan %q is not declared.\nTry: use one of %s.", plan, strings.Join(s.cfg.PlanNames(), ", "))}
}

// SetPlan assigns a declared plan to the tenant, in its own transaction.
func (s *Store) SetPlan(ctx context.Context, tenantID int64, plan string) error {
	if _, ok := s.cfg.Plans[plan]; !ok {
		return s.unknownPlan(plan)
	}
	err := audit.InTx(ctx, s.pool, func(tx pgx.Tx) error { return s.SetPlanForTenant(ctx, tx, tenantID, plan) })
	if err != nil {
		return storeFailure("assign the plan", err)
	}
	return nil
}

// SetPlanForTenant assigns a declared plan to the tenant with the ID, in the
// transaction tx. The caller owns the transaction and the audit actor.
func (s *Store) SetPlanForTenant(ctx context.Context, tx pgx.Tx, tenantID int64, plan string) error {
	if _, ok := s.cfg.Plans[plan]; !ok {
		return s.unknownPlan(plan)
	}
	tag, err := tx.Exec(ctx, `INSERT INTO api_key_plans(tenant_id,plan) SELECT id,$2 FROM tenants WHERE id=$1 ON CONFLICT(tenant_id) DO UPDATE SET plan=excluded.plan,updated_at=now()`, tenantID, plan)
	if err != nil {
		return storeFailure("assign the plan", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrTenantNotFound
	}
	return nil
}

// SetPlanForUser assigns a declared plan to the personal tenant of the user
// with the ID, in the transaction tx. The caller owns the transaction and the
// audit actor. It stays until kit/x/billing sets the plan of a tenant (ADR 0043
// section 9.6).
func (s *Store) SetPlanForUser(ctx context.Context, tx pgx.Tx, userID int64, plan string) error {
	if _, ok := s.cfg.Plans[plan]; !ok {
		return s.unknownPlan(plan)
	}
	tenantID, err := ensurePersonalTenant(ctx, tx, userID)
	if err != nil {
		return storeFailure("assign the plan", err)
	}
	return s.SetPlanForTenant(ctx, tx, tenantID, plan)
}

// DefaultPlan returns the name of the plan of a tenant with no plan row.
func (s *Store) DefaultPlan() string { return s.cfg.DefaultPlan }

// Usage returns stored counts of the keys of the tenant for the most recent
// days, including today, ordered by day and key.
func (s *Store) Usage(ctx context.Context, tenantID int64, days int) ([]UsageDay, error) {
	if days < 1 {
		return nil, &storeError{message: "apikeys: cannot read usage for fewer than one day.\nTry: use a positive number of days."}
	}
	cutoff := utcDay(s.now()).AddDate(0, 0, -(days - 1))
	rows, err := s.pool.Query(ctx, `SELECT g.key_id,to_char(g.day,'YYYY-MM-DD'),g.count FROM api_key_usage g JOIN api_keys k ON k.id=g.key_id WHERE k.tenant_id=$1 AND g.day >= $2::date AND g.day <= $3::date ORDER BY g.day,g.key_id`, tenantID, cutoff, utcDay(s.now()))
	if err != nil {
		return nil, storeFailure("read the usage", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[UsageDay])
	if err != nil {
		return nil, storeFailure("read the usage", err)
	}
	return out, nil
}

// Accounts returns one account for each tenant, ordered by name and ID.
func (s *Store) Accounts(ctx context.Context) ([]Account, error) {
	return s.accounts(ctx, 0)
}

// account returns the account of the tenant.
func (s *Store) account(ctx context.Context, tenantID int64) (Account, error) {
	list, err := s.accounts(ctx, tenantID)
	if err != nil {
		return Account{}, err
	}
	if len(list) == 0 {
		return Account{}, ErrTenantNotFound
	}
	return list[0], nil
}

// accounts returns the accounts of each tenant, or of the one tenant only.
func (s *Store) accounts(ctx context.Context, only int64) ([]Account, error) {
	rows, err := s.pool.Query(ctx, `SELECT t.id,t.name,COALESCE(p.plan,''),COALESCE((SELECT sum(g.count) FROM api_key_usage g JOIN api_keys k ON k.id=g.key_id WHERE k.tenant_id=t.id AND g.day=$1::date),0)::bigint
 FROM tenants t LEFT JOIN api_key_plans p ON p.tenant_id=t.id WHERE $2::bigint=0 OR t.id=$2 ORDER BY t.name,t.id`, utcDay(s.now()), only)
	if err != nil {
		return nil, storeFailure("list the accounts", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Account, error) {
		var a Account
		err := row.Scan(&a.TenantID, &a.Name, &a.Plan, &a.Today)
		return a, err
	})
	if err != nil {
		return nil, storeFailure("list the accounts", err)
	}
	ids := make([]int64, 0, len(out))
	indexes := make(map[int64]int, len(out))
	for i := range out {
		a := &out[i]
		a.Plan, _ = s.resolvePlan(ctx, a.Plan)
		a.Keys = []Key{}
		ids = append(ids, a.TenantID)
		indexes[a.TenantID] = i
	}
	keys, err := s.pool.Query(ctx, `SELECT `+keyColumns+` FROM api_keys k JOIN users u ON u.id=k.user_id WHERE k.tenant_id=ANY($1::bigint[]) AND k.revoked_at IS NULL ORDER BY k.id`, ids)
	if err != nil {
		return nil, storeFailure("list the account keys", err)
	}
	defer keys.Close()
	def := s.roleSet().Default
	for keys.Next() {
		k, err := scanKey(keys)
		// An empty key role reads as the default role (ADR 0043 section 9.2).
		k.Role = cmp.Or(k.Role, def)
		if err != nil {
			return nil, storeFailure("read an account key", err)
		}
		i := indexes[k.TenantID]
		out[i].Keys = append(out[i].Keys, k)
	}
	if err := keys.Err(); err != nil {
		return nil, storeFailure("list the account keys", err)
	}
	return out, nil
}

// Prune deletes usage before the cutoff day and keys revoked before the cutoff time.
func (s *Store) Prune(ctx context.Context, olderThan time.Duration) (int64, error) {
	if olderThan <= 0 {
		return 0, &storeError{message: "apikeys: cannot prune with a nonpositive retention period.\nTry: use a positive retention period."}
	}
	cutoff := s.now().Add(-olderThan)
	var count int64
	err := audit.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM api_key_usage WHERE day<$1::date`, utcDay(cutoff))
		if err != nil {
			return err
		}
		count = tag.RowsAffected()
		tag, err = tx.Exec(ctx, `DELETE FROM api_keys WHERE revoked_at<$1`, cutoff)
		count += tag.RowsAffected()
		return err
	})
	if err != nil {
		return 0, storeFailure("prune the keys and usage", err)
	}
	return count, nil
}
