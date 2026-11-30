package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// reply is the part of a response that the tests read.
type reply struct {
	status int
	header http.Header
	body   []byte
}

func get(t *testing.T, h http.Handler, method, path string) reply {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), method, path, nil))
	return reply{status: rec.Code, header: rec.Header(), body: rec.Body.Bytes()}
}

func TestBodySizes(t *testing.T) {
	if n := len(w1Body()); n > 64 || n != W1Bytes {
		t.Fatalf("the W1 body has %d bytes, want %d and at most 64", n, W1Bytes)
	}
	for _, n := range []int{16, 100, DefaultW2Bytes} {
		b := body(n)
		if len(b) != n {
			t.Fatalf("body(%d) has %d bytes", n, len(b))
		}
		var v map[string]string
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatalf("body(%d) is not JSON: %v", n, err)
		}
	}
	if !json.Valid(w1Body()) {
		t.Fatal("the W1 body is not JSON")
	}
}

func TestRoutes(t *testing.T) {
	h := handler(w1Body(), body(DefaultW2Bytes))
	for path, want := range map[string]int{"/w1": W1Bytes, "/w2": DefaultW2Bytes} {
		r := get(t, h, http.MethodGet, path)
		if r.status != http.StatusOK || len(r.body) != want {
			t.Errorf("GET %s: status %d, %d bytes, want 200 and %d bytes", path, r.status, len(r.body), want)
		}
		if r.header.Get("Content-Length") == "" || r.header.Get("Content-Type") != "application/json" {
			t.Errorf("GET %s: headers %v", path, r.header)
		}
	}
	if r := get(t, h, http.MethodGet, "/other"); r.status != http.StatusNotFound {
		t.Errorf("GET /other: status %d, want 404", r.status)
	}
	if r := get(t, h, http.MethodPost, "/w1"); r.status != http.StatusMethodNotAllowed {
		t.Errorf("POST /w1: status %d, want 405", r.status)
	}
}
