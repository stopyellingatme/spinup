package voice_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/x/voice"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

func wantTry(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("got no error, want an error with a Try: line")
	}
	lines := strings.Split(strings.TrimRight(err.Error(), "\n"), "\n")
	if !strings.HasPrefix(lines[len(lines)-1], "Try: ") {
		t.Fatalf("error %q does not end with a Try: line", err)
	}
}

func TestToolURL(t *testing.T) {
	t.Parallel()
	got, err := voice.ToolURL("https://app.example.test", "lookup_order")
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://app.example.test/api/voice/tools/lookup_order" {
		t.Fatalf("ToolURL = %q", got)
	}
	if got, err := voice.ToolURL("http://localhost:8080", "a"); err != nil || got != "http://localhost:8080/api/voice/tools/a" {
		t.Fatalf("ToolURL = %q, %v", got, err)
	}
	for _, c := range []struct{ origin, name string }{
		{"", "lookup_order"},
		{"https://app.example.test", ""},
		{"https://app.example.test", "Lookup"},
		{"https://app.example.test", "9lookup"},
		{"https://app.example.test", "lookup-order"},
		{"https://app.example.test", "lookup/order"},
		{"https://app.example.test", "a" + strings.Repeat("b", 64)},
		{"https://app.example.test/", "lookup_order"},
		{"https://app.example.test/base", "lookup_order"},
		{"app.example.test", "lookup_order"},
		{"ftp://app.example.test", "lookup_order"},
	} {
		_, err := voice.ToolURL(c.origin, c.name)
		if err == nil {
			t.Errorf("ToolURL(%q, %q) gave no error", c.origin, c.name)
			continue
		}
		wantTry(t, err)
	}
	if _, err := voice.ToolURL("https://app.example.test", "a"+strings.Repeat("b", 63)); err != nil {
		t.Fatalf("a name of 64 bytes: %v", err)
	}
}

func TestToolHandlerRefusesName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "Lookup", "lookup-order", "9x", "a" + strings.Repeat("b", 64)} {
		_, err := voice.ToolHandler(nil, nil, nil, map[string]voice.Tool{name: okTool})
		if err == nil {
			t.Errorf("ToolHandler with the tool name %q gave no error", name)
			continue
		}
		wantTry(t, err)
		if !strings.Contains(err.Error(), "tool name") {
			t.Errorf("error %q does not name the tool name", err)
		}
	}
	_, err := voice.ToolHandler(nil, nil, nil, map[string]voice.Tool{"lookup_order": okTool})
	wantTry(t, err)
}

// TestToolHandlerRefusesNilTool gives valid other dependencies, so only the
// check of the nil tool can refuse the handler.
func TestToolHandlerRefusesNilTool(t *testing.T) {
	t.Parallel()
	// pgxpool.New makes no connection, so the pool needs no database.
	pool, err := pgxpool.New(t.Context(), "postgres://user@127.0.0.1:1/none")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	resolve := func(context.Context, pgx.Tx, string) (int64, error) { return 1, nil }
	if _, err := voice.ToolHandler(stubCaller{}, pool, resolve, map[string]voice.Tool{"lookup_order": okTool}); err != nil {
		t.Fatalf("the valid dependencies gave an error: %v", err)
	}
	_, err = voice.ToolHandler(stubCaller{}, pool, resolve, map[string]voice.Tool{"lookup_order": okTool, "find_slot": nil})
	wantTry(t, err)
	if !strings.Contains(err.Error(), `the tool "find_slot" is nil`) {
		t.Fatalf("error %q does not name the nil tool", err)
	}
}

// stubCaller is a ToolCaller that the constructor accepts.
type stubCaller struct{}

func (stubCaller) VerifyTool(webhooks.Request) error               { return nil }
func (stubCaller) ParseTool([]byte) (voice.ToolCall, error)        { return voice.ToolCall{}, nil }
func (stubCaller) EncodeToolResult(map[string]any) ([]byte, error) { return []byte(`{}`), nil }

func okTool(_ context.Context, _ int64, _ voice.ToolCall) (map[string]any, error) { return nil, nil }
