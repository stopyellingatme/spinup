package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPostBody(t *testing.T) {
	for _, tc := range []struct{ name, rate, contentType string }{
		{"closed", "0", "application/json"},
		{"open", "200", "application/json"},
		{"custom", "0", "application/custom"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const body = `{"email":"user","password":"password"}`
			var bad atomic.Int64
			var seen atomic.Int64
			srv := startTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, err := io.ReadAll(r.Body)
				if err != nil || r.Method != http.MethodPost || string(b) != body || r.Header.Get("Content-Type") != tc.contentType {
					bad.Add(1)
				}
				seen.Add(1)
				_, _ = w.Write([]byte("ok"))
			}))
			defer srv.Close()
			path := filepath.Join(t.TempDir(), "body.json")
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			args := []string{"-url", srv.URL, "-n", "20", "-c", "2", "-rate", tc.rate, "-method", "POST", "-body-file", path}
			if tc.name == "custom" {
				args = append(args, "-header", "content-type: application/custom")
			}
			cfg, err := parseFlags(args, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			res := Run(context.Background(), cfg)
			if res.Errors != 0 || res.Requests != 20 || seen.Load() != 20 || bad.Load() != 0 {
				t.Fatalf("result = %+v, seen = %d, bad = %d", res, seen.Load(), bad.Load())
			}
			data, err := json.Marshal(res)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if got["method"] != "POST" || got["body_bytes"] != float64(len(body)) {
				t.Fatalf("output = %s", data)
			}
		})
	}
}

func TestBodyFileError(t *testing.T) {
	_, err := parseFlags([]string{"-url", "http://localhost", "-n", "1", "-body-file", filepath.Join(t.TempDir(), "absent")}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "Try:") {
		t.Fatalf("error = %v", err)
	}
}
