package flagstest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/flags"
	"github.com/stopyellingatme/spinup/kit/x/flags/flagstest"
)

func TestOverrideRestoresAtCleanup(t *testing.T) {
	ctx := flagstest.Context(context.Background(), map[string]bool{"new_checkout": false})
	t.Run("inner", func(t *testing.T) {
		flagstest.Override(t, "new_checkout", true)
		flagstest.Override(t, "not_declared", true)
		if got := flags.Evaluate(ctx, "new_checkout"); got != (flags.Resolution{Value: true, Variant: "on", Reason: flags.ReasonStatic}) {
			t.Fatalf("Evaluate = %+v", got)
		}
		if !flags.Enabled(context.Background(), "not_declared") {
			t.Fatal("an undeclared override is off")
		}
	})
	if flags.Enabled(ctx, "new_checkout") {
		t.Fatal("the override survived cleanup")
	}
	if flags.Enabled(context.Background(), "not_declared") {
		t.Fatal("the undeclared override survived cleanup")
	}
}

func TestContextDrivesHandler(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if flags.Enabled(r.Context(), "new_checkout") {
			_, _ = w.Write([]byte("new"))
			return
		}
		_, _ = w.Write([]byte("old"))
	})
	for _, on := range []bool{true, false} {
		req := httptest.NewRequestWithContext(flagstest.Context(context.Background(), map[string]bool{"new_checkout": on}), http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		want := "old"
		if on {
			want = "new"
		}
		if rec.Body.String() != want {
			t.Fatalf("on=%v: body %q", on, rec.Body.String())
		}
	}
	s, ok := flags.SubjectFrom(flagstest.Context(context.Background(), nil))
	if !ok || !s.Anonymous {
		t.Fatalf("Context subject = %+v, %v", s, ok)
	}
}

func TestContextAs(t *testing.T) {
	subject := flags.Subject{UserID: 5, TenantID: 900, Role: "manager", Operator: true}
	ctx := flagstest.ContextAs(context.Background(), map[string]bool{"beta": true}, subject)
	if s, _ := flags.SubjectFrom(ctx); s != subject {
		t.Fatalf("subject = %+v", s)
	}
	if got := flags.Evaluate(ctx, "beta"); got.Reason != flags.ReasonStatic || !got.Value {
		t.Fatalf("Evaluate = %+v", got)
	}
	if got := flags.Evaluate(ctx, "other"); got.Reason != flags.ReasonError {
		t.Fatalf("undeclared = %+v", got)
	}
}

// A test sets each field of the subject and each part of a rule, so it can
// drive the tenant rule and the operator rule of ADR 0043 section 10.3.
func TestContextRules(t *testing.T) {
	rules := map[string]flags.Rule{
		"beta":    {Tenants: map[int64]bool{900: true}},
		"ops":     {Operators: true},
		"default": {},
	}
	for _, tc := range []struct {
		subject         flags.Subject
		beta, ops, dflt bool
	}{
		{flags.Subject{UserID: 5, TenantID: 900, Role: "staff"}, true, false, false},
		{flags.Subject{UserID: 6, TenantID: 901, Role: "staff", Operator: true}, false, true, false},
		{flags.Subject{Anonymous: true}, false, false, false},
	} {
		ctx := flagstest.ContextRules(context.Background(), rules, tc.subject)
		if s, _ := flags.SubjectFrom(ctx); s != tc.subject {
			t.Fatalf("subject = %+v, want %+v", s, tc.subject)
		}
		if flags.Enabled(ctx, "beta") != tc.beta || flags.Enabled(ctx, "ops") != tc.ops || flags.Enabled(ctx, "default") != tc.dflt {
			t.Fatalf("%+v: beta %v ops %v default %v", tc.subject, flags.Enabled(ctx, "beta"), flags.Enabled(ctx, "ops"), flags.Enabled(ctx, "default"))
		}
	}
}
