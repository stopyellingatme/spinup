package templates_test

import (
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

func TestEmbedCaddy(t *testing.T) {
	const mcp = "\n\thandle /api/mcp {\n\t\timport upstream.caddy api 8080 { flush_interval -1 }\n\t}\n"
	const live = "\n\thandle /api/live/* {\n\t\timport upstream.caddy api 8080 { flush_interval -1 }\n\t}\n"
	for _, tc := range []struct {
		name, mode, modules string
		live, mcp           bool
	}{
		{"embed", "embed", "", false, false},
		{"embed-auth", "embed", "auth", false, false},
		{"embed-mail", "embed", "mail", false, false},
		{"embed-live", "embed", "auth,live", true, false},
		// The reset link holds the token in the fragment, so the Caddyfile has no reset block.
		{"embed-reset", "embed", "auth,mail", false, false},
		{"embed-all", "embed", "auth,mail,live", true, false},
		{"embed-mcp", "embed", "auth,apikeys,mcp", false, true},
		{"embed-mcp-live", "embed", "auth,apikeys,mcp,live", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fsys := testutil.RenderPack(t, []string{"base", "api", "web", "deploy"}, map[string]any{
				"app_name": "todo", "module": "example.com/todo", "frontend_mode": tc.mode, "modules": tc.modules,
			})
			got := readDeployFile(t, fsys, "deploy/Caddyfile")
			if strings.Count(got, "handle /api/mcp {") != boolCount(tc.mcp) {
				t.Errorf("mcp route count = %d, want %d", strings.Count(got, "handle /api/mcp {"), boolCount(tc.mcp))
			}
			if tc.mcp && (strings.Index(got, "handle /api/mcp {") >= strings.Index(got, "\n\thandle {") || (tc.live && strings.Index(got, "handle /api/mcp {") >= strings.Index(got, "handle /api/live/*"))) {
				t.Error("mcp route must precede the live route and catch-all")
			}
			if tc.live && strings.Index(got, "handle /api/live/*") >= strings.Index(got, "\n\thandle {") {
				t.Error("live route must precede the catch-all")
			}
			if strings.Contains(got, "resetDocument") {
				t.Error("the Caddyfile has a reset document block")
			}
			if tc.mode != "node" {
				if count := strings.Count(got, mcp); count != boolCount(tc.mcp) {
					t.Errorf("mcp block count = %d, want %d", count, boolCount(tc.mcp))
				}
				got = strings.Replace(got, mcp, "", 1)
				count := strings.Count(got, live)
				if count != boolCount(tc.live) {
					t.Errorf("block count = %d, want %d: %s", count, boolCount(tc.live), live)
				}
				if tc.live {
					got = strings.Replace(got, live, "", 1)
				}
			}
			// The baseline is the Caddyfile of the same app with no module.
			want := readDeployFile(t, testutil.RenderPack(t, []string{"base", "api", "web", "deploy"}, map[string]any{
				"app_name": "todo", "module": "example.com/todo", "frontend_mode": tc.mode, "modules": "",
			}), "deploy/Caddyfile")
			if got != want {
				t.Error("Caddyfile differs from the baseline with no module after removing expected blocks")
			}
			if tc.name == "embed-all" {
				t.Run("caddy-adapt", func(t *testing.T) { liveCaddyAdapt(t, writeDeployTree(t, fsys)) })
			}
		})
	}
}

func boolCount(b bool) int {
	if b {
		return 1
	}
	return 0
}
