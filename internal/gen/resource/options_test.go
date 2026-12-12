package resource

import (
	"strings"
	"testing"
)

// The tests in this file check the tenant rules of the options of g resource
// (ADR 0043 sections 5.7 and 6).

// mustHave fails the test when text lacks a part of want.
func mustHave(t *testing.T, name, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("%s lacks %q:\n%s", name, w, text)
		}
	}
}

// mustLack fails the test when text has a part of reject.
func mustLack(t *testing.T, name, text string, reject ...string) {
	t.Helper()
	for _, r := range reject {
		if strings.Contains(text, r) {
			t.Errorf("%s has %q:\n%s", name, r, text)
		}
	}
}

func TestSharedWritesNeedOperator(t *testing.T) {
	t.Parallel()
	root, packs := moduleApp(t)
	out := generate(t, root, packs, "bulletin", "title:string", "--shared", "--api-only")
	handler := planFile(t, out.Plan, "api/internal/handlers/bulletins.go")
	if got := strings.Count(handler, "if !user.Operator {"); got != 3 {
		t.Errorf("operator checks = %d, want one for each of the three writes:\n%s", got, handler)
	}
	mustHave(t, "handler", handler,
		"gen.CreateBulletin403ApplicationProblemPlusJSONResponse",
		"gen.UpdateBulletin403ApplicationProblemPlusJSONResponse",
		"gen.DeleteBulletin403ApplicationProblemPlusJSONResponse",
		`detail := "Only an operator can change bulletins. Try: ask an operator of this app."`)
	mustLack(t, "handler", handler, "TenantID")

	queries := planFile(t, out.Plan, "api/db/queries/bulletins.sql")
	for _, name := range []string{"CreateBulletin :one", "UpdateBulletin :one", "DeleteBulletin :execrows"} {
		mustHave(t, "queries", queries, "-- name: "+name+"\n"+sharedWriteAnnotation+"\n")
	}
	if got := strings.Count(queries, sharedWriteAnnotation); got != 3 {
		t.Errorf("annotations = %d, want 3:\n%s", got, queries)
	}

	paths := planFile(t, out.Plan, "api/openapi/paths/bulletins.yaml")
	if got := strings.Count(paths, "description: Only an operator can change bulletins."); got != 3 {
		t.Errorf("403 answers = %d, want 3:\n%s", got, paths)
	}

	tests := planFile(t, out.Plan, "api/internal/handlers/bulletins_test.go")
	mustHave(t, "tests", tests,
		"func TestBulletinsWritesNeedOperator(t *testing.T) {",
		"handler = authtest.AsMember(handler, 1, 1, roles.Set.Admin)",
		"if rec.Code != http.StatusForbidden {",
		`handler = authtest.AsUser(handler, auth.User{ID: userA, Email: "owner-a@example.com", Role: "", Operator: true})`)
}

func TestSharedRoleGuardsOnlyReads(t *testing.T) {
	t.Parallel()
	root, packs := moduleApp(t)
	out := generate(t, root, packs, "bulletin", "title:string", "--shared", "--role=manager", "--no-audit", "--api-only")
	handler := planFile(t, out.Plan, "api/internal/handlers/bulletins.go")
	if got := strings.Count(handler, "if !user.Operator {"); got != 3 {
		t.Errorf("operator checks = %d, want 3:\n%s", got, handler)
	}
	for _, op := range []string{"Create", "Update", "Delete"} {
		body := funcBody(t, handler, op+"Bulletin(")
		mustLack(t, op, body, "roles.Manager", "HasRole")
	}
	for _, op := range []string{"ListBulletins(", "GetBulletin("} {
		mustHave(t, op, funcBody(t, handler, op), "roles.Manager")
	}
	tests := planFile(t, out.Plan, "api/internal/handlers/bulletins_test.go")
	mustHave(t, "tests", tests, "handler = authtest.AsUser(handler, auth.User{ID: userA, Role: roles.Manager, Operator: true})")
}

// funcBody returns the text of the method whose name starts with name.
func funcBody(t *testing.T, code, name string) string {
	t.Helper()
	_, rest, ok := strings.Cut(code, ") "+name)
	if !ok {
		t.Fatalf("the code has no method %s", name)
	}
	body, _, _ := strings.Cut(rest, "\n}\n")
	return body
}

func TestTenantHistory(t *testing.T) {
	t.Parallel()
	root, packs := moduleApp(t)
	generate(t, root, packs, "project", "name:string", "--api-only")
	out := generate(t, root, packs, "note", "title:string", "project:ref:project", "--api-only")
	history := planFile(t, out.Plan, "api/internal/handlers/notes_history.go")
	mustHave(t, "history", history,
		"if !ok || user.TenantID == 0 {",
		"filter.TenantID = user.TenantID",
		`"SELECT EXISTS (SELECT 1 FROM notes WHERE id = $1 AND tenant_id = $2)", req.Id, user.TenantID`,
		"status: http.StatusNotFound")
	mustLack(t, "history", history, "user.Operator", "filter.UserID")

	paths := planFile(t, out.Plan, "api/openapi/paths/notes_history.yaml")
	mustHave(t, "history paths", paths, `"401":`, `"404":`)

	tests := planFile(t, out.Plan, "api/internal/handlers/notes_test.go")
	mustHave(t, "tests", tests,
		`history := authtest.AsMember(historyBase, fixture.MemberA.ID, fixture.TenantA, "")`,
		`otherHistory := authtest.AsMember(historyBase, fixture.AdminB.ID, fixture.TenantB, "")`,
		"history of another tenant: status %d, want 404")
}

func TestSharedHistory(t *testing.T) {
	t.Parallel()
	root, packs := moduleApp(t)
	out := generate(t, root, packs, "bulletin", "title:string", "--shared", "--api-only")
	history := planFile(t, out.Plan, "api/internal/handlers/bulletins_history.go")
	mustHave(t, "history", history,
		"if !user.Operator {",
		"Only an operator can read the history of bulletins. Try: ask an operator of this app.")
	mustLack(t, "history", history, "TenantID", "EXISTS")
	paths := planFile(t, out.Plan, "api/openapi/paths/bulletins_history.yaml")
	mustHave(t, "history paths", paths, "description: Only an operator can read the history of bulletins.")
}
