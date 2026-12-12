package retell_test

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/x/voice"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell/retellfake"
)

// The trunk values of the tests. The password holds a marker that no error may hold.
const (
	trunkHost     = "trunk-one.example.test"
	trunkUser     = "trunk-user-test"
	passwordMark  = "PASSWORD-MARKER-7f3a"
	trunkPassword = "test-" + passwordMark
	importPath    = "/import-phone-number"
	readPath      = "/get-phone-number/" + testNumber
	deletePath    = "/delete-phone-number/" + testNumber
)

// trunkEnv returns the variables of a trunk with a credential list.
func trunkEnv() retell.Env {
	return retell.Env{SIPTerminationURI: trunkHost, SIPUsername: trunkUser, SIPPassword: trunkPassword}
}

// newTrunkPair returns a fake and an adapter with the trunk values of env and no wait between two reads.
func newTrunkPair(t *testing.T, env retell.Env) (*retellfake.Fake, *retell.Provider) {
	t.Helper()
	return newPair(t, env, retell.NoWait())
}

// count returns the number of requests of the fake with method and path.
func count(f *retellfake.Fake, method, path string) int {
	n := 0
	for _, r := range f.Requests() {
		if r.Method == method && r.Path == path {
			n++
		}
	}
	return n
}

// noSecret fails the test when err holds the password marker.
func noSecret(t *testing.T, err error) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), passwordMark) {
		t.Fatalf("the error %q holds the password", err)
	}
}

func TestImportNumberUnknown(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		env    retell.Env
		fields []string
	}{
		{"a credential list", trunkEnv(), []string{"phone_number", "sip_trunk_auth_password", "sip_trunk_auth_username", "termination_uri"}},
		{"an allowlist", retell.Env{SIPTerminationURI: trunkHost}, []string{"phone_number", "termination_uri"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, p := newTrunkPair(t, c.env)
			if err := p.ImportNumber(t.Context(), testNumber); err != nil {
				t.Fatal(err)
			}
			if got := paths(f); !slices.Equal(got, []string{"GET " + readPath, "POST " + importPath}) {
				t.Fatalf("requests = %v, want one read and one import", got)
			}
			reqs := f.Requests()
			if reqs[0].Path+reqs[1].Path != readPath+importPath || len(reqs[0].Body) != 0 {
				t.Fatalf("the read has a body: %s", reqs[0].Body)
			}
			body := decode(t, reqs[1].Body)
			var keys []string
			for k := range body {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			if !slices.Equal(keys, c.fields) {
				t.Fatalf("the import holds the fields %v, want %v", keys, c.fields)
			}
			if body["phone_number"] != testNumber || body["termination_uri"] != trunkHost {
				t.Fatalf("the import body = %v", body)
			}
			if c.env.SIPUsername != "" && (body["sip_trunk_auth_username"] != trunkUser || body["sip_trunk_auth_password"] != trunkPassword) {
				t.Fatalf("the import body = %v, want the credential of the trunk", body)
			}
			for _, r := range reqs {
				if strings.Contains(r.Path, passwordMark) || strings.Contains(r.Header.Get("Authorization"), passwordMark) {
					t.Fatalf("the request %s %s holds the password outside the body", r.Method, r.Path)
				}
			}
			term, user, hasPassword, ok := f.Imported(testNumber)
			if !ok || term != trunkHost || user != c.env.SIPUsername || hasPassword != (c.env.SIPPassword != "") {
				t.Fatalf("Imported = %q, %q, %v, %v", term, user, hasPassword, ok)
			}
		})
	}
}

func TestImportNumberKnown(t *testing.T) {
	t.Parallel()
	f, p := newTrunkPair(t, trunkEnv())
	if err := p.ImportNumber(t.Context(), testNumber); err != nil {
		t.Fatal(err)
	}
	// A second import reads, and finds the imported number.
	if err := p.ImportNumber(t.Context(), testNumber); err != nil {
		t.Fatal(err)
	}
	if n := count(f, http.MethodGet, readPath); n != 2 {
		t.Fatalf("reads = %d, want 2", n)
	}
	if n := count(f, http.MethodPost, importPath); n != 1 {
		t.Fatalf("imports = %d, want 1", n)
	}

	// A number that the vendor sold is an error, and gets no import.
	const sold = "+15555550133"
	f.AddNumber(sold)
	err := p.ImportNumber(t.Context(), sold)
	wantTry(t, err)
	if !strings.Contains(err.Error(), "retell-twilio") {
		t.Fatalf("the error %q does not name the type of the number", err)
	}
	if n := count(f, http.MethodPost, importPath); n != 1 {
		t.Fatalf("imports = %d after a sold number, want 1", n)
	}
	if _, _, _, ok := f.Imported(sold); ok {
		t.Fatal("Imported reports a number of AddNumber")
	}
}

func TestImportNumberNoTrunk(t *testing.T) {
	t.Parallel()
	f, p := newTrunkPair(t, retell.Env{})
	err := p.ImportNumber(t.Context(), testNumber)
	if !errors.Is(err, voice.ErrTrunkNotConfigured) {
		t.Fatalf("ImportNumber = %v, want voice.ErrTrunkNotConfigured", err)
	}
	wantTry(t, err)
	if !strings.Contains(err.Error(), "RETELL_SIP_TERMINATION_URI") {
		t.Fatalf("the error %q does not name the variable", err)
	}
	if n := len(f.Requests()); n != 0 {
		t.Fatalf("the fake got %d requests, want 0", n)
	}
	// ForgetNumber needs no trunk value.
	if err := p.ForgetNumber(t.Context(), testNumber); err != nil {
		t.Fatal(err)
	}
}

func TestNumberNotE164(t *testing.T) {
	t.Parallel()
	f, p := newTrunkPair(t, trunkEnv())
	for _, n := range []string{"", "+", "15555550100", "+1 555 555 0100", "+1555555010a"} {
		wantTry(t, p.ImportNumber(t.Context(), n))
		wantTry(t, p.ForgetNumber(t.Context(), n))
	}
	if n := len(f.Requests()); n != 0 {
		t.Fatalf("the fake got %d requests, want 0", n)
	}
}

func TestForgetNumber(t *testing.T) {
	t.Parallel()
	f, p := newTrunkPair(t, trunkEnv())

	// A number that the fake does not have: one read, and a success.
	if err := p.ForgetNumber(t.Context(), testNumber); err != nil {
		t.Fatal(err)
	}
	if got := paths(f); !slices.Equal(got, []string{"GET " + readPath}) {
		t.Fatalf("requests = %v, want one read", got)
	}

	// An imported number: one read and one delete.
	if err := p.ImportNumber(t.Context(), testNumber); err != nil {
		t.Fatal(err)
	}
	before := len(f.Requests())
	if err := p.ForgetNumber(t.Context(), testNumber); err != nil {
		t.Fatal(err)
	}
	if got := paths(f)[before:]; !slices.Equal(got, []string{"GET " + readPath, "DELETE " + deletePath}) {
		t.Fatalf("requests = %v, want one read and one delete", got)
	}
	if _, _, _, ok := f.Imported(testNumber); ok {
		t.Fatal("the fake still has the number")
	}

	// A number that the vendor sold: an error, and no delete.
	const sold = "+15555550133"
	f.AddNumber(sold)
	wantTry(t, p.ForgetNumber(t.Context(), sold))
	if n := count(f, http.MethodDelete, "/delete-phone-number/"+sold); n != 0 {
		t.Fatalf("deletes of the sold number = %d, want 0", n)
	}
}

func TestNumberReadRefused(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			f, p := newTrunkPair(t, trunkEnv())
			// A 429 is tried again, up to 3 reads. A 401 and a 403 are one read.
			tries := 1
			if status == http.StatusTooManyRequests {
				tries = 3
			}
			fail := func() {
				for range tries {
					f.FailNext(readPath, status)
				}
			}
			fail()
			err := p.ImportNumber(t.Context(), testNumber)
			wantTry(t, err)
			noSecret(t, err)
			if n := count(f, http.MethodPost, importPath); n != 0 {
				t.Fatalf("imports = %d after a read with %d, want 0", n, status)
			}
			if n := count(f, http.MethodGet, readPath); n != tries {
				t.Fatalf("reads = %d after a read with %d, want %d", n, status, tries)
			}
			if _, _, _, ok := f.Imported(testNumber); ok {
				t.Fatal("the fake has the number")
			}

			// The number is imported, and the read of ForgetNumber is refused.
			if err := p.ImportNumber(t.Context(), testNumber); err != nil {
				t.Fatal(err)
			}
			fail()
			err = p.ForgetNumber(t.Context(), testNumber)
			wantTry(t, err)
			noSecret(t, err)
			if n := count(f, http.MethodDelete, deletePath); n != 0 {
				t.Fatalf("deletes = %d after a read with %d, want 0", n, status)
			}
			if _, _, _, ok := f.Imported(testNumber); !ok {
				t.Fatal("the fake lost the number")
			}
		})
	}
	// Only 429 is tried again: a 401 is one read.
	f, p := newTrunkPair(t, trunkEnv())
	f.FailNext(readPath, http.StatusUnauthorized)
	wantTry(t, p.ForgetNumber(t.Context(), testNumber))
	if n := count(f, http.MethodGet, readPath); n != 1 {
		t.Fatalf("reads after a 401 = %d, want 1", n)
	}
}

func TestNumberReadRetry(t *testing.T) {
	t.Parallel()
	// Three 500 answers: three reads and an error.
	f, p := newTrunkPair(t, trunkEnv())
	for range 3 {
		f.FailNext(readPath, http.StatusInternalServerError)
	}
	wantTry(t, p.ImportNumber(t.Context(), testNumber))
	if got := paths(f); !slices.Equal(got, []string{"GET " + readPath, "GET " + readPath, "GET " + readPath}) {
		t.Fatalf("requests = %v, want three reads and no import", got)
	}

	// A 500 and then a 200: two reads.
	f, p = newTrunkPair(t, trunkEnv())
	f.FailNext(readPath, http.StatusInternalServerError)
	if err := p.ForgetNumber(t.Context(), testNumber); err != nil {
		t.Fatal(err)
	}
	if n := count(f, http.MethodGet, readPath); n != 2 {
		t.Fatalf("reads = %d, want 2", n)
	}

	// A network error is tried again.
	f, _ = newTrunkPair(t, trunkEnv())
	tries := 0
	rt := roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet && tries < 2 {
			tries++
			return nil, errors.New("synthetic network failure")
		}
		return f.Transport().RoundTrip(r)
	})
	p, err := retell.New(config.Base{Env: "dev"}, retell.Env{APIKey: testKey, SIPTerminationURI: trunkHost}, retell.WithTransport(rt), retell.NoWait())
	if err != nil {
		t.Fatal(err)
	}
	if err := p.ImportNumber(t.Context(), testNumber); err != nil {
		t.Fatal(err)
	}
	if tries != 2 || count(f, http.MethodPost, importPath) != 1 {
		t.Fatalf("network failures = %d, imports = %d, want 2 and 1", tries, count(f, http.MethodPost, importPath))
	}
}

func TestNumberWriteNoRetry(t *testing.T) {
	t.Parallel()
	// An import that answers 500: one import and an error.
	f, p := newTrunkPair(t, trunkEnv())
	f.FailNext(importPath, http.StatusInternalServerError)
	err := p.ImportNumber(t.Context(), testNumber)
	wantTry(t, err)
	noSecret(t, err)
	if !strings.Contains(err.Error(), "500") {
		t.Fatalf("the error %q does not name the status", err)
	}
	if n := count(f, http.MethodPost, importPath); n != 1 {
		t.Fatalf("imports = %d, want 1", n)
	}

	// A delete that answers 500: one delete and an error.
	if err := p.ImportNumber(t.Context(), testNumber); err != nil {
		t.Fatal(err)
	}
	f.FailNext(deletePath, http.StatusInternalServerError)
	err = p.ForgetNumber(t.Context(), testNumber)
	wantTry(t, err)
	if n := count(f, http.MethodDelete, deletePath); n != 1 {
		t.Fatalf("deletes = %d, want 1", n)
	}
	if _, _, _, ok := f.Imported(testNumber); !ok {
		t.Fatal("the failed delete removed the number")
	}
}

func TestBindNumberAfterImport(t *testing.T) {
	t.Parallel()
	f, p := newTrunkPair(t, trunkEnv())
	ref, err := p.PutAgent(t.Context(), voice.AgentRef{}, spec(voice.StoreContent, 30))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.ImportNumber(t.Context(), testNumber); err != nil {
		t.Fatal(err)
	}
	if err := p.BindNumber(t.Context(), testNumber, ref); err != nil {
		t.Fatal(err)
	}
	if id, ok := f.Number(testNumber); !ok || id != ref.ID {
		t.Fatalf("Number = %q, %v, want %s", id, ok, ref.ID)
	}
	// The import sent no agent and no label.
	for _, r := range f.Requests() {
		if r.Path == importPath && (strings.Contains(string(r.Body), "agent") || strings.Contains(string(r.Body), "nickname")) {
			t.Fatalf("the import holds an agent or a label: %s", r.Body)
		}
	}
}

func TestNewTrunkValues(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		env  retell.Env
		want string
	}{
		{"a user name with no password", retell.Env{SIPTerminationURI: trunkHost, SIPUsername: trunkUser}, "RETELL_SIP_PASSWORD"},
		{"a password with no user name", retell.Env{SIPTerminationURI: trunkHost, SIPPassword: trunkPassword}, "RETELL_SIP_USERNAME"},
		{"an address with a scheme", retell.Env{SIPTerminationURI: "sip:" + trunkHost}, "RETELL_SIP_TERMINATION_URI"},
		{"an address with a URL scheme", retell.Env{SIPTerminationURI: "https://" + trunkHost}, "RETELL_SIP_TERMINATION_URI"},
		{"an address with a space", retell.Env{SIPTerminationURI: "trunk one.example.test"}, "RETELL_SIP_TERMINATION_URI"},
		{"an address with a port", retell.Env{SIPTerminationURI: trunkHost + ":5060"}, "RETELL_SIP_TERMINATION_URI"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			env := c.env
			env.APIKey = testKey
			p, err := retell.New(config.Base{Env: "dev"}, env)
			wantTry(t, err)
			noSecret(t, err)
			if p != nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("New = %v, %v, want an error that names %s", p, err, c.want)
			}
		})
	}
	// Valid values start.
	for _, env := range []retell.Env{{}, {SIPTerminationURI: trunkHost}, trunkEnv(), {SIPTerminationURI: "a.b"}} {
		env.APIKey = testKey
		if _, err := retell.New(config.Base{Env: "dev"}, env); err != nil {
			t.Fatalf("New(%+v) = %v", env.SIPTerminationURI, err)
		}
	}
}

// TestNumberErrorsHoldNoPassword lets the fake fail each path of both methods
// and searches each error for the password.
func TestNumberErrorsHoldNoPassword(t *testing.T) {
	t.Parallel()
	f, p := newTrunkPair(t, trunkEnv())
	var errs []error
	collect := func(err error) {
		if err == nil {
			t.Fatal("a failed path returned no error")
		}
		errs = append(errs, err)
	}
	for _, status := range []int{400, 401, 403, 409, 422, 500, 502} {
		f.FailNext(importPath, status)
		collect(p.ImportNumber(t.Context(), testNumber))
	}
	for range 3 {
		f.FailNext(readPath, http.StatusInternalServerError)
	}
	collect(p.ImportNumber(t.Context(), testNumber))
	if err := p.ImportNumber(t.Context(), testNumber); err != nil {
		t.Fatal(err)
	}
	f.FailNext(deletePath, http.StatusInternalServerError)
	collect(p.ForgetNumber(t.Context(), testNumber))
	f.AddNumber("+15555550133")
	collect(p.ImportNumber(t.Context(), "+15555550133"))
	collect(p.ForgetNumber(t.Context(), "+15555550133"))

	// A network failure of the import. The transport error holds the
	// password, as an error that quotes the request body does.
	broken := roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost {
			return nil, errors.New("synthetic network failure: body " + trunkPassword)
		}
		return f.Transport().RoundTrip(r)
	})
	q, err := retell.New(config.Base{Env: "dev"}, func() retell.Env { e := trunkEnv(); e.APIKey = testKey; return e }(), retell.WithTransport(broken))
	if err != nil {
		t.Fatal(err)
	}
	collect(q.ImportNumber(t.Context(), "+15555550134"))
	for _, err := range errs {
		wantTry(t, err)
		noSecret(t, err)
	}
}

func TestEnvLoadsTrunk(t *testing.T) {
	t.Parallel()
	vars := map[string]string{"RETELL_SIP_TERMINATION_URI": trunkHost, "RETELL_SIP_USERNAME": trunkUser, "RETELL_SIP_PASSWORD": trunkPassword}
	var env retell.Env
	err := config.LoadFrom(&env, func(k string) (string, bool) { v, ok := vars[k]; return v, ok }, func(string) ([]byte, error) { return nil, errors.New("no file") })
	if err != nil {
		t.Fatal(err)
	}
	if env != trunkEnv() {
		t.Fatalf("Env = %+v", env)
	}
}
