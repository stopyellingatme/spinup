package connect_test

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/connect"
)

// The markers of ADR 0049 section 15.2.
const (
	markAccess  = "MARKER-A-"
	markRefresh = "MARKER-R-"
	markCode    = "MARKER-C-"
	markState   = "MARKERSTATE"
)

var tokenMarkers = []string{markAccess, markRefresh, markCode}

func unmark(s string) string {
	for _, m := range tokenMarkers {
		s = strings.ReplaceAll(s, m, "")
	}
	return s
}

// markTransport puts a marker in front of each token of a token answer, and takes it out of
// each request, so the fake sees its own values and the service sees marked values.
type markTransport struct{ next http.RoundTripper }

func (m markTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if r.Body != nil {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		data = []byte(unmark(string(data)))
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(data)), int64(len(data))
	}
	if h := r.Header.Get("Authorization"); h != "" {
		r.Header.Set("Authorization", unmark(h))
	}
	res, err := m.next.RoundTrip(r)
	if err != nil || r.URL.Path != "/token" {
		return res, err
	}
	data, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil {
		return nil, err
	}
	text := strings.ReplaceAll(string(data), `"fake-access-`, `"`+markAccess+`fake-access-`)
	text = strings.ReplaceAll(text, `"fake-refresh-`, `"`+markRefresh+`fake-refresh-`)
	res.Body, res.ContentLength = io.NopCloser(strings.NewReader(text)), int64(len(text))
	res.Header.Del("Content-Length")
	return res, nil
}

// TestMarkers covers the marker test of ADR 0049 section 15.2.
func TestMarkers(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{opts: []connect.Option{connect.WithAudit()}, providers: func(f *fixture) []connect.Provider {
		o := genericOptions("calendar", f.fake)
		o.Transport = markTransport{next: f.fake.Transport()}
		return []connect.Provider{f.generic(o)}
	}})
	ctx := t.Context()
	admin := f.tt.AdminA
	stateText := markState + strings.Repeat("x", 31) + "A"
	stateBytes, err := base64.RawURLEncoding.Strict().DecodeString(stateText)
	if err != nil || len(stateBytes) != 32 {
		t.Fatalf("the state marker: %v", err)
	}

	var (
		answers   []string // each route answer and each Location, with no start answer
		errTexts  []string
		stateRows []string
	)
	record := func(w *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		answers = append(answers, w.Body.String(), w.Header().Get("Location"))
		return w
	}
	addErr := func(err error) {
		if err != nil {
			errTexts = append(errTexts, err.Error())
		}
	}
	// start runs the start route with the state marker and returns the authorize URL.
	start := func() string {
		t.Helper()
		connect.SetRandom(f.svc, io.MultiReader(bytes.NewReader(stateBytes), rand.Reader))
		w := f.do(&admin, "POST", connect.SessionPrefix+"calendar/start")
		expectStatus(t, w, http.StatusOK)
		var out struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.URL, "state="+stateText) {
			t.Fatalf("the start answer has no state: %s", w.Body)
		}
		var rows []string
		r, err := f.pool.Query(ctx, `SELECT row_to_json(s)::text FROM connect_states s`)
		if err != nil {
			t.Fatal(err)
		}
		for r.Next() {
			var s string
			_ = r.Scan(&s)
			rows = append(rows, s)
		}
		r.Close()
		stateRows = append(stateRows, rows...)
		return out.URL
	}
	// callback sends the redirect URL with a marker in the code.
	callback := func(authURL string) url.Values {
		t.Helper()
		redirect, err := f.fake.Approve(authURL, "fake-account-1")
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(redirect)
		q := u.Query()
		q.Set("code", markCode+q.Get("code"))
		u.RawQuery = q.Encode()
		w := record(f.callback(&admin, u.String()))
		return f.location(w)
	}

	// A connect.
	authURL := start()
	if q := callback(authURL); q.Get("connected") != "calendar" {
		t.Fatalf("the callback: %v", q)
	}
	id := f.connectionID(f.tt.TenantA, "calendar", "fake-account-1")
	r := f.row(id)
	if !strings.HasPrefix(f.open(r, "access_token", r.Access), markAccess) || !strings.HasPrefix(f.open(r, "refresh_token", r.Refresh), markRefresh) {
		t.Fatal("the stored tokens hold no marker, so the test proves nothing")
	}
	// The same state again, and a failed exchange.
	if q := callback(authURL); q.Get("connect_error") != "state" {
		t.Errorf("a used state: %v", q)
	}
	f.fake.FailNext("/token", 400, "invalid_grant")
	if q := callback(start()); q.Get("connect_error") != "exchange" {
		t.Errorf("a failed exchange: %v", q)
	}
	// A reconnect.
	if q := callback(start()); q.Get("connected") != "calendar" {
		t.Errorf("a reconnect: %v", q)
	}
	// A refresh, a failed refresh, and a Renew.
	f.clock.Add(time.Hour)
	tok, err := f.svc.Token(ctx, f.tt.TenantA, id)
	if err != nil || !strings.HasPrefix(tok, markAccess) {
		t.Fatalf("Token = %v", err)
	}
	f.clock.Add(time.Hour)
	f.fake.FailNext("/token", 500, "server_error")
	_, err = f.svc.Token(ctx, f.tt.TenantA, id)
	addErr(err)
	f.clock.Add(time.Minute)
	_, err = f.svc.Renew(ctx, f.tt.TenantA, id, tok)
	addErr(err)
	// A removal with a failed revoke call.
	f.fake.FailNext("/revoke", 400, "invalid_request")
	record(f.do(&admin, "DELETE", connect.SessionPrefix+"connections/"+strconv.FormatInt(id, 10)))
	// A grant that ends.
	if q := callback(start()); q.Get("connected") != "calendar" {
		t.Errorf("a new connect: %v", q)
	}
	id = f.connectionID(f.tt.TenantA, "calendar", "fake-account-1")
	f.fake.EndGrant("fake-account-1")
	f.clock.Add(2 * time.Hour)
	_, err = f.svc.Token(ctx, f.tt.TenantA, id)
	addErr(err)
	_, err = f.svc.Renew(ctx, f.tt.TenantA, id, tok)
	addErr(err)
	_, err = f.svc.Header(ctx, f.tt.TenantA, id)
	addErr(err)
	record(f.do(&admin, "GET", connect.SessionPrefix+"connections"))
	res, err := f.svc.Remove(ctx, f.tt.TenantA, id)
	addErr(err)
	if data, _ := json.Marshal(res); len(data) > 0 {
		answers = append(answers, string(data))
	}
	if len(errTexts) < 4 {
		t.Errorf("the test made %d errors, want at least 4", len(errTexts))
	}

	var events []string
	for _, e := range f.auditEvents() {
		events = append(events, e.JSON)
	}
	places := map[string][]string{
		"log":          strings.Split(f.logs.String(), "\n"),
		"error text":   errTexts,
		"route answer": answers,
		"audit event":  events,
		"state row":    stateRows,
	}
	for place, texts := range places {
		for _, text := range texts {
			for _, m := range append(tokenMarkers, markState) {
				if strings.Contains(text, m) {
					t.Errorf("the %s holds the marker %s: %s", place, m, text)
				}
			}
		}
	}
	if len(stateRows) < 4 || len(events) < 4 || !strings.Contains(f.logs.String(), "the flow failed") {
		t.Errorf("the test saw %d state rows, %d events, logs:\n%s", len(stateRows), len(events), f.logs.String())
	}
}
