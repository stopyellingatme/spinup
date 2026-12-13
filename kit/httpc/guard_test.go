package httpc

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"testing"
)

func TestPublicAddress(t *testing.T) {
	for _, tc := range []struct {
		ip     string
		public bool
	}{
		{"8.8.8.8", true}, {"1.0.0.1", true}, {"2606:4700:4700::1111", true},
		{"::ffff:8.8.8.8", true}, {"127.0.0.1", false}, {"::1", false},
		{"10.0.0.1", false}, {"172.16.0.1", false}, {"192.168.0.1", false},
		{"fc00::1", false}, {"169.254.1.1", false}, {"fe80::1", false},
		{"100.64.0.1", false}, {"0.1.2.3", false}, {"0.0.0.0", false}, {"::", false},
		{"224.0.0.1", false}, {"ff02::1", false}, {"255.255.255.255", false},
		{"192.0.0.1", false}, {"198.18.0.1", false}, {"198.19.255.255", false},
		{"192.0.2.1", false}, {"198.51.100.1", false}, {"203.0.113.1", false},
		{"2001:db8::1", false}, {"240.0.0.1", false}, {"::ffff:192.168.1.1", false},
		{"64:ff9b::a00:1", false}, {"2002:a00:1::1", false}, {"2001:0:a00:1::1", false},
		{"fec0::1", false}, {"100::1", false},
	} {
		t.Run(tc.ip, func(t *testing.T) {
			if got := publicAddress(netip.MustParseAddr(tc.ip)); got != tc.public {
				t.Fatalf("public = %t, want %t", got, tc.public)
			}
		})
	}
}

func TestDialGuard(t *testing.T) {
	for _, tc := range []struct {
		base, address string
		allowed       bool
	}{
		{"https://example.com", "127.0.0.1:1", false},
		{"https://example.com", "10.0.0.1:1", false},
		{"http://localhost", "8.8.8.8:1", false},
		{"http://localhost", "127.0.0.1:1", true},
		{"http://[::1]", "[::1]:1", true},
		{"https://example.com", "8.8.8.8:1", true},
	} {
		t.Run(tc.base+tc.address, func(t *testing.T) {
			base, err := parseBase(tc.base)
			if err != nil {
				t.Fatal(err)
			}
			err = dialControl(base)("tcp", tc.address, syscall.RawConn(nil))
			if (err == nil) != tc.allowed {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestRefusedDialIsNotRetried(t *testing.T) {
	c, err := New(Options{Name: "sample", BaseURL: "https://10.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	err = Retry(context.Background(), 3, Backoff{Rand: func() float64 { return 0 }}, func(ctx context.Context, _ int) (bool, error) {
		calls++
		_, err := c.Do(ctx, Request{Method: http.MethodGet, Path: "/items", Query: url.Values{"secret": {"private-value"}}})
		return true, err
	})
	if calls != 1 || err == nil {
		t.Fatalf("calls = %d, error = %v", calls, err)
	}
	for _, s := range []string{"sample", "not public", "\nTry:"} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("missing %q: %v", s, err)
		}
	}
	if strings.Contains(err.Error(), "private-value") {
		t.Fatal(err)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatalf("temporary error: %v", err)
	}
}
