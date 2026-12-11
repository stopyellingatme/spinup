package auth

import (
	"net/http/httptest"
	"testing"
)

func TestRouteClass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		method, path string
		class        limitClass
		ok           bool
	}{
		{"POST", "/api/auth/login", classLogin, true},
		{"POST", "/api/auth/register", classRegister, true},
		{"POST", "/api/auth/reset/request", classResetRequest, true},
		{"POST", "/api/auth/reset/confirm", classResetConfirm, true},
		{"GET", "/api/auth/oidc/google/callback", classOIDCCallback, true},
		{"HEAD", "/api/auth/oidc/google/callback", classOIDCCallback, true},
		{"GET", "/api/auth/oidc/g%2Fx/callback", classOIDCCallback, true},
		{"GET", "/api/auth/oidc/google/start", 0, false},
		{"GET", "/api/auth/oidc/providers", 0, false},
		{"GET", "/api/auth/oidc//callback", 0, false},
		{"GET", "/api/auth/oidc/a/b/callback", 0, false},
		{"GET", "/api/auth/login", 0, false},
		{"POST", "/api/auth/logout", 0, false},
		{"GET", "/api/session", 0, false},
		{"POST", "/api/auth/login/", 0, false},
		// The mux unescapes each segment, so these reach the limited handlers.
		{"POST", "/api/auth/%6Cogin", classLogin, true},
		{"POST", "/%61pi/auth/register", classRegister, true},
		{"GET", "/%61pi/auth/oidc/demo/callback", classOIDCCallback, true},
		{"GET", "/api/auth/oidc/demo/%63allback", classOIDCCallback, true},
		// An encoded slash never separates segments, for the mux and for the check.
		{"POST", "/api/auth%2Flogin", 0, false},
		{"GET", "/api/auth/oidc/demo%2Fcallback", 0, false},
		{"PUT", "/api/auth/login", 0, false},
	} {
		r := httptest.NewRequestWithContext(t.Context(), tc.method, "http://api.test"+tc.path, nil)
		class, ok := routeClass(r)
		if ok != tc.ok || (ok && class != tc.class) {
			t.Errorf("%s %s: class %d, %v; want %d, %v", tc.method, tc.path, class, ok, tc.class, tc.ok)
		}
	}
}
