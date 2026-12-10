package crypt

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestSealOpenRoundTrip(t *testing.T) {
	k := mustParse(t, "k1:"+testKey(1))
	for _, plain := range [][]byte{[]byte("a token value"), {}, nil, bytes.Repeat([]byte{0}, 65536)} {
		sealed, err := k.Seal(testContext(), plain)
		if err != nil {
			t.Fatalf("Seal (%d bytes): %v", len(plain), err)
		}
		parts := strings.Split(sealed, ".")
		if len(parts) != 3 || parts[0] != "sc1" || parts[1] != "k1" {
			t.Fatalf("value %q does not have the form sc1.k1.<data>", sealed)
		}
		data, err := base64.RawURLEncoding.DecodeString(parts[2])
		if err != nil || len(data) != 12+len(plain)+16 {
			t.Fatalf("data has %d bytes, %v, want %d", len(data), err, 12+len(plain)+16)
		}
		got, err := k.Open(testContext(), sealed)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("Open = %d bytes, %v", len(got), err)
		}
	}
}

func TestSealTwoTimesDiffers(t *testing.T) {
	k := mustParse(t, "k1:"+testKey(1))
	a, err := k.Seal(testContext(), []byte("same"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := k.Seal(testContext(), []byte("same"))
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("two seals of one plaintext are equal")
	}
}

func TestSealLimit(t *testing.T) {
	k := mustParse(t, "k1:"+testKey(1))
	_, err := k.Seal(testContext(), make([]byte, 65537))
	hasTry(t, err)
	if !strings.Contains(err.Error(), "65536") {
		t.Fatalf("error %q does not name the limit", err)
	}
}

func badContexts() map[string]Context {
	long := strings.Repeat("a", 64)
	return map[string]Context{
		"empty table":    {Column: "token", Row: "1"},
		"upper table":    {Table: "Accounts", Column: "token", Row: "1"},
		"long table":     {Table: long, Column: "token", Row: "1"},
		"table with dot": {Table: "public.accounts", Column: "token", Row: "1"},
		"digit first":    {Table: "1accounts", Column: "token", Row: "1"},
		"empty column":   {Table: "accounts", Row: "1"},
		"column zero":    {Table: "accounts", Column: "tok\x00en", Row: "1"},
		"empty row":      {Table: "accounts", Column: "token"},
		"long row":       {Table: "accounts", Column: "token", Row: strings.Repeat("r", 501)},
		"row zero byte":  {Table: "accounts", Column: "token", Row: "a\x00b"},
		"tenant below 0": {Table: "accounts", Column: "token", TenantID: -1, Row: "1"},
	}
}

func TestContextRules(t *testing.T) {
	k := mustParse(t, "k1:"+testKey(1))
	good, err := k.Seal(testContext(), []byte("v"))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range badContexts() {
		t.Run(name, func(t *testing.T) {
			_, err := k.Seal(c, []byte("v"))
			hasTry(t, err)
			if errors.Is(err, ErrOpen) {
				t.Errorf("Seal error %q wraps ErrOpen", err)
			}
			_, err = k.Open(c, good)
			hasTry(t, err)
			if c.Row != "" && strings.Contains(err.Error(), c.Row) {
				t.Errorf("error %q holds the Row", err)
			}
		})
	}
	// The edges of the rules are valid.
	edge := Context{Table: "_" + strings.Repeat("a", 62), Column: "c_9", Row: strings.Repeat("r", 500)}
	if _, err := k.Seal(edge, nil); err != nil {
		t.Fatalf("Seal at the edges of the rules: %v", err)
	}
}

func TestBinding(t *testing.T) {
	k := mustParse(t, "k1:"+testKey(1))
	base := testContext()
	sealed, err := k.Seal(base, []byte("bound"))
	if err != nil {
		t.Fatal(err)
	}
	moved := map[string]Context{}
	c := base
	c.Table = "accounts2"
	moved["table"] = c
	c = base
	c.Column = "token2"
	moved["column"] = c
	c = base
	c.TenantID = 8
	moved["tenant"] = c
	c = base
	c.TenantID = 0
	moved["no tenant"] = c
	c = base
	c.Row = "provider:acct-2"
	moved["row"] = c
	// A shift of a field border gives other associated data.
	moved["border"] = Context{Table: "accounts", Column: "token", TenantID: 7, Row: "provider:acct-1 "}
	for name, c := range moved {
		if _, err := k.Open(c, sealed); !errors.Is(err, ErrOpen) {
			t.Errorf("%s: Open = %v, want ErrOpen", name, err)
		}
	}
	if aad(Context{Table: "ab", Column: "c", Row: "1"}) == aad(Context{Table: "a", Column: "bc", Row: "1"}) {
		t.Fatal("two places give the same associated data")
	}
	if got := aad(base); got != "sc1\x00accounts\x00token\x007\x00provider:acct-1" {
		t.Fatalf("associated data = %q", got)
	}
}

func TestChangedBytes(t *testing.T) {
	k := mustParse(t, "k1:"+testKey(1)+",k2:"+testKey(2))
	sealed, err := k.Seal(testContext(), []byte("tamper"))
	if err != nil {
		t.Fatal(err)
	}
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.:"
	for i := range len(sealed) {
		for _, r := range []byte{alphabet[i%len(alphabet)], alphabet[(i+7)%len(alphabet)]} {
			if r == sealed[i] {
				continue
			}
			changed := sealed[:i] + string(r) + sealed[i+1:]
			_, err := k.Open(testContext(), changed)
			if !errors.Is(err, ErrOpen) && !errors.Is(err, ErrUnknownKey) {
				t.Fatalf("byte %d changed to %q: Open = %v", i, r, err)
			}
		}
	}
}

func TestFormatErrors(t *testing.T) {
	k := mustParse(t, "k1:"+testKey(1))
	sealed, err := k.Seal(testContext(), []byte("v"))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(sealed, ".")
	for name, value := range map[string]string{
		"other version": "sc2." + parts[1] + "." + parts[2],
		"no version":    parts[1] + "." + parts[2],
		"no data":       "sc1." + parts[1] + ".",
		"no id":         "sc1.." + parts[2],
		"one part":      "sc1",
		"four parts":    sealed + ".x",
		"empty":         "",
		"short data":    "sc1.k1." + base64.RawURLEncoding.EncodeToString(make([]byte, 27)),
		"padded data":   "sc1.k1." + parts[2] + "==",
		"trailing LF":   sealed + "\n",
		"trailing CRLF": sealed + "\r\n",
		"leading LF":    "\n" + sealed,
		"LF in data":    "sc1.k1." + parts[2][:10] + "\n" + parts[2][10:],
		"CR in data":    "sc1.k1." + parts[2][:10] + "\r" + parts[2][10:],
	} {
		if _, err := k.Open(testContext(), value); !errors.Is(err, ErrOpen) {
			t.Errorf("%s: Open = %v, want ErrOpen", name, err)
		} else {
			hasTry(t, err)
		}
		if _, _, err := k.Reseal(testContext(), value); !errors.Is(err, ErrOpen) {
			t.Errorf("%s: Reseal = %v, want ErrOpen", name, err)
		}
	}
	if _, err := KeyID("sc2.k1.abc"); !errors.Is(err, ErrOpen) {
		t.Fatalf("KeyID of another version = %v, want ErrOpen", err)
	}
}

func TestRotationOfTheList(t *testing.T) {
	old := mustParse(t, "k1:"+testKey(1))
	sealed, err := old.Seal(testContext(), []byte("rotate me"))
	if err != nil {
		t.Fatal(err)
	}
	if id, err := KeyID(sealed); err != nil || id != "k1" {
		t.Fatalf("KeyID = %q, %v", id, err)
	}
	both := mustParse(t, "k2:"+testKey(2)+",k1:"+testKey(1))
	if got, err := both.Open(testContext(), sealed); err != nil || string(got) != "rotate me" {
		t.Fatalf("Open with k2,k1 = %q, %v", got, err)
	}
	out, changed, err := both.Reseal(testContext(), sealed)
	if err != nil || !changed {
		t.Fatalf("Reseal = %v, %v", changed, err)
	}
	if id, _ := KeyID(out); id != "k2" {
		t.Fatalf("Reseal gave key ID %q, want k2", id)
	}
	again, changed, err := both.Reseal(testContext(), out)
	if err != nil || changed || again != out {
		t.Fatalf("second Reseal = %v, %v, same value %v", changed, err, again == out)
	}
	if got, err := both.Open(testContext(), out); err != nil || string(got) != "rotate me" {
		t.Fatalf("Open of the resealed value = %q, %v", got, err)
	}
	onlyNew := mustParse(t, "k2:"+testKey(2))
	_, err = onlyNew.Open(testContext(), sealed)
	if !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("Open with k2 only = %v, want ErrUnknownKey", err)
	}
	hasTry(t, err)
	if !strings.Contains(err.Error(), "k1") {
		t.Errorf("error %q does not name the key ID", err)
	}
	if _, _, err := onlyNew.Reseal(testContext(), sealed); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("Reseal with k2 only = %v, want ErrUnknownKey", err)
	}
	// Reseal checks a value of the primary key too.
	damaged := out[:len(out)-2] + "AA"
	if damaged == out {
		damaged = out[:len(out)-2] + "BA"
	}
	if _, _, err := both.Reseal(testContext(), damaged); !errors.Is(err, ErrOpen) {
		t.Fatalf("Reseal of a damaged value = %v, want ErrOpen", err)
	}
}

func TestNilKeyring(t *testing.T) {
	var k *Keyring
	if _, err := k.Seal(testContext(), []byte("v")); !errors.Is(err, ErrNoKeys) {
		t.Fatalf("Seal = %v", err)
	} else {
		hasTry(t, err)
	}
	if _, err := k.Open(testContext(), "sc1.k1.AAAA"); !errors.Is(err, ErrNoKeys) {
		t.Fatalf("Open = %v", err)
	}
	if _, _, err := k.Reseal(testContext(), "sc1.k1.AAAA"); !errors.Is(err, ErrNoKeys) {
		t.Fatalf("Reseal = %v", err)
	}
	if k.Primary() != "" || k.IDs() != nil {
		t.Fatalf("Primary = %q, IDs = %v", k.Primary(), k.IDs())
	}
	_ = k.String()
	_ = k.GoString()
	_ = k.LogValue()
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%d"} {
		if got := fmt.Sprintf(verb, k); got != "<nil>" {
			t.Errorf("%s of a nil keyring = %q, want <nil>", verb, got)
		}
	}
	if got := fmt.Sprint(Keyring{}); got != "crypt.Keyring(none)" {
		t.Errorf("format of a zero Keyring = %q", got)
	}
}
