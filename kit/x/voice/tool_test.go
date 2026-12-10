package voice_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/voice"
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
	_, err := voice.ToolHandler(nil, nil, nil, map[string]voice.Tool{"lookup_order": nil})
	wantTry(t, err)
	_, err = voice.ToolHandler(nil, nil, nil, map[string]voice.Tool{"lookup_order": okTool})
	wantTry(t, err)
}

func okTool(_ context.Context, _ int64, _ voice.ToolCall) (map[string]any, error) { return nil, nil }
