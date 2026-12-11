package voice

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/app"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

type limitCaller struct{ jsonCaller }

func (limitCaller) VerifyTool(r webhooks.Request) error {
	if r.Header.Get("X-Test-Signature") != "valid" {
		return webhooks.ErrSignature
	}
	return nil
}
func (limitCaller) ParseTool([]byte) (ToolCall, error) { return ToolCall{Name: "sample"}, nil }

func TestToolPublicFailureLimit(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	// An unknown tool stops after verification, before the database query.
	h := &toolHandler{caller: limitCaller{}, logger: logger, now: time.Now}
	a := app.New(app.WithLogger(logger), app.WithPublicTrustedProxies("none"), app.WithPublicRoute(ToolPattern, h, app.PublicRateLimit("webhook")))
	send := func(valid bool, want int) {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://app.example.com/api/voice/tools/sample", strings.NewReader(`{}`))
		r.RemoteAddr = "127.0.0.1:1234"
		if valid {
			r.Header.Set("X-Test-Signature", "valid")
		}
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("valid=%v status=%d want=%d: %s", valid, w.Code, want, w.Body)
		}
	}
	for range 1000 {
		send(true, 404)
	}
	for range 20 {
		send(false, 400)
	}
	send(false, 429)
	for range 1000 {
		send(true, 404)
	}
}
