package crypt

import (
	"encoding/base64"
	"strings"
	"testing"
)

// testKey returns a fixed test key in the format of DATA_KEYS. Each seed gives other bytes.
func testKey(seed byte) string {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = seed*31 + byte(i)*7 + 1
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func mustParse(t *testing.T, value string) *Keyring {
	t.Helper()
	k, err := Parse(value)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return k
}

func testContext() Context {
	return Context{Table: "accounts", Column: "token", TenantID: 7, Row: "provider:acct-1"}
}

func hasTry(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("error is nil, want an error with a Try: line")
	}
	if !strings.Contains(err.Error(), "\nTry: ") {
		t.Errorf("error has no Try: line: %q", err)
	}
}
