package connectwired

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/doctor"
	"github.com/stopyellingatme/spinup/internal/manifest"
)

const (
	apiMain = `package main

import (
	"errors"
	"log/slog"
	"net/http"

	appconnect "example.com/demo/api/internal/connect"
	"github.com/stopyellingatme/spinup/kit/app"
	"github.com/stopyellingatme/spinup/kit/crypt"
	"github.com/stopyellingatme/spinup/kit/x/apikeys"
	kitconnect "github.com/stopyellingatme/spinup/kit/x/connect"
)

func run() error {
	keyStore, err := apikeys.NewStore(pool, cfg, apikeys.WithSessionOnly(kitconnect.SessionPrefix))
	if err != nil {
		return err
	}
	var cryptEnv crypt.Env
	keys, err := crypt.Load(cfg, cryptEnv)
	if errors.Is(err, crypt.ErrNoKeys) {
		slog.Warn("no key")
	} else if err != nil {
		return err
	}
	connectProviders, err := appconnect.Providers(cfg)
	if err != nil {
		return err
	}
	connectSvc, err := kitconnect.New(pool, keys, connectProviders)
	if err != nil {
		return err
	}
	a := app.New(
		app.WithRoutes(func(mux *http.ServeMux) { routes.Register(mux) }),
		app.WithRoutes(connectSvc.Routes(authn)),
		app.WithCommand("crypt", crypt.Command(keys, connectSvc.Rotator())),
	)
	return a.Run(ctx, nil)
}
`
	emptyProviders = `package connect

import (
	"github.com/stopyellingatme/spinup/kit/config"
	kitconnect "github.com/stopyellingatme/spinup/kit/x/connect"
)

func Providers(cfg config.Base) ([]kitconnect.Provider, error) {
	return []kitconnect.Provider{}, nil
}
`
	oneProvider = `package connect

import (
	"github.com/stopyellingatme/spinup/kit/config"
	kitconnect "github.com/stopyellingatme/spinup/kit/x/connect"
)

func Providers(cfg config.Base) ([]kitconnect.Provider, error) {
	calendar, err := kitconnect.NewGeneric(cfg, kitconnect.GenericOptions{Name: "calendar"})
	if err != nil {
		return nil, err
	}
	return []kitconnect.Provider{calendar}, nil
}
`
	migration = "-- +goose Up\nCREATE TABLE connect_connections (id bigint);\n"
)

// The wiring in a helper package under api/internal/ (ADR 0044 section 13.4).
const (
	helperAPIMain = `package main

import (
	"example.com/demo/api/internal/wiring"
	"github.com/stopyellingatme/spinup/kit/app"
)

func run() error {
	opts, err := wiring.Connect(pool, authn)
	if err != nil {
		return err
	}
	a := app.New(opts...)
	return a.Run(ctx, nil)
}
`
	helper = `package wiring

import (
	srv "github.com/stopyellingatme/spinup/kit/app"
	keys "github.com/stopyellingatme/spinup/kit/crypt"
	conn "github.com/stopyellingatme/spinup/kit/x/connect"
	"github.com/stopyellingatme/spinup/kit/x/apikeys"
)

type deps struct{ Svc *conn.Service }

// Connect builds the options of the module.
func Connect(d deps) ([]srv.Option, error) {
	ring, err := keys.Load(cfg, env)
	if err != nil {
		return nil, err
	}
	_ = apikeys.WithSessionOnly(conn.SessionPrefix)
	return []srv.Option{
		srv.WithRoutes(d.Svc.Routes(authn)),
		srv.WithCommand("crypt", keys.Command(ring, d.Svc.Rotator())),
	}, nil
}
`
)

func writeTree(t *testing.T, packs []string, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, data := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lock := manifest.New()
	lock.Packs = packs
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	return root
}

func baseFiles(main, providers string) map[string]string {
	return map[string]string{apiPath: main, providersPath: providers, migrationPath: migration}
}

var (
	withAPIKeys = []string{"base", "api", "auth", "apikeys", "connect"}
	noAPIKeys   = []string{"base", "api", "auth", "connect"}
)

func TestCheck(t *testing.T) {
	t.Parallel()
	without := func(name string) map[string]string {
		files := baseFiles(apiMain, oneProvider)
		delete(files, name)
		return files
	}
	for _, tc := range []struct {
		name   string
		packs  []string
		files  map[string]string
		status doctor.Status
		want   string
	}{
		{"generated wiring", withAPIKeys, baseFiles(apiMain, oneProvider), doctor.OK, okMessage},
		{"wiring in a helper package", withAPIKeys,
			map[string]string{apiPath: helperAPIMain, "api/internal/wiring/wiring.go": helper, providersPath: oneProvider, migrationPath: migration}, doctor.OK, okMessage},
		{"no routes", withAPIKeys,
			baseFiles(strings.Replace(apiMain, "app.WithRoutes(connectSvc.Routes(authn)),", "", 1), oneProvider), doctor.Fail, "Routes"},
		{"routes of another value", withAPIKeys,
			baseFiles(strings.Replace(apiMain, "app.WithRoutes(connectSvc.Routes(authn)),", "app.WithRoutes(other.Routes(authn)),", 1), oneProvider), doctor.Fail, "Routes"},
		{"public mount of a literal path", withAPIKeys,
			baseFiles(strings.Replace(apiMain, "app.WithRoutes(func", `app.WithPublicRoute("GET /api/connect/calendar/callback", h),`+"\n\t\tapp.WithRoutes(func", 1), oneProvider), doctor.Fail, "WithPublicRoute"},
		{"public mount of the prefix", withAPIKeys,
			baseFiles(strings.Replace(apiMain, "app.WithRoutes(func", "app.WithPublicRoute(kitconnect.SessionPrefix, h),\n\t\tapp.WithRoutes(func", 1), oneProvider), doctor.Fail, "WithPublicRoute"},
		{"no crypt.Load", withAPIKeys,
			baseFiles(strings.Replace(apiMain, "keys, err := crypt.Load(cfg, cryptEnv)", "keys, err := load(cryptEnv)", 1), oneProvider), doctor.Fail, "crypt.Load"},
		{"no session prefix with apikeys", withAPIKeys,
			baseFiles(strings.Replace(apiMain, "apikeys.WithSessionOnly(kitconnect.SessionPrefix)", "apikeys.WithSessionOnly()", 1), oneProvider), doctor.Fail, "SessionPrefix"},
		{"no providers file", withAPIKeys, without(providersPath), doctor.Fail, providersPath},
		{"no migration", withAPIKeys, without(migrationPath), doctor.Fail, migrationPath},
		{"parse error", withAPIKeys, baseFiles("package main\nfunc {", oneProvider), doctor.Fail, "cannot parse"},
		{"empty providers", withAPIKeys, baseFiles(apiMain, emptyProviders), doctor.Warn, "Providers"},
		{"no crypt command", withAPIKeys,
			baseFiles(strings.Replace(apiMain, `app.WithCommand("crypt", crypt.Command(keys, connectSvc.Rotator())),`, "", 1), oneProvider), doctor.Warn, "crypt"},
		// The apikeys case runs only when the lock holds the pack apikeys (ADR 0049 section 14.2).
		{"no session prefix without apikeys", noAPIKeys,
			baseFiles(strings.Replace(apiMain, "apikeys.WithSessionOnly(kitconnect.SessionPrefix)", "apikeys.WithSessionOnly()", 1), oneProvider), doctor.OK, okMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := writeTree(t, tc.packs, tc.files)
			got := runCheck(t.Context(), &doctor.Context{Root: root})
			if got.Status != tc.status || !strings.Contains(got.Message, tc.want) {
				t.Fatalf("result=%+v, want %s with %q", got, tc.status, tc.want)
			}
			if tc.status == doctor.Fail && !strings.Contains(got.Try, "docs/build/connected-accounts.md") {
				t.Errorf("the Try line %q does not name the docs page", got.Try)
			}
			if tc.status == doctor.Warn && got.Try == "" {
				t.Error("the warning has no Try line")
			}
		})
	}
}

// TestCheckBothWarnings names both warnings of ADR 0049 section 14.3 in one result.
func TestCheckBothWarnings(t *testing.T) {
	t.Parallel()
	main := strings.Replace(apiMain, `app.WithCommand("crypt", crypt.Command(keys, connectSvc.Rotator())),`, "", 1)
	got := runCheck(t.Context(), &doctor.Context{Root: writeTree(t, withAPIKeys, baseFiles(main, emptyProviders))})
	if got.Status != doctor.Warn || !strings.Contains(got.Message, "Providers") || !strings.Contains(got.Message, "crypt") {
		t.Fatalf("result=%+v", got)
	}
}

// TestCheckSkips gives no result for an app with no connect pack, and outside a project.
func TestCheckSkips(t *testing.T) {
	t.Parallel()
	root := writeTree(t, []string{"base", "api", "auth"}, map[string]string{apiPath: "package main\n"})
	if got := runCheck(t.Context(), &doctor.Context{Root: root}); got.Status != doctor.Skip {
		t.Fatalf("result without the pack=%+v", got)
	}
	if got := runCheck(t.Context(), &doctor.Context{}); got.Status != doctor.Skip {
		t.Fatalf("result outside a project=%+v", got)
	}
	if got := runCheck(t.Context(), &doctor.Context{Root: t.TempDir()}); got.Status != doctor.Skip {
		t.Fatalf("result with no lock=%+v", got)
	}
}

// TestRegistered finds the check in the registry.
func TestRegistered(t *testing.T) {
	t.Parallel()
	for _, check := range doctor.Checks(doctor.Local, true) {
		if check.ID == "connect-wired" {
			return
		}
	}
	t.Fatal("connect-wired is not registered as a quick local check")
}
