package handlers_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	kitmigrations "example.com/old/api/db/kit"
	"example.com/old/api/db/migrations"
	"example.com/old/api/internal/gen"
	"example.com/old/api/internal/handlers"
	"example.com/old/api/internal/roles"
	"example.com/old/api/internal/routes"
	"github.com/stopyellingatme/spinup/kit/app"
	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/audit/authsink"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

func TestAnnouncementsCRUD(t *testing.T) {
	t.Parallel()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is required for audit events")
	}
	pool := testkit.DBWithMigrations(t, migrations.FS, testkit.WithKitMigrations(kitmigrations.FS))
	handler := app.New(app.WithRoutes(func(mux *http.ServeMux) {
		routes.Register(mux, routes.Deps{DB: pool})
	})).Handler()
	historyBase := handler
	actorBase := handler
	handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFrom(r.Context())
		actorBase.ServeHTTP(w, r.WithContext(authsink.ActorContext(r.Context(), u)))
	})
	var userA int64
	if err := pool.QueryRow(t.Context(), `INSERT INTO users (email, password_hash) VALUES ('owner-a@example.com', 'test-hash-a') RETURNING id`).Scan(&userA); err != nil {
		t.Fatalf("insert user A: %v", err)
	}
	handler = authtest.AsUser(handler, auth.User{ID: userA, Email: "owner-a@example.com", Role: "", Operator: true})

	rec := testkit.Do(t, handler, http.MethodPost, "/api/announcements", strings.NewReader(`{"title": "title 1"}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: status %d, want %d\n%s", rec.Code, http.StatusCreated, rec.Body)
	}
	created := testkit.DecodeJSON[gen.Announcement](t, rec)
	path := fmt.Sprintf("/api/announcements/%d", created.Id)
	var beforeJSON []byte
	if err := pool.QueryRow(t.Context(), "SELECT to_jsonb(t) FROM announcements t WHERE id=$1", created.Id).Scan(&beforeJSON); err != nil {
		t.Fatal(err)
	}
	var before map[string]any
	if err := json.Unmarshal(beforeJSON, &before); err != nil {
		t.Fatal(err)
	}

	rec = testkit.Do(t, handler, http.MethodGet, path, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get: status %d, want %d\n%s", rec.Code, http.StatusOK, rec.Body)
	}
	if got := testkit.DecodeJSON[gen.Announcement](t, rec); !reflect.DeepEqual(got, created) {
		t.Fatalf("get: got %+v, want %+v", got, created)
	}

	rec = testkit.Do(t, handler, http.MethodGet, "/api/announcements?limit=10", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list: status %d, want %d\n%s", rec.Code, http.StatusOK, rec.Body)
	}
	list := testkit.DecodeJSON[gen.AnnouncementList](t, rec)
	if list.Total != 1 || len(list.Items) != 1 || !reflect.DeepEqual(list.Items[0], created) {
		t.Fatalf("list: got %+v, want one item %+v", list, created)
	}
	// A page past the last row still has the total.
	rec = testkit.Do(t, handler, http.MethodGet, "/api/announcements?offset=1", nil)
	if past := testkit.DecodeJSON[gen.AnnouncementList](t, rec); rec.Code != http.StatusOK || past.Total != 1 || len(past.Items) != 0 {
		t.Fatalf("list past the end: status %d, got %+v, want total 1 and no items", rec.Code, past)
	}

	rec = testkit.Do(t, handler, http.MethodPut, path, strings.NewReader(`{"title": "title 2"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("update: status %d, want %d\n%s", rec.Code, http.StatusOK, rec.Body)
	}
	updated := testkit.DecodeJSON[gen.Announcement](t, rec)
	var afterJSON []byte
	if err := pool.QueryRow(t.Context(), "SELECT to_jsonb(t) FROM announcements t WHERE id=$1", created.Id).Scan(&afterJSON); err != nil {
		t.Fatal(err)
	}
	var after map[string]any
	if err := json.Unmarshal(afterJSON, &after); err != nil {
		t.Fatal(err)
	}
	if updated.Id != created.Id || reflect.DeepEqual(updated.Title, created.Title) {
		t.Fatalf("update: got %+v, want a new title", updated)
	}
	rec = testkit.Do(t, handler, http.MethodGet, path, nil)
	if got := testkit.DecodeJSON[gen.Announcement](t, rec); !reflect.DeepEqual(got, updated) {
		t.Fatalf("get after update: got %+v, want %+v", got, updated)
	}

	rec = testkit.Do(t, handler, http.MethodDelete, path, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete: status %d, want %d\n%s", rec.Code, http.StatusNoContent, rec.Body)
	}
	rec = testkit.Do(t, handler, http.MethodGet, path, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("get after delete: status %d, want %d\n%s", rec.Code, http.StatusNotFound, rec.Body)
	}
	history := authtest.AsUser(historyBase, auth.User{ID: userA, Role: "", Operator: true})
	rec = testkit.Do(t, history, http.MethodGet, path+"/history", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("history status %d: %s", rec.Code, rec.Body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("history must not be cached")
	}
	events := testkit.DecodeJSON[struct {
		Items []audit.Event `json:"items"`
	}](t, rec).Items
	actions := []string{"delete", "update", "create"}
	if len(events) != len(actions) {
		t.Fatalf("events = %+v, want actions %v", events, actions)
	}
	for i, event := range events {
		if event.Table != "announcements" || event.RecordID != strconv.FormatInt(created.Id, 10) {
			t.Fatalf("event subject = %q %q, want %q %d", event.Table, event.RecordID, "announcements", created.Id)
		}
		if event.Action != actions[i] || event.Actor.Kind != audit.KindUser || event.Actor.ID != userA || event.Actor.Email != "owner-a@example.com" || event.Actor.Role != "" || event.Actor.Source != audit.SourceAPI {
			t.Fatalf("event = %+v", event)
		}
		var changes map[string]map[string]any
		if err := json.Unmarshal(event.Changes, &changes); err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"title"} {
			oldValue, newValue := before[field], after[field]
			change, present := changes[field]
			if event.Action == "create" && oldValue == nil || event.Action == "update" && reflect.DeepEqual(oldValue, newValue) {
				if present {
					t.Fatalf("unexpected change %s: %v", field, change)
				}
				continue
			}
			if !present {
				t.Fatalf("missing change %s: %s", field, event.Changes)
			}
			want := map[string]any{}
			switch event.Action {
			case "create":
				want["new"] = oldValue
			case "update":
				want["old"] = oldValue
				want["new"] = newValue
			case "delete":
				want["old"] = newValue
			}
			if !reflect.DeepEqual(change, want) {
				t.Fatalf("%s %s: got %v, want %v", event.Action, field, change, want)
			}
		}
	}
}

func TestAnnouncementsRejectsBadInput(t *testing.T) {
	t.Parallel()
	// These requests fail before a query runs, so they need no database.
	handler := app.New(app.WithRoutes(func(mux *http.ServeMux) {
		routes.Register(mux, routes.Deps{})
	})).Handler()
	handler = authtest.AsOperator(handler, 1, 0)
	tests := []struct {
		name, method, path, body string
		status                   int
	}{
		{"wrong type", http.MethodPost, "/api/announcements", `{"title": 42}`, http.StatusUnprocessableEntity},
		{"not JSON", http.MethodPost, "/api/announcements", `{`, http.StatusBadRequest},
		{"body null", http.MethodPost, "/api/announcements", `null`, http.StatusUnprocessableEntity},
		{"Post case variant", http.MethodPost, "/api/announcements", "{\"TITLE\":null}", http.StatusBadRequest},
		{"Post duplicate name", http.MethodPost, "/api/announcements", "{\"title\":null,\"title\":null}", http.StatusBadRequest},
		{"Post unknown member", http.MethodPost, "/api/announcements", `{"id":1}`, http.StatusBadRequest},
		{"Post invalid UTF-8", http.MethodPost, "/api/announcements", "{\"title\":\"\xff\"}", http.StatusBadRequest},
		{"Put case variant", http.MethodPut, "/api/announcements/1", "{\"TITLE\":null}", http.StatusBadRequest},
		{"Put duplicate name", http.MethodPut, "/api/announcements/1", "{\"title\":null,\"title\":null}", http.StatusBadRequest},
		{"Put unknown member", http.MethodPut, "/api/announcements/1", `{"id":1}`, http.StatusBadRequest},
		{"Put invalid UTF-8", http.MethodPut, "/api/announcements/1", "{\"title\":\"\xff\"}", http.StatusBadRequest},
		{"bad id", http.MethodGet, "/api/announcements/abc", "", http.StatusBadRequest},
		{"limit too large", http.MethodGet, "/api/announcements?limit=201", "", http.StatusUnprocessableEntity},
		{"offset too large", http.MethodGet, "/api/announcements?offset=10001", "", http.StatusUnprocessableEntity},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var body io.Reader
			if tc.body != "" {
				body = strings.NewReader(tc.body)
			}
			rec := testkit.Do(t, handler, tc.method, tc.path, body)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d\n%s", rec.Code, tc.status, rec.Body)
			}
			if got := rec.Header().Get("Content-Type"); got != "application/problem+json" {
				t.Fatalf("Content-Type %q, want application/problem+json", got)
			}
		})
	}
}
func TestAnnouncementsHistoryGuards(t *testing.T) {
	t.Parallel()
	base := app.New(app.WithRoutes(func(mux *http.ServeMux) { routes.Register(mux, routes.Deps{}) })).Handler()
	handler := authtest.AsUser(base, auth.User{ID: 1, Role: "", Operator: true})
	for _, query := range []string{"limit=201", "offset=10001", "limit=0", "offset=-1", "before_id=0", "before_id=-1"} {
		rec := testkit.Do(t, handler, http.MethodGet, "/api/announcements/1/history?"+query, nil)
		if rec.Code != http.StatusUnprocessableEntity || rec.Header().Get("Content-Type") != "application/problem+json" || !strings.Contains(rec.Body.String(), "Try:") {
			t.Fatalf("%s: %d %s", query, rec.Code, rec.Body)
		}
		problem := testkit.DecodeJSON[httpx.Problem](t, rec)
		if problem.Type != "about:blank" || problem.Title != http.StatusText(http.StatusUnprocessableEntity) || problem.Status != http.StatusUnprocessableEntity || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("invalid history problem: %+v", problem)
		}
	}
	member := testkit.Do(t, authtest.AsRole(base, 1, ""), http.MethodGet, "/api/announcements/1/history", nil)
	if member.Code != http.StatusForbidden {
		t.Fatalf("history of a user who is not an operator: status %d, want 403: %s", member.Code, member.Body)
	}
	unauthorized := testkit.Do(t, base, http.MethodGet, "/api/announcements/1/history", nil)
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("history status %d, want 401: %s", unauthorized.Code, unauthorized.Body)
	}
}

func TestAnnouncementsRequiresFields(t *testing.T) {
	t.Parallel()
	handler := app.New(app.WithRoutes(func(mux *http.ServeMux) {
		routes.Register(mux, routes.Deps{})
	})).Handler()
	handler = authtest.AsOperator(handler, 1, 0)
	tests := []struct {
		name, body string
		want       []httpx.FieldError
	}{
		{"missing all", "{}", []httpx.FieldError{
			{Field: "title", Message: "is required"},
		}},
		{"missing title", "{}", []httpx.FieldError{
			{Field: "title", Message: "is required"},
		}},
		{"null title", "{\"title\": null}", []httpx.FieldError{
			{Field: "title", Message: "is required"},
		}},
	}
	for _, method := range []string{http.MethodPost, http.MethodPut} {
		for _, tc := range tests {
			t.Run(method+tc.name, func(t *testing.T) {
				t.Parallel()
				path := "/api/announcements"
				if method == http.MethodPut {
					path += "/1"
				}
				rec := testkit.Do(t, handler, method, path, strings.NewReader(tc.body))
				if rec.Code != http.StatusUnprocessableEntity {
					t.Fatalf("status %d, want 422: %s", rec.Code, rec.Body)
				}
				if got := rec.Header().Get("Content-Type"); got != "application/problem+json" {
					t.Fatalf("Content-Type %q, want application/problem+json", got)
				}
				problem := testkit.DecodeJSON[httpx.Problem](t, rec)
				if !reflect.DeepEqual(problem.Errors, tc.want) {
					t.Fatalf("errors %+v, want %+v", problem.Errors, tc.want)
				}
			})
		}
	}
}

// TestAnnouncementsChecksJSONBody checks the body before the handler decodes it.
func TestAnnouncementsChecksJSONBody(t *testing.T) {
	t.Parallel()
	valid := "{\"title\":\"title 1\"}"
	oversized := valid + strings.Repeat(" ", 1<<20)
	tests := []struct {
		name, body    string
		status        int
		unknownLength bool
	}{
		{"valid", valid, http.StatusNoContent, false},
		{"valid without Content-Length", valid, http.StatusNoContent, true},
		{"at limit", valid + strings.Repeat(" ", (1<<20)-len(valid)), http.StatusNoContent, false},
		{"case variant", "{\"TITLE\":null}", http.StatusBadRequest, false},
		{"duplicate name", "{\"title\":null,\"title\":null}", http.StatusBadRequest, false},
		{"unknown member", "{\"id\":1}", http.StatusBadRequest, false},
		{"invalid UTF-8", "{\"title\":\"\xff\"}", http.StatusBadRequest, false},
		{"oversized", oversized, http.StatusRequestEntityTooLarge, false},
		{"oversized without Content-Length", oversized, http.StatusRequestEntityTooLarge, true},
	}
	for _, method := range []string{http.MethodPost, http.MethodPut} {
		for _, tc := range tests {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				called := false
				next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					called = true
					data, err := io.ReadAll(r.Body)
					if err != nil {
						t.Fatal(err)
					}
					if string(data) != tc.body {
						t.Fatal("the middleware changed the body")
					}
					var input gen.AnnouncementInput
					if err := json.Unmarshal(data, &input); err != nil {
						t.Fatal(err)
					}
					w.WriteHeader(http.StatusNoContent)
				})
				mux := http.NewServeMux()
				mux.Handle("POST /api/announcements", handlers.RequireFields(next))
				mux.Handle("PUT /api/announcements/{id}", handlers.RequireFields(next))
				path := "/api/announcements"
				if method == http.MethodPut {
					path += "/1"
				}
				req := httptest.NewRequest(method, path, strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				if tc.unknownLength {
					req.ContentLength = -1
					req.TransferEncoding = []string{"chunked"}
				}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if rec.Code != tc.status {
					t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
				}
				if called != (tc.status == http.StatusNoContent) {
					t.Fatalf("handler called = %t", called)
				}
				if !called && rec.Header().Get("Content-Type") != "application/problem+json" {
					t.Fatalf("Content-Type = %q", rec.Header().Get("Content-Type"))
				}
			})
		}
	}
}

func TestAnnouncementsRequiresUser(t *testing.T) {
	t.Parallel()
	handler := app.New(app.WithRoutes(func(mux *http.ServeMux) {
		routes.Register(mux, routes.Deps{})
	})).Handler()
	tests := []struct{ method, path string }{
		{http.MethodGet, "/api/announcements"},
		{http.MethodPost, "/api/announcements"},
		{http.MethodGet, "/api/announcements/1"},
		{http.MethodPut, "/api/announcements/1"},
		{http.MethodDelete, "/api/announcements/1"},
		{http.MethodGet, "/api/announcements/abc"},
		{http.MethodGet, "/api/announcements?limit=bad"},
	}
	for _, tc := range tests {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			t.Parallel()
			rec := testkit.Do(t, handler, tc.method, tc.path, strings.NewReader("{}"))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status %d, want 401: %s", rec.Code, rec.Body)
			}
			if got := rec.Header().Get("Content-Type"); got != "application/problem+json" {
				t.Fatalf("Content-Type %q, want application/problem+json", got)
			}
			if problem := testkit.DecodeJSON[httpx.Problem](t, rec); problem.Status != http.StatusUnauthorized {
				t.Fatalf("problem = %+v", problem)
			}
		})
	}
	server := handlers.NewServer(nil)
	t.Run("strict List", func(t *testing.T) {
		response, err := server.ListAnnouncements(t.Context(), gen.ListAnnouncementsRequestObject{})
		if err != nil {
			t.Fatal(err)
		}
		problem, ok := response.(gen.ListAnnouncements401ApplicationProblemPlusJSONResponse)
		if !ok || problem.Status != http.StatusUnauthorized {
			t.Fatalf("response = %+v, want 401 problem", response)
		}
	})
	t.Run("strict Create", func(t *testing.T) {
		response, err := server.CreateAnnouncement(t.Context(), gen.CreateAnnouncementRequestObject{})
		if err != nil {
			t.Fatal(err)
		}
		problem, ok := response.(gen.CreateAnnouncement401ApplicationProblemPlusJSONResponse)
		if !ok || problem.Status != http.StatusUnauthorized {
			t.Fatalf("response = %+v, want 401 problem", response)
		}
	})
	t.Run("strict Get", func(t *testing.T) {
		response, err := server.GetAnnouncement(t.Context(), gen.GetAnnouncementRequestObject{})
		if err != nil {
			t.Fatal(err)
		}
		problem, ok := response.(gen.GetAnnouncement401ApplicationProblemPlusJSONResponse)
		if !ok || problem.Status != http.StatusUnauthorized {
			t.Fatalf("response = %+v, want 401 problem", response)
		}
	})
	t.Run("strict Update", func(t *testing.T) {
		response, err := server.UpdateAnnouncement(t.Context(), gen.UpdateAnnouncementRequestObject{})
		if err != nil {
			t.Fatal(err)
		}
		problem, ok := response.(gen.UpdateAnnouncement401ApplicationProblemPlusJSONResponse)
		if !ok || problem.Status != http.StatusUnauthorized {
			t.Fatalf("response = %+v, want 401 problem", response)
		}
	})
	t.Run("strict Delete", func(t *testing.T) {
		response, err := server.DeleteAnnouncement(t.Context(), gen.DeleteAnnouncementRequestObject{})
		if err != nil {
			t.Fatal(err)
		}
		problem, ok := response.(gen.DeleteAnnouncement401ApplicationProblemPlusJSONResponse)
		if !ok || problem.Status != http.StatusUnauthorized {
			t.Fatalf("response = %+v, want 401 problem", response)
		}
	})
}

func TestAnnouncementsWritesNeedOperator(t *testing.T) {
	t.Parallel()
	// The operator check runs before a query, so the test needs no database.
	handler := app.New(app.WithRoutes(func(mux *http.ServeMux) {
		routes.Register(mux, routes.Deps{})
	})).Handler()
	handler = authtest.AsMember(handler, 1, 1, roles.Set.Admin)
	tests := []struct{ method, path, body string }{
		{http.MethodPost, "/api/announcements", "{\"title\": \"title 1\"}"},
		{http.MethodPut, "/api/announcements/1", "{\"title\": \"title 1\"}"},
		{http.MethodDelete, "/api/announcements/1", ""},
	}
	for _, tc := range tests {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			t.Parallel()
			rec := testkit.Do(t, handler, tc.method, tc.path, strings.NewReader(tc.body))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status %d, want 403: %s", rec.Code, rec.Body)
			}
			if problem := testkit.DecodeJSON[httpx.Problem](t, rec); problem.Detail != "Only an operator can change announcements. Try: ask an operator of this app." {
				t.Fatalf("problem = %+v", problem)
			}
		})
	}
}
