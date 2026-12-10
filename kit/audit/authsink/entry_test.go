package authsink_test

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/audit/authsink"
	"github.com/stopyellingatme/spinup/kit/auth"
)

func TestEntryActorAndEvents(t *testing.T) {
	t.Setenv("AUTH_RATE_LIMIT", "off")
	app := newApp(t, true)
	user := auth.User{ID: 4, Email: "operator@example.com", Role: "manager", TenantID: 8}
	entry := auth.Entry{ID: 9, TenantID: 8, OperatorID: 4, ExpiresAt: time.Now().Add(time.Hour)}
	ctx := auth.ContextWithEntry(context.Background(), entry)
	ctx = authsink.ActorContext(ctx, user)
	want := audit.Actor{Kind: "user", ID: 4, Email: user.Email, Role: "operator", Source: "api", Reason: "entry:9"}
	if got, ok := audit.ActorFrom(ctx); !ok || got != want {
		t.Fatalf("actor = %+v, %v", got, ok)
	}
	sink := authsink.New(app.pool)
	for _, name := range []string{"admin.tenant.entered", "admin.tenant.viewed", "admin.tenant.write_started", "admin.tenant.write", "admin.tenant.exited", "admin.synthetic", "synthetic"} {
		start := last(t, app.pool)
		until := time.Now().UTC().Truncate(time.Second)
		ev := auth.Event{Name: name, User: user, TenantID: 8, EntryID: 9, Reason: "Inspect a test record", HTTPMethod: "GET", Path: "/api/test", Until: until, Cause: "exit"}
		if err := sink(ctx, app.pool, ev); err != nil {
			t.Fatal(err)
		}
		got := eventsAfter(t, app.pool, start)
		action := name
		if name == "synthetic" {
			action = "auth.synthetic"
		}
		if len(got) != 1 || got[0].Action != action || got[0].TenantID != 8 {
			t.Fatalf("event = %+v", got)
		}
		if name == "admin.synthetic" || name == "synthetic" {
			continue
		}
		if got[0].Table != "tenants" || got[0].RecordID != strconv.Itoa(8) || got[0].Actor.ID != 4 || got[0].Actor.Role != "operator" {
			t.Fatalf("entry event = %+v", got[0])
		}
		c := changes(t, got[0])
		if c["entry_id"]["new"] != float64(9) {
			t.Fatalf("changes = %s", got[0].Changes)
		}
		switch name {
		case "admin.tenant.entered":
			if c["expires_at"]["new"] != until.Format(time.RFC3339) || got[0].Actor.Reason != ev.Reason {
				t.Fatalf("enter = %+v", got[0])
			}
		case "admin.tenant.write_started":
			if c["write_until"]["new"] != until.Format(time.RFC3339) {
				t.Fatalf("write start = %s", got[0].Changes)
			}
		case "admin.tenant.viewed", "admin.tenant.write":
			if c["method"]["new"] != "GET" || c["path"]["new"] != "/api/test" {
				t.Fatalf("request = %s", got[0].Changes)
			}
		case "admin.tenant.exited":
			if c["cause"]["new"] != "exit" {
				t.Fatalf("exit = %s", got[0].Changes)
			}
		}
	}
}

func TestEntryRequestActor(t *testing.T) {
	t.Setenv("AUTH_RATE_LIMIT", "off")
	a := newApp(t, true, auth.WithEntry())
	reg := a.post(t, "/api/auth/register", creds("operator@example.com", password), "")
	if reg.Code != http.StatusCreated {
		t.Fatalf("register = %d %s", reg.Code, reg.Body)
	}
	if err := a.auth.SetOperator(t.Context(), "operator@example.com", true); err != nil {
		t.Fatal(err)
	}
	var tenant int64
	if err := a.pool.QueryRow(t.Context(), `INSERT INTO tenants(name) VALUES('Example tenant') RETURNING id`).Scan(&tenant); err != nil {
		t.Fatal(err)
	}
	enter := a.post(t, fmt.Sprintf("/api/admin/tenants/%d/enter", tenant), map[string]any{"reason": "Inspect a test record"}, cookieOf(t, reg))
	if enter.Code != http.StatusOK {
		t.Fatalf("enter = %d %s", enter.Code, enter.Body)
	}
	cookie := cookieOf(t, enter)
	started := a.post(t, "/api/admin/entry/write", map[string]any{"reason": "Change a test record"}, cookie)
	if started.Code != http.StatusOK {
		t.Fatalf("write start = %d %s", started.Code, started.Body)
	}
	start := last(t, a.pool)
	if res := a.post(t, "/api/notes", nil, cookie); res.Code != http.StatusCreated {
		t.Fatalf("write = %d %s", res.Code, res.Body)
	}
	got := eventsAfter(t, a.pool, start)
	if len(got) != 2 || got[0].Action != "admin.tenant.write" || got[1].Action != "create" {
		t.Fatalf("events = %+v", got)
	}
	if got[1].Actor.ID != 1 || got[1].Actor.Email != "operator@example.com" || got[1].Actor.Role != "operator" || got[1].Actor.Reason != "entry:1" || got[1].Actor.Kind != "user" || got[1].Actor.Source != "api" {
		t.Fatalf("actor = %+v", got[1].Actor)
	}
}
