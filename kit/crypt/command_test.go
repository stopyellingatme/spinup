package crypt

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

type fakeRotator struct {
	name            string
	counts          map[string]int64
	changed, failed int64
	err             error
	sawKeys         *Keyring
}

func (f *fakeRotator) Name() string { return f.name }
func (f *fakeRotator) Count(context.Context) (map[string]int64, error) {
	return f.counts, f.err
}
func (f *fakeRotator) Rotate(ctx context.Context, k *Keyring) (int64, int64, error) {
	f.sawKeys = k
	if f.failed > 0 {
		report(ctx, "%s row 9, column token: the value does not open", f.name)
	}
	return f.changed, f.failed, f.err
}

func command(t *testing.T, k *Keyring, rotators []Rotator, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := runCommand(t.Context(), &out, k, rotators, args)
	return out.String(), err
}

func TestCommandStatus(t *testing.T) {
	k := mustParse(t, "k2:"+testKey(2)+",k1:"+testKey(1))
	rs := []Rotator{
		&fakeRotator{name: "connect", counts: map[string]int64{"k1": 3, "k2": 5, "k0": 1, "": 2}},
		&fakeRotator{name: "app", counts: map[string]int64{}},
	}
	out, err := command(t, k, rs, "status")
	if err != nil {
		t.Fatal(err)
	}
	want := "primary key: k2\n" +
		"connect k2: 5\n" +
		"connect k1: 3\n" +
		"connect k0: 1 (not in DATA_KEYS)\n" +
		"connect (not sealed): 2\n" +
		"app k2: 0\n" +
		"app k1: 0\n"
	if out != want {
		t.Fatalf("output =\n%s\nwant\n%s", out, want)
	}
}

func TestCommandStatusNoKeys(t *testing.T) {
	rs := []Rotator{
		&fakeRotator{name: "connect", counts: map[string]int64{"k1": 3, "k0": 1}},
		&fakeRotator{name: "app", counts: map[string]int64{}},
	}
	out, err := command(t, nil, rs, "status")
	if err != nil {
		t.Fatal(err)
	}
	want := "primary key: none (DATA_KEYS is not set)\n" +
		"connect k0: 1\n" +
		"connect k1: 3\n" +
		"app: no values\n"
	if out != want {
		t.Fatalf("output =\n%s\nwant\n%s", out, want)
	}
}

func TestCommandStatusCountFails(t *testing.T) {
	rs := []Rotator{&fakeRotator{name: "connect", err: errors.New("the table is gone")}}
	out, err := command(t, mustParse(t, "k1:"+testKey(1)), rs, "status")
	hasTry(t, err)
	if !strings.Contains(err.Error(), "connect") || out != "primary key: k1\n" {
		t.Fatalf("err = %v, output = %q", err, out)
	}
}

func TestCommandRotate(t *testing.T) {
	k := mustParse(t, "k2:"+testKey(2)+",k1:"+testKey(1))
	a := &fakeRotator{name: "connect", changed: 4}
	b := &fakeRotator{name: "app"}
	out, err := command(t, k, []Rotator{a, b}, "rotate")
	if err != nil {
		t.Fatal(err)
	}
	if want := "connect: 4 changed, 0 failed\napp: 0 changed, 0 failed\n"; out != want {
		t.Fatalf("output =\n%s\nwant\n%s", out, want)
	}
	if a.sawKeys != k || b.sawKeys != k {
		t.Fatal("a rotator did not get the keyring")
	}
}

func TestCommandRotateFailed(t *testing.T) {
	k := mustParse(t, "k2:"+testKey(2))
	rs := []Rotator{&fakeRotator{name: "connect", changed: 2, failed: 1}, &fakeRotator{name: "app", changed: 1}}
	out, err := command(t, k, rs, "rotate")
	hasTry(t, err)
	if !strings.Contains(err.Error(), "1 value did not open") {
		t.Fatalf("err = %v", err)
	}
	want := "connect row 9, column token: the value does not open\n" +
		"connect: 2 changed, 1 failed\n" +
		"app: 1 changed, 0 failed\n"
	if out != want {
		t.Fatalf("output =\n%s\nwant\n%s", out, want)
	}
}

func TestCommandRotateError(t *testing.T) {
	k := mustParse(t, "k2:"+testKey(2))
	rs := []Rotator{&fakeRotator{name: "connect", changed: 2, err: errors.New("the connection broke")}, &fakeRotator{name: "app", changed: 1}}
	out, err := command(t, k, rs, "rotate")
	hasTry(t, err)
	if !strings.Contains(err.Error(), "connect") || !strings.Contains(out, "app: 1 changed, 0 failed\n") {
		t.Fatalf("err = %v, output = %q", err, out)
	}
}

func TestCommandRotateNoKeys(t *testing.T) {
	r := &fakeRotator{name: "connect"}
	out, err := command(t, nil, []Rotator{r}, "rotate")
	hasTry(t, err)
	if !errors.Is(err, ErrNoKeys) || out != "" || r.sawKeys != nil {
		t.Fatalf("err = %v, output = %q", err, out)
	}
}

func TestCommandUsage(t *testing.T) {
	k := mustParse(t, "k1:"+testKey(1))
	for _, args := range [][]string{nil, {"nope"}, {"status", "extra"}, {"rotate", "--force"}} {
		out, err := command(t, k, nil, args...)
		hasTry(t, err)
		if out != "" {
			t.Errorf("%q printed %q", args, out)
		}
	}
	if Command(k) == nil {
		t.Fatal("Command returned nil")
	}
}

// TestCommandWithColumns runs both actions against a real table. No output holds a value.
func TestCommandWithColumns(t *testing.T) {
	pool := testDB(t)
	accountsTable(t, pool, mustParse(t, "k1:"+testKey(1)), 3)
	both := mustParse(t, "k2:"+testKey(2)+",k1:"+testKey(1))
	rs := []Rotator{accounts(pool)}
	out, err := command(t, both, rs, "status")
	if err != nil || out != "primary key: k2\naccounts k2: 0\naccounts k1: 6\n" {
		t.Fatalf("status = %q, %v", out, err)
	}
	out, err = command(t, both, rs, "rotate")
	if err != nil || out != "accounts: 6 changed, 0 failed\n" {
		t.Fatalf("rotate = %q, %v", out, err)
	}
	out, err = command(t, nil, rs, "status")
	if err != nil || out != "primary key: none (DATA_KEYS is not set)\naccounts k2: 6\n" {
		t.Fatalf("status with no keys = %q, %v", out, err)
	}
	var values []string
	rows, err := pool.Query(t.Context(), `SELECT token FROM accounts`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		values = append(values, v)
	}
	for _, v := range values {
		if strings.Contains(out, v) || strings.Contains(out, strings.Split(v, ".")[2][:10]) {
			t.Fatalf("output holds a value: %q", out)
		}
	}
}
