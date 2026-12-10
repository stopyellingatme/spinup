package crypt

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/config"
)

func TestParseOneEntry(t *testing.T) {
	k := mustParse(t, "k1:"+testKey(1))
	if k.Primary() != "k1" || !slices.Equal(k.IDs(), []string{"k1"}) {
		t.Fatalf("Primary = %q, IDs = %q", k.Primary(), k.IDs())
	}
}

func TestParseTwoEntriesFirstIsPrimary(t *testing.T) {
	k := mustParse(t, " k2:"+testKey(2)+" , k1:"+testKey(1)+" ")
	if k.Primary() != "k2" || !slices.Equal(k.IDs(), []string{"k2", "k1"}) {
		t.Fatalf("Primary = %q, IDs = %q", k.Primary(), k.IDs())
	}
	ids := k.IDs()
	ids[0] = "changed"
	if k.Primary() != "k2" || k.IDs()[0] != "k2" {
		t.Fatal("IDs returns the internal slice")
	}
}

func TestParseRefusals(t *testing.T) {
	same := base64.StdEncoding.EncodeToString(make([]byte, 32))
	short := base64.StdEncoding.EncodeToString(make([]byte, 16))
	var many []string
	for i := range 17 {
		many = append(many, "k"+string(rune('a'+i))+":"+testKey(byte(i+1)))
	}
	cases := []struct {
		name, value, want string
	}{
		{"empty", "", "no entry"},
		{"spaces", "   ", "no entry"},
		{"over 16", strings.Join(many, ","), "more than 16"},
		{"empty entry", "k1:" + testKey(1) + ",", "entry 2"},
		{"no colon", testKey(1), "entry 1"},
		{"bad id", "K1:" + testKey(1), "entry 1"},
		{"long id", "k1234567890123456:" + testKey(1), "entry 1"},
		{"empty id", ":" + testKey(1), "entry 1"},
		{"id with dot", "k.1:" + testKey(1), "entry 1"},
		{"id two times", "k1:" + testKey(1) + ",k1:" + testKey(2), "entry 2"},
		{"no decode", "k1:" + strings.Repeat("!", 44), "entry 1"},
		{"no padding", "k1:" + strings.TrimRight(testKey(1), "="), "entry 1"},
		{"url alphabet", "k1:" + base64.URLEncoding.EncodeToString(slices.Repeat([]byte{0xfb, 0xff, 0xfe, 0x01}, 8)), "entry 1"},
		{"short key", "k1:" + short, "entry 1"},
		{"same key two times", "k1:" + testKey(3) + ",k2:" + testKey(3), "entry 2"},
		{"all same byte", "k1:" + same, "entry 1"},
		{"line feed in key", "k1:" + testKey(1)[:20] + "\n" + testKey(1)[20:], "entry 1"},
		{"carriage return in key", "k1:" + testKey(1)[:20] + "\r" + testKey(1)[20:], "entry 1"},
		{"line break in second key", "k1:" + testKey(1) + ",k2:" + testKey(2)[:10] + "\r\n" + testKey(2)[10:], "entry 2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			k, err := Parse(c.value)
			if k != nil {
				t.Fatal("Parse returned a keyring for a value that it refuses")
			}
			hasTry(t, err)
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %q does not hold %q", err, c.want)
			}
			if !strings.Contains(err.Error(), "DATA_KEYS") {
				t.Errorf("error %q does not name DATA_KEYS", err)
			}
			for _, entry := range strings.Split(c.value, ",") {
				_, key, ok := strings.Cut(strings.TrimSpace(entry), ":")
				if !ok {
					key = strings.TrimSpace(entry)
				}
				if len(key) >= 8 && strings.Contains(err.Error(), key[:8]) {
					t.Errorf("error %q holds a part of a key", err)
				}
			}
		})
	}
}

func TestLoad(t *testing.T) {
	devBytes := sha256.Sum256([]byte("spinup dev data key, not a secret"))
	devKey := base64.StdEncoding.EncodeToString(devBytes[:])
	good := "k1:" + testKey(1)
	cases := []struct {
		name, env, value string
		wantIDs          []string
		wantErr          error
		wantText         string
	}{
		{"production empty", "production", "", nil, ErrNoKeys, ""},
		{"empty env is production", "", "", nil, ErrNoKeys, ""},
		{"staging empty", "staging", "", nil, ErrNoKeys, ""},
		{"dev empty", "dev", "", []string{"dev"}, nil, ""},
		{"production set", "production", good, []string{"k1"}, nil, ""},
		{"dev set", "dev", good, []string{"k1"}, nil, ""},
		{"production id dev", "production", "dev:" + testKey(2), nil, nil, "entry 1"},
		{"staging dev key bytes", "staging", good + ",k9:" + devKey, nil, nil, "entry 2"},
		{"dev allows dev key", "dev", "dev:" + devKey, []string{"dev"}, nil, ""},
		{"production bad value", "production", "k1", nil, nil, "entry 1"},
		{"dev bad value", "dev", "k1", nil, nil, "entry 1"},
		{"staging bad value", "staging", "k1:short", nil, nil, "entry 1"},
		{"production white space", "production", "   ", nil, nil, "no entry"},
		{"staging white space", "staging", "\t", nil, nil, "no entry"},
		{"dev white space", "dev", " \n ", nil, nil, "no entry"},
		{"dev padded list", "dev", " " + good + " \n", []string{"k1"}, nil, ""},
		{"production padded list", "production", "\n" + good + "\n", []string{"k1"}, nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			k, err := Load(config.Base{Env: c.env}, Env{Keys: c.value})
			switch {
			case c.wantIDs != nil:
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				if !slices.Equal(k.IDs(), c.wantIDs) {
					t.Fatalf("IDs = %q, want %q", k.IDs(), c.wantIDs)
				}
			case c.wantErr != nil:
				if k != nil || !errors.Is(err, c.wantErr) {
					t.Fatalf("Load = %v, %v, want nil and %v", k, err, c.wantErr)
				}
				hasTry(t, err)
			default:
				if k != nil {
					t.Fatal("Load returned a keyring for a value that it refuses")
				}
				hasTry(t, err)
				if errors.Is(err, ErrNoKeys) || !strings.Contains(err.Error(), c.wantText) {
					t.Fatalf("error %q, want a refusal with %q", err, c.wantText)
				}
				if strings.Contains(err.Error(), devKey[:8]) || strings.Contains(err.Error(), testKey(1)[:8]) {
					t.Fatalf("error %q holds a part of a key", err)
				}
			}
		})
	}
}

func TestDevKeyOpensInDevOnly(t *testing.T) {
	dev, err := Load(config.Base{Env: "dev"}, Env{})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := dev.Seal(testContext(), []byte("dev value"))
	if err != nil {
		t.Fatal(err)
	}
	again, err := Load(config.Base{Env: "dev"}, Env{})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := again.Open(testContext(), sealed); err != nil || string(got) != "dev value" {
		t.Fatalf("a dev value does not open after a new Load: %q, %v", got, err)
	}
	prod, err := Load(config.Base{Env: "production"}, Env{Keys: "k1:" + testKey(1)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := prod.Open(testContext(), sealed); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("Open of a dev value in production = %v, want ErrUnknownKey", err)
	}
}

// TestKeyBytesCompareInConstantTime proves that no code of the package compares
// bytes with a function of the package bytes. A compare of key bytes uses
// subtle.ConstantTimeCompare.
func TestKeyBytesCompareInConstantTime(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "bytes" {
				switch sel.Sel.Name {
				case "Equal", "Compare", "Count", "HasPrefix", "Index":
					t.Errorf("%s: bytes.%s compares bytes in a time that depends on the bytes. Use subtle.ConstantTimeCompare", fset.Position(sel.Pos()), sel.Sel.Name)
				}
			}
			return true
		})
	}
}
