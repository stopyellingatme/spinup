// Package webhookstest gives a test source and test helpers to the tests of the
// kit and of an app (ADR 0044 section 14). Each payload of a test is synthetic.
//
//	src := webhookstest.Source("test", "secret")
//	m, _ := webhooks.New(pool, []webhooks.Binding{{Source: src, Resolver: resolve, Default: handle}}, webhooks.WithJobs(client))
//	w := webhookstest.Post(t, m, "test", "secret", []byte(`{"type":"item_created","id":"evt_1"}`))
//	n := webhookstest.Run(t, m)
//	ok := webhookstest.RunOnly(t, m, id)
package webhookstest

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/webhooks"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/internal/runhook"
)

// Header is the header of the signature of the test source.
const Header = "X-Test-Signature"

// Source is a webhooks.Source with an HMAC-SHA256 signature over the body, in the header X-Test-Signature.
// The body is JSON with the fields "type" and "id". The key is the id.
func Source(name, secret string) webhooks.Source {
	return source{name: name, secret: secret}
}

type source struct{ name, secret string }

func (s source) Name() string { return s.name }

func (s source) Verify(req webhooks.Request) error {
	got := req.Header.Get(Header)
	if got == "" || !hmac.Equal([]byte(got), []byte(Sign(s.secret, req.Body))) {
		return webhooks.ErrSignature
	}
	return nil
}

func (s source) Meta(body []byte) (webhooks.Meta, error) {
	var in struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	}
	if err := webhooks.DecodeJSON(body, &in); err != nil {
		return webhooks.Meta{}, err
	}
	if in.ID == "" {
		return webhooks.Meta{}, errors.New("webhookstest: the body has no id")
	}
	return webhooks.Meta{Type: in.Type, Key: in.ID}, nil
}

// Sign returns the header value for body.
func Sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Post sends a signed body to h on the route of the source and returns the answer.
// h is the module itself, or a handler that mounts it, such as the handler of an app.
func Post(t testing.TB, h http.Handler, source, secret string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	if m, ok := h.(*webhooks.Module); ok {
		mux := http.NewServeMux()
		mux.Handle(webhooks.Pattern, m)
		h = mux
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/webhooks/"+source, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(Header, Sign(secret, body))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// Run works each pending event of the module with no worker process, and returns the number.
// It works each event one time, in the order of the IDs. A failed try counts.
// The job rows of River stay as they are.
func Run(t testing.TB, m *webhooks.Module) int {
	t.Helper()
	n, err := runhook.Pending(t.Context(), m)
	if err != nil {
		t.Fatalf("webhookstest: work the pending events: %v\nTry: apply the kit migration 00019 to the test database", err)
	}
	return n
}

// RunOnly works the pending event id of the module one time, with no worker process.
// Each other pending event stays pending. It reports false when the event is not pending.
// A failed try counts. The job rows of River stay as they are.
func RunOnly(t testing.TB, m *webhooks.Module, id int64) bool {
	t.Helper()
	ok, err := runhook.One(t.Context(), m, id)
	if err != nil {
		t.Fatalf("webhookstest: work the event %d: %v\nTry: apply the kit migration 00019 to the test database", id, err)
	}
	return ok
}
