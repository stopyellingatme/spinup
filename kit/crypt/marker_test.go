package crypt

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/config"
)

// TestMarker proves ADR 0048 sections 9.1 and 9.2: no error and no format of a
// keyring or an env holds a plaintext, a key, a sealed value, or a Row.
func TestMarker(t *testing.T) {
	const marker = "MARKER-PLAINTEXT-4711"
	const row = "MARKER-ROW-0815"
	markerRaw := []byte("MARKER-KEY-BYTES-32-LONG-0123456")
	markerKey := base64.StdEncoding.EncodeToString(markerRaw)
	value := "mk:" + markerKey + ",k1:" + testKey(1)
	env := Env{Keys: value}
	k := mustParse(t, value)
	c := Context{Table: "accounts", Column: "token", TenantID: 3, Row: row}
	sealed, err := k.Seal(c, []byte(marker))
	if err != nil {
		t.Fatal(err)
	}
	forbidden := []string{marker, row, sealed, markerKey, string(markerRaw), strings.Split(sealed, ".")[2], markerKey[:12], testKey(1)[:12]}
	// The hex forms of the key text, of the key bytes, and of the marker, in lower and upper case.
	for _, text := range []string{markerKey[:12], string(markerRaw[:12]), marker, testKey(1)[:12]} {
		h := hex.EncodeToString([]byte(text))
		forbidden = append(forbidden, h, strings.ToUpper(h))
	}
	forbidden = append(forbidden, base64.RawStdEncoding.EncodeToString(markerRaw)[:12], base64.URLEncoding.EncodeToString(markerRaw)[:12])

	var outputs []string
	add := func(name string, err error) {
		if err == nil {
			t.Errorf("%s: no error", name)
			return
		}
		outputs = append(outputs, name+": "+err.Error())
	}
	// The errors of Parse and Load.
	for _, bad := range []string{markerKey, "mk:" + markerKey + ",mk:" + testKey(2), "mk:" + markerKey + ",k2:" + markerKey,
		"MK:" + markerKey, "mk:" + markerKey[:20], "mk:" + marker, "mk" + row + ":" + markerKey} {
		_, err := Parse(bad)
		add("Parse", err)
		_, err = Load(config.Base{Env: "production"}, Env{Keys: bad})
		add("Load", err)
	}
	_, err = Load(config.Base{}, Env{})
	add("Load empty", err)
	// The errors of Seal, Open, Reseal, and KeyID.
	_, err = k.Seal(c, bytes.Repeat([]byte(marker), 5000))
	add("Seal limit", err)
	for name, bad := range badContexts() {
		if bad.Row != "" {
			bad.Row += row
		}
		_, err = k.Seal(bad, []byte(marker))
		add("Seal "+name, err)
		_, err = k.Open(bad, sealed)
		add("Open "+name, err)
	}
	moved := c
	moved.TenantID = 4
	_, err = k.Open(moved, sealed)
	add("Open moved", err)
	_, _, err = k.Reseal(moved, sealed)
	add("Reseal moved", err)
	_, err = mustParse(t, "k2:"+testKey(2)).Open(c, sealed)
	add("Open unknown key", err)
	_, err = k.Open(c, sealed+marker)
	add("Open damaged", err)
	_, err = KeyID(marker)
	add("KeyID", err)
	var none *Keyring
	_, err = none.Seal(c, []byte(marker))
	add("nil Seal", err)
	_, err = none.Open(c, sealed)
	add("nil Open", err)
	_, _, err = none.Reseal(c, sealed)
	add("nil Reseal", err)
	add("Columns", (&Columns{Table: "accounts", Sealed: []string{row}, Row: "id::text"}).check())
	var out bytes.Buffer
	add("command", runCommand(context.Background(), &out, none, nil, []string{"rotate", marker}))
	add("command", runCommand(context.Background(), &out, none, nil, []string{marker}))
	outputs = append(outputs, out.String())

	// The formats of the keyring and the env.
	type wrapper struct {
		Env  Env
		Keys *Keyring
	}
	type embedEnv struct {
		Env
		N int
	}
	type embedKeys struct {
		*Keyring
		N int
	}
	type embedValue struct {
		Keyring
		N int
	}
	type deep struct {
		W wrapper
		E embedEnv
	}
	values := []any{k, *k, env, &env, wrapper{Env: env, Keys: k}, &wrapper{Env: env, Keys: k},
		embedEnv{Env: env}, &embedEnv{Env: env}, embedKeys{Keyring: k}, embedValue{Keyring: *k},
		deep{W: wrapper{Env: env, Keys: k}, E: embedEnv{Env: env}}, []Env{env}, map[string]Env{"a": env}}
	verbs := []string{"%v", "%+v", "%#v", "%s", "%q", "%d", "%x", "%X", "%T", "% x", "%#x", "%o", "%b", "%e", "%c", "%U", "%t"}
	for _, v := range values {
		for _, verb := range verbs {
			outputs = append(outputs, fmt.Sprintf(verb, v))
		}
		var text, js bytes.Buffer
		slog.New(slog.NewTextHandler(&text, nil)).Info("x", "value", v)
		slog.New(slog.NewJSONHandler(&js, nil)).Info("x", "value", v)
		outputs = append(outputs, text.String(), js.String())
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("json.Marshal(%T): %v", v, err)
		}
		outputs = append(outputs, string(raw))
	}
	if got := fmt.Sprint(k); !strings.Contains(got, "primary=mk") || !strings.Contains(got, "keys=2") {
		t.Errorf("keyring format %q does not show the key IDs", got)
	}
	if got := fmt.Sprint(env); !strings.Contains(got, "mk") {
		t.Errorf("env format %q does not show the key IDs", got)
	}
	for _, o := range outputs {
		for _, f := range forbidden {
			if strings.Contains(o, f) {
				t.Errorf("output holds %q:\n%s", f, o)
			}
		}
	}
}
