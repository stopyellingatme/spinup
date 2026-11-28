package templates

import (
	"strings"
	"testing"
)

func TestRemovedAnswerKeyTry(t *testing.T) {
	t.Parallel()
	const removed = "Try: delete the condition, because ADR 0041 removed this answer (see docs/upgrade/remove-node.md)"
	const declared = "Try: supply answers with the declared types"
	answers := map[string]any{"db": "postgres"}
	for _, tc := range []struct{ expr, key, try string }{
		{"frontend_mode == 'node'", "frontend_mode", removed},
		{"db == 'postgres' && package_manager != 'pnpm'", "package_manager", removed},
		{"missing", "missing", declared},
		{"api_client == 'heyapi'", "api_client", declared},
	} {
		t.Run(tc.expr, func(t *testing.T) {
			t.Parallel()
			_, err := FileSpec{When: tc.expr}.Matches(answers)
			if err == nil {
				t.Fatal("unknown key accepted")
			}
			lines := strings.Split(err.Error(), "\n")
			if !strings.Contains(lines[0], `unknown answer key "`+tc.key+`"`) || lines[len(lines)-1] != tc.try {
				t.Fatalf("error:\n%v\nwant the key %q and the line %q", err, tc.key, tc.try)
			}
		})
	}
	// An old lock that still holds the answer evaluates it as before.
	got, err := FileSpec{When: "frontend_mode == 'node'"}.Matches(map[string]any{"frontend_mode": "node"})
	if err != nil || !got {
		t.Fatalf("got %v, %v", got, err)
	}
	// A removed key with a wrong type keeps the type error and its Try line.
	_, err = FileSpec{When: "frontend_mode"}.Matches(map[string]any{"frontend_mode": "node"})
	if err == nil || !strings.HasSuffix(err.Error(), declared) {
		t.Fatalf("error: %v", err)
	}
}
