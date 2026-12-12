package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/apikeys"
)

type itemsIn struct{}
type itemsOut struct {
	TenantID int64    `json:"tenant_id"`
	Names    []string `json:"names"`
}

// TestToolTenantIsolation checks ADR 0043 sections 9.7 and 9.8 with the real key
// middleware: a key of tenant A reads no row of tenant B through a tool, and the
// role filter reads the role of the key.
func TestToolTenantIsolation(t *testing.T) {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL is empty")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	conn, err := pgx.Connect(ctx, url)
	cancel()
	if err != nil {
		t.Skipf("PostgreSQL is unavailable: %v", err)
	}
	_ = conn.Close(context.Background())
	t.Setenv("AUTH_RATE_LIMIT", "off")
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth", "apikeys")))
	f := authtest.TwoTenants(t, pool, auth.DefaultRoles())
	if _, err := pool.Exec(t.Context(), `CREATE TABLE items (id bigserial PRIMARY KEY, tenant_id bigint NOT NULL REFERENCES tenants(id), name text NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO items (tenant_id, name) VALUES ($1, 'a1'), ($1, 'a2'), ($2, 'b1')`, f.TenantA, f.TenantB); err != nil {
		t.Fatal(err)
	}
	keys, err := apikeys.NewStore(pool, apikeys.Config{Prefix: "key", DefaultPlan: "free", MaxKeys: 10, Plans: map[string]apikeys.Plan{"free": {PerMinute: 60, PerDay: 1000}}}, apikeys.WithRPCPath(Path))
	if err != nil {
		t.Fatal(err)
	}
	a, err := auth.New(pool, auth.WithSecureCookie(false), auth.WithBearer(keys))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })

	s := newServer(t, Config{})
	// The tool reads the tenant as a generated handler does (ADR 0043 section 5.10).
	Tool(s, ToolDef{Name: "list_items", Description: "List items", ReadOnly: true}, func(ctx context.Context, _ itemsIn) (itemsOut, error) {
		u, ok := auth.UserFrom(ctx)
		if !ok || u.TenantID == 0 {
			return itemsOut{}, ToolError("The request has no tenant. Try: use a key of a tenant.")
		}
		rows, err := pool.Query(ctx, `SELECT name FROM items WHERE tenant_id = $1 ORDER BY name`, u.TenantID)
		if err != nil {
			return itemsOut{}, err
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		return itemsOut{TenantID: u.TenantID, Names: names}, err
	})
	Tool(s, ToolDef{Name: "admin_items", Description: "Admin items", ReadOnly: true, Roles: []string{"manager"}}, func(context.Context, itemsIn) (itemsOut, error) {
		return itemsOut{}, nil
	})
	mux := http.NewServeMux()
	s.Routes("https://app.example")(mux)
	h := httpx.Chain(mux, a.Middleware(), keys.Middleware())
	call := func(token, method, params string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, Path, strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"`+method+`","params":`+params+`}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		r.Header.Set("MCP-Protocol-Version", "2025-11-25")
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	items := func(token string) itemsOut {
		t.Helper()
		w := call(token, "tools/call", `{"name":"list_items","arguments":{}}`)
		var body struct{ Result *sdkmcp.CallToolResult }
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 200 || body.Result == nil || body.Result.IsError {
			t.Fatalf("list_items: %d %s", w.Code, w.Body)
		}
		raw, _ := json.Marshal(body.Result.StructuredContent)
		var out itemsOut
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	tools := func(token string) []string {
		t.Helper()
		w := call(token, "tools/list", `{}`)
		var body struct{ Result sdkmcp.ListToolsResult }
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range body.Result.Tools {
			names = append(names, tool.Name)
		}
		return names
	}
	newKey := func(u auth.User, role string) string {
		t.Helper()
		_, token, err := keys.Create(t.Context(), u.ID, apikeys.CreateInput{TenantID: u.TenantID, Role: role, Name: "mcp", Scope: apikeys.ScopeRead})
		if err != nil {
			t.Fatal(err)
		}
		return token
	}

	keyA, keyB := newKey(f.MemberA, ""), newKey(f.AdminB, "")
	if got := items(keyA); got.TenantID != f.TenantA || !slices.Equal(got.Names, []string{"a1", "a2"}) {
		t.Fatalf("items of tenant A = %+v", got)
	}
	if got := items(keyB); got.TenantID != f.TenantB || !slices.Equal(got.Names, []string{"b1"}) {
		t.Fatalf("items of tenant B = %+v", got)
	}

	// The role filter reads the role of the key, not the role of its maker.
	if got := tools(keyA); !slices.Equal(got, []string{"list_items"}) {
		t.Fatalf("tools of a staff key = %v", got)
	}
	if got := tools(newKey(f.AdminA, "")); !slices.Equal(got, []string{"admin_items", "list_items"}) {
		t.Fatalf("tools of a manager key = %v", got)
	}
	if got := tools(newKey(f.AdminA, "staff")); !slices.Equal(got, []string{"list_items"}) {
		t.Fatalf("tools of a staff key of the admin = %v", got)
	}
}
