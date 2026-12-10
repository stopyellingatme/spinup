package retention

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/audit"
)

func TestSQLBudgetResumes(t *testing.T) {
	p := database(t)
	reader := meter(t)
	execSQL(t, p, `CREATE TABLE samples (created_at timestamptz);
		INSERT INTO samples SELECT '2026-10-18Z' FROM generate_series(1,250)`)
	clock := func() time.Time {
		left := scalar(t, p, `SELECT count(*) FROM samples`)
		return instant.Add(time.Duration((250-left)/100) * time.Second)
	}
	r := registry(p, WithBatch(100), WithBudget(time.Second), WithClock(clock))
	r.Add(rule("budget"))
	for _, want := range []int64{100, 100, 50} {
		if n := run(t, r)["budget"]; n != want {
			t.Fatalf("count = %d, want %d", n, want)
		}
	}
	if n := counter(t, reader, "retention.runs", map[string]string{"rule": "budget", "result": "partial"}); n != 2 {
		t.Fatal(n)
	}
	if n := counter(t, reader, "retention.runs", map[string]string{"rule": "budget", "result": "ok"}); n != 1 {
		t.Fatal(n)
	}
	if n := counter(t, reader, "retention.rows", map[string]string{"rule": "budget", "action": "delete"}); n != 250 {
		t.Fatal(n)
	}
}

func TestQuotedIdentifiersAndCheckBeforeRun(t *testing.T) {
	p := database(t)
	execSQL(t, p, `CREATE TABLE "test""table" ("old""time" timestamptz, "test""value" text);
		INSERT INTO "test""table" VALUES ('2026-10-18Z','synthetic')`)
	r := registry(p)
	v := rule("quoted")
	v.Table, v.TimeColumn, v.Action, v.Columns = `test"table`, `old"time`, Clear, []string{`test"value`}
	r.Add(v)
	if n := run(t, r)[v.Name]; n != 1 {
		t.Fatal(n)
	}
	execSQL(t, p, `ALTER TABLE "test""table" DROP COLUMN "old""time"`)
	if _, err := r.Run(t.Context()); err == nil || !strings.Contains(err.Error(), v.Name) || !strings.Contains(err.Error(), "Try:") {
		t.Fatal(err)
	}
}

func TestMarkBatchesAndActor(t *testing.T) {
	p := database(t)
	execSQL(t, p, `CREATE TABLE tenants (id bigint PRIMARY KEY, state text);
		INSERT INTO tenants SELECT i, 'active' FROM generate_series(1,101) AS i;
		CREATE TABLE samples (tenant_id bigint, created_at timestamptz);
		INSERT INTO samples SELECT 1, '2026-10-18Z' FROM generate_series(1,250);
		INSERT INTO samples SELECT i, '2026-10-18Z' FROM generate_series(2,101) AS i`)
	marked := map[int64]int{}
	r := registry(p, WithBatch(100), WithMarker(func(ctx context.Context, id int64, _ string) error {
		a, ok := audit.ActorFrom(ctx)
		if !ok || a.Kind != audit.KindSystem || a.Source != audit.SourceJob || a.Reason != "retention:mark" {
			t.Fatal(a, ok)
		}
		marked[id]++
		_, err := p.Exec(ctx, `UPDATE tenants SET state = 'marked' WHERE id = $1`, id)
		return err
	}))
	v := rule("mark")
	v.Action = MarkTenants
	r.Add(v)
	if n := run(t, r)[v.Name]; n != 101 || len(marked) != 101 {
		t.Fatal(n, marked)
	}
	for id, n := range marked {
		if n != 1 {
			t.Fatal(id, n)
		}
	}
}

func TestRuleOrderAndLockReleaseAfterError(t *testing.T) {
	p := database(t)
	var order []string
	fail := true
	r := registry(p)
	for _, name := range []string{"z", "a"} {
		r.Add(Rule{Name: name, Period: time.Hour, Func: func(ctx context.Context, _ time.Time, _ int) (int, error) {
			order = append(order, name)
			a, ok := audit.ActorFrom(ctx)
			if !ok || a.Reason != "retention:"+name {
				t.Fatal(a)
			}
			if fail {
				return 0, errors.New("synthetic failure")
			}
			return 1, nil
		}})
	}
	if _, err := r.Run(t.Context()); err == nil {
		t.Fatal("missing error")
	}
	if strings.Join(order, ",") != "a,z" {
		t.Fatal(order)
	}
	if n := scalar(t, p, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`); n != 0 {
		t.Fatal(n)
	}
	fail = false
	if n := run(t, r); n["a"] != 1 || n["z"] != 1 {
		t.Fatal(n)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

type failedOutput struct{}

func (failedOutput) Write([]byte) (int, error) { return 0, errors.New("synthetic failure") }

func TestCommandFailures(t *testing.T) {
	p := database(t)
	r := registry(p)
	for _, action := range []string{"run", "list"} {
		if action == "run" {
			r.Add(Rule{Name: "test", Period: time.Hour, Func: func(context.Context, time.Time, int) (int, error) { return 0, nil }})
		}
		if err := r.command(t.Context(), []string{action}, failedOutput{}); err == nil || !strings.Contains(err.Error(), "\nTry: ") {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := registry(nil).command(t.Context(), []string{"list"}, &out); err == nil {
			t.Fatal("nil pool accepted")
		}
	}
}

func TestOptionLimits(t *testing.T) {
	for _, opt := range []Option{WithBatch(99), WithBatch(10001), WithBudget(0), WithBudget(-time.Second), WithClock(nil)} {
		if s := panicOf(func() { New(nil, opt) }); !strings.Contains(s, "\nTry: ") {
			t.Fatal(s)
		}
	}
	if (runArgs{}).Timeout() != time.Hour {
		t.Fatal("wrong job timeout")
	}
}
