package sms_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/x/sms"
)

func (f *fixture) command(args ...string) (string, error) {
	f.t.Helper()
	var out bytes.Buffer
	err := f.svc.RunCommand(f.t.Context(), args, &out)
	return out.String(), err
}

// TestCommand checks the app command of ADR 0050 section 12.
func TestCommand(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.optIn(f.A, person1, "form-7")
	f.optIn(f.B, person1, "form-8")
	if _, err := f.send(f.A, msg("k1")); err != nil {
		t.Fatal(err)
	}
	f.sender.SetNext("", &sms.SendError{Outcome: sms.Rejected, Code: "bad_number"})
	_, _ = f.send(f.A, msg("k2"))
	m := msg("b1")
	m.From = numB1
	if _, err := f.send(f.B, m); err != nil {
		t.Fatal(err)
	}
	noPersonal := func(out string) {
		t.Helper()
		if strings.Contains(out, "+1555") || strings.Contains(out, testBody) {
			t.Fatalf("the output holds a number or a body:\n%s", out)
		}
	}
	lines := func(out string) []string {
		return strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	}

	out, err := f.command("list")
	if err != nil {
		t.Fatal(err)
	}
	noPersonal(out)
	got := lines(out)
	if len(got) != 3 {
		t.Fatalf("list printed %d lines, want 3:\n%s", len(got), out)
	}
	ids := []int{}
	for _, l := range got {
		n, err := strconv.Atoi(strings.Fields(l)[0])
		if err != nil {
			t.Fatalf("line %q does not start with the row ID", l)
		}
		ids = append(ids, n)
	}
	if ids[0] < ids[1] || ids[1] < ids[2] {
		t.Fatalf("list is not newest first: %v", ids)
	}
	if !strings.Contains(got[1], "tenant="+strconv.FormatInt(f.A, 10)) || !strings.Contains(got[1], "status=failed code=bad_number") {
		t.Fatalf("the line of the failed text = %q", got[1])
	}
	if !strings.Contains(got[2], "status=sent code=- provider_id=msg_1") {
		t.Fatalf("the line of the sent text = %q", got[2])
	}
	for args, want := range map[string]int{
		"--tenant " + strconv.FormatInt(f.A, 10): 2,
		"--status failed":                        1,
		"--limit 1":                              1,
		"--tenant " + strconv.FormatInt(f.B, 10) + " --status failed": 0,
	} {
		out, err := f.command(append([]string{"list"}, strings.Fields(args)...)...)
		if err != nil {
			t.Fatalf("list %s: %v", args, err)
		}
		n := len(strings.Split(strings.TrimSpace(out), "\n"))
		if strings.TrimSpace(out) == "" {
			n = 0
		}
		if n != want {
			t.Errorf("list %s printed %d lines, want %d:\n%s", args, n, want, out)
		}
	}

	f.optOut(f.A, person1, "call-3")
	out, err = f.command("consent", "--tenant", strconv.FormatInt(f.A, 10), "--number", person1)
	if err != nil {
		t.Fatal(err)
	}
	noPersonal(out)
	got = lines(out)
	if len(got) != 3 || !strings.HasPrefix(got[0], "state: not allowed (stop at ") ||
		!strings.Contains(got[1], "opt_in source=form ref=form-7") || !strings.Contains(got[2], "stop source=call ref=call-3") {
		t.Fatalf("consent printed:\n%s", out)
	}

	f.clock.Add(31 * 24 * time.Hour)
	out, err = f.command("prune", "--before", "720h")
	if err != nil || out != "pruned 3 texts\n" {
		t.Fatalf("prune = %q, %v", out, err)
	}

	for _, args := range [][]string{
		{},
		{"bogus"},
		{"list", "--status", "queued"},
		{"list", "--limit", "0"},
		{"list", "--limit", "x"},
		{"list", "--tenant", "-1"},
		{"list", "extra"},
		{"consent", "--number", person1},
		{"consent", "--tenant", "1001"},
		{"consent", "--tenant", "1001", "--number", "5555550100"},
		{"prune"},
		{"prune", "--before", "soon"},
		{"prune", "--before", "-1h"},
		{"prune", "--tenant", "1"},
	} {
		out, err := f.command(args...)
		if err == nil {
			t.Errorf("sms %v passed: %q", args, out)
			continue
		}
		wantTry(t, err)
		if strings.Contains(err.Error(), "5555550100") {
			t.Errorf("sms %v: the error holds the number: %v", args, err)
		}
	}
}

// TestEnvOptions checks ADR 0050 section 13.
func TestEnvOptions(t *testing.T) {
	t.Parallel()
	pool := lazyPool(t)
	for _, c := range []struct {
		env     sms.Env
		storage bool
	}{
		{sms.Env{VendorStorage: "keep", MaxPerDay: 100, RetentionDays: 30, MaxNumbers: 1}, true},
		{sms.Env{VendorStorage: "remove", MaxPerDay: 1, RetentionDays: 0, MaxNumbers: 1}, true},
		{sms.Env{VendorStorage: "", MaxPerDay: 100000, RetentionDays: 3650, MaxNumbers: 1}, false},
	} {
		opts, err := c.env.Options()
		if err != nil {
			t.Fatalf("%+v: %v", c.env, err)
		}
		sender := &countingSender{}
		svc, err := sms.New(pool, sender, opts...)
		if err != nil {
			t.Fatalf("%+v: New: %v", c.env, err)
		}
		// With no policy Send stops at step 2 with no query. With a policy it goes on to the database.
		_, err = svc.Send(t.Context(), 1001, msg("k1"))
		if got := errors.Is(err, sms.ErrNotConfigured); got == c.storage {
			t.Errorf("%+v: Send = %v, want ErrNotConfigured %v", c.env, err, !c.storage)
		}
	}
	for _, c := range []struct {
		env  sms.Env
		name string
	}{
		{sms.Env{VendorStorage: "forever", MaxPerDay: 100, RetentionDays: 30, MaxNumbers: 1}, "SMS_VENDOR_STORAGE"},
		{sms.Env{VendorStorage: "keep", MaxPerDay: 0, RetentionDays: 30, MaxNumbers: 1}, "SMS_MAX_PER_DAY"},
		{sms.Env{VendorStorage: "keep", MaxPerDay: 100001, RetentionDays: 30, MaxNumbers: 1}, "SMS_MAX_PER_DAY"},
		{sms.Env{VendorStorage: "keep", MaxPerDay: 100, RetentionDays: -1, MaxNumbers: 1}, "SMS_RETENTION_DAYS"},
		{sms.Env{VendorStorage: "keep", MaxPerDay: 100, RetentionDays: 3651, MaxNumbers: 1}, "SMS_RETENTION_DAYS"},
		{sms.Env{VendorStorage: "keep", MaxPerDay: 100, RetentionDays: 30, MaxNumbers: 0}, "SMS_MAX_NUMBERS"},
		{sms.Env{VendorStorage: "keep", MaxPerDay: 100, RetentionDays: 30, MaxNumbers: 101}, "SMS_MAX_NUMBERS"},
	} {
		_, err := c.env.Options()
		wantTry(t, err)
		if !strings.Contains(err.Error(), c.name) {
			t.Errorf("%+v: error %q does not name %s", c.env, err, c.name)
		}
	}
}

// TestEnvMaxNumbers checks ADR 0054 section 9.2: the default of SMS_MAX_NUMBERS is 1.
func TestEnvMaxNumbers(t *testing.T) {
	t.Parallel()
	var env sms.Env
	if err := config.LoadFrom(&env, func(string) (string, bool) { return "", false }, os.ReadFile); err != nil {
		t.Fatal(err)
	}
	if env.MaxNumbers != 1 {
		t.Fatalf("MaxNumbers = %d, want 1", env.MaxNumbers)
	}
	for _, n := range []int{1, 100} {
		env.MaxNumbers = n
		opts, err := env.Options()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sms.New(lazyPool(t), nil, opts...); err != nil {
			t.Fatalf("New with SMS_MAX_NUMBERS %d: %v", n, err)
		}
	}
}

// countingSender is a sender that the env test never reaches.
type countingSender struct{ n int }

func (s *countingSender) Name() string { return "counting" }

func (s *countingSender) Send(_ context.Context, _ sms.Outbound) (string, error) {
	s.n++
	return "", fmt.Errorf("not used")
}

func (s *countingSender) Redact(context.Context, string) error { return nil }

// vendorWords are names of outside services. The package sms knows no vendor (ADR 0050 section 1.5).
var vendorWords = []string{"twilio", "vonage", "nexmo", "plivo", "telnyx", "bandwidth", "messagebird", "sinch", "retell", "stripe"}

// numberNames are the exported names of ADR 0054 sections 2 and 3. TestPackageRule
// checks that each one exists, so the rule covers them (ADR 0054 section 2.2).
var numberNames = []string{"NumberSearch", "AvailableNumber", "OwnedNumber", "ErrNumberNotOwned", "NumberProvider", "PurchaseGuard",
	"CanBuy", "BuyError", "OrderStatus", "OrderStarted", "OrderBought", "OrderFailed", "OrderUnknown", "OrderReleasing", "OrderReleased",
	"NumberOrder", "CallsRoutedAt", "WithNumbers", "UseInboundURL", "WithMaxNumbers", "SearchNumbers", "BuyNumber", "FindNumber",
	"ReleaseNumber", "NumberOrders", "ReleaseTenantNumbers", "FailNumberOrder", "ErrOrderKeyReused", "ErrPurchaseRefused",
	"ErrNumberHasOrder", "MaxNumbers",
	// ADR 0054 sections 11.4 and 11.6.
	"CallRouter", "CheckTrunk", "RouteCalls", "ErrCallsNotConfigured", "BeforeRelease"}

// TestPackageRule checks that the package sms imports no adapter package and no
// voice package, and that no exported name and no file name holds a vendor word (ADR 0050 section 1.5).
func TestPackageRule(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("list the files: %v", err)
	}
	// The package imports no adapter package and no voice package (ADR 0054 section 11.3).
	adapter := regexp.MustCompile(`^"github.com/stopyellingatme/spinup/kit/x/(sms/|voice)`)
	fset := token.NewFileSet()
	seen := map[string]bool{}
	for _, name := range files {
		check := func(kind, text string) {
			lower := strings.ToLower(text)
			for _, w := range vendorWords {
				if strings.Contains(lower, w) {
					t.Errorf("%s: the %s %q holds the vendor word %q", name, kind, text, w)
				}
			}
		}
		check("file name", name)
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range file.Imports {
			if adapter.MatchString(imp.Path.Value) {
				t.Errorf("%s imports the package %s", name, imp.Path.Value)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.IsExported() {
				check("name", id.Name)
				seen[id.Name] = true
			}
			return true
		})
	}
	for _, name := range numberNames {
		if !seen[name] {
			t.Errorf("the package has no exported name %s", name)
		}
	}
}
