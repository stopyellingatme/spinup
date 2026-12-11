package webhookswired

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
	"net/http"

	appwebhooks "example.com/demo/api/internal/webhooks"
	"github.com/stopyellingatme/spinup/kit/app"
	kitwebhooks "github.com/stopyellingatme/spinup/kit/x/webhooks"
)

func run() error {
	hooks, err := kitwebhooks.New(pool, appwebhooks.Bindings(), kitwebhooks.WithJobs(jobsClient))
	if err != nil {
		return err
	}
	a := app.New(
		app.WithRoutes(func(mux *http.ServeMux) { routes.Register(mux) }),
		app.WithPublicRoute(kitwebhooks.Pattern, hooks, app.PublicMaxBody(hooks.MaxBody()), app.PublicRateLimit("webhook")),
		app.WithRoutes(hooks.Routes(authn)),
		app.WithCommand("webhooks", hooks.Command()),
	)
	return a.Run(ctx, nil)
}
`
	workerMain = `package main

import (
	appwebhooks "example.com/demo/api/internal/webhooks"
	"github.com/stopyellingatme/spinup/kit/jobs"
	kitwebhooks "github.com/stopyellingatme/spinup/kit/x/webhooks"
)

func newWorker() (*jobs.Worker, error) {
	hooks, err := kitwebhooks.New(pool, appwebhooks.Bindings())
	if err != nil {
		return nil, err
	}
	hooks.Work(w)
	return w, nil
}
`
	emptyBindings = `package webhooks

import kitwebhooks "github.com/stopyellingatme/spinup/kit/x/webhooks"

func Bindings() []kitwebhooks.Binding {
	return []kitwebhooks.Binding{}
}
`
	oneBinding = `package webhooks

import kitwebhooks "github.com/stopyellingatme/spinup/kit/x/webhooks"

func Bindings() []kitwebhooks.Binding {
	return []kitwebhooks.Binding{
		{Source: source, Resolver: resolve},
	}
}
`
	migration = "-- +goose Up\nCREATE TABLE webhook_events (id bigint);\n"
)

// The wiring in a helper package under api/internal/ (ADR 0044 section 13.4).
const (
	helperAPIMain = `package main

import (
	"example.com/demo/api/internal/wiring"
	"github.com/stopyellingatme/spinup/kit/app"
)

func run() error {
	a := app.New(wiring.Options(hooks)...)
	return a.Run(ctx, nil)
}
`
	helperWorkerMain = `package main

import "example.com/demo/api/internal/wiring"

func newWorker() (*jobs.Worker, error) {
	wiring.Work(w, hooks)
	return w, nil
}
`
	helper = `package wiring

import (
	srv "github.com/stopyellingatme/spinup/kit/app"
	"github.com/stopyellingatme/spinup/kit/jobs"
	hookspkg "github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// Options mounts the vendor route.
func Options(m *hookspkg.Module) []srv.Option {
	return []srv.Option{srv.WithPublicRoute(hookspkg.Pattern, m, srv.PublicMaxBody(m.MaxBody()), srv.PublicRateLimit("webhook"))}
}

type deps struct{ Hooks *hookspkg.Module }

// Work registers the jobs.
func Work(w *jobs.Worker, d deps) {
	d.Hooks.Work(w)
}
`
)

type tree map[string]string

func baseTree() tree {
	return tree{
		apiPath:       apiMain,
		workerPath:    workerMain,
		bindingsPath:  oneBinding,
		migrationPath: migration,
	}
}

func (t tree) with(path, data string) tree {
	out := tree{}
	for k, v := range t {
		out[k] = v
	}
	if data == "" {
		delete(out, path)
	} else {
		out[path] = data
	}
	return out
}

func write(t *testing.T, files tree, packs ...string) string {
	t.Helper()
	root := t.TempDir()
	for path, data := range files {
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(data), 0o644); err != nil {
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

func TestCheck(t *testing.T) {
	t.Parallel()
	packs := []string{"base", "api", "web", "auth", "jobs", "webhooks"}
	for _, tc := range []struct {
		name    string
		files   tree
		packs   []string
		status  doctor.Status
		message string
		try     string
	}{
		{name: "missing webhook class", files: baseTree().with(apiPath, strings.Replace(apiMain, `, app.PublicRateLimit("webhook")`, "", 1)), status: doctor.Warn, message: "429", try: `app.PublicRateLimit("webhook")`},
		{name: "generated wiring", files: baseTree(), status: doctor.OK, message: okMessage},
		{name: "empty bindings", files: baseTree().with(bindingsPath, emptyBindings), status: doctor.Warn, message: "Bindings", try: "docs/build/webhooks.md"},
		{name: "nil bindings", files: baseTree().with(bindingsPath, strings.Replace(emptyBindings, "[]kitwebhooks.Binding{}\n}", "nil\n}", 1)), status: doctor.Warn, message: "Bindings"},
		{
			name:   "helper package",
			files:  baseTree().with(apiPath, helperAPIMain).with(workerPath, helperWorkerMain).with("api/internal/wiring/wiring.go", helper),
			status: doctor.OK, message: okMessage,
		},
		{
			name:   "test file is not wiring",
			files:  baseTree().with(apiPath, helperAPIMain).with("api/internal/wiring/wiring_test.go", helper),
			status: doctor.Fail, message: "app.WithPublicRoute", try: `app.WithPublicRoute(kitwebhooks.Pattern, hooks, app.PublicMaxBody(hooks.MaxBody()), app.PublicRateLimit("webhook"))`,
		},
		{
			name:   "no public route",
			files:  baseTree().with(apiPath, strings.Replace(apiMain, `app.WithPublicRoute(kitwebhooks.Pattern, hooks, app.PublicMaxBody(hooks.MaxBody()), app.PublicRateLimit("webhook")),`+"\n", "", 1)),
			status: doctor.Fail, message: "app.WithPublicRoute", try: "docs/build/webhooks.md",
		},
		{
			name:   "public route with another pattern",
			files:  baseTree().with(apiPath, strings.Replace(apiMain, "kitwebhooks.Pattern, hooks", `"POST /api/hooks/{source}", hooks`, 1)),
			status: doctor.Fail, message: "app.WithPublicRoute",
		},
		{
			name: "route mounted inside the middleware",
			files: baseTree().with(apiPath, strings.Replace(apiMain, "app.WithRoutes(hooks.Routes(authn)),",
				"app.WithRoutes(hooks.Routes(authn)),\n\t\tapp.WithRoutes(func(mux *http.ServeMux) { mux.Handle(kitwebhooks.Pattern, hooks) }),", 1)),
			status: doctor.Fail, message: "/api/webhooks/", try: "app.WithPublicRoute",
		},
		{
			name: "literal path mounted inside the middleware",
			files: baseTree().with("api/internal/routes/hooks.go", `package routes

import "net/http"

func register(mux *http.ServeMux, h http.Handler) {
	mux.HandleFunc("POST /api/webhooks/example", h.ServeHTTP)
}
`),
			status: doctor.Fail, message: "api/internal/routes/hooks.go",
		},
		{
			name: "constant path mounted inside the middleware",
			files: baseTree().with("api/internal/routes/hooks.go", `package routes

import "net/http"

const p = "/api/webhooks/retell"

func register(mux *http.ServeMux, h http.Handler) {
	mux.Handle(p, h)
}
`),
			status: doctor.Fail, message: "api/internal/routes/hooks.go",
		},
		{
			name: "local constant path mounted inside the middleware",
			files: baseTree().with("api/internal/routes/hooks.go", `package routes

import "net/http"

func register(mux *http.ServeMux, h http.Handler) {
	const p = "/api/webhooks/retell"
	mux.Handle(p, h)
}
`),
			status: doctor.Fail, message: "api/internal/routes/hooks.go",
		},
		{
			name: "constant expression of another file mounted inside the middleware",
			files: baseTree().with("api/internal/routes/paths.go", `package routes

const (
	api    = "/api"
	prefix = api + "/webhooks/"
)
`).with("api/internal/routes/hooks.go", `package routes

import "net/http"

func register(mux *http.ServeMux, h http.Handler) {
	mux.Handle("POST "+prefix+"retell", h)
}
`),
			status: doctor.Fail, message: "api/internal/routes/hooks.go",
		},
		{
			name: "constant of another package is not resolved",
			files: baseTree().with("api/internal/routes/paths.go", `package routes

const prefix = "/api/webhooks/"
`).with("api/internal/other/hooks.go", `package other

import "net/http"

func register(mux *http.ServeMux, h http.Handler) {
	mux.Handle("POST "+prefix+"retell", h)
}
`),
			status: doctor.OK, message: okMessage,
		},
		{
			name: "constant with another path",
			files: baseTree().with("api/internal/routes/hooks.go", `package routes

import "net/http"

const p = "/api/items/"

func register(mux *http.ServeMux, h http.Handler) {
	mux.Handle("GET "+p+"{id}", h)
}
`),
			status: doctor.OK, message: okMessage,
		},
		{
			name: "constant that the check cannot resolve",
			files: baseTree().with("api/internal/routes/hooks.go", `package routes

import (
	"net/http"

	"example.com/demo/api/internal/paths"
)

const p = paths.Hooks + "retell"

func register(mux *http.ServeMux, h http.Handler) {
	mux.Handle(p, h)
	mux.Handle(paths.Prefix(), h)
	mux.Handle(loop, h)
}

const loop = loop + "x"
`),
			status: doctor.OK, message: okMessage,
		},
		{
			name:   "no work call",
			files:  baseTree().with(workerPath, strings.Replace(workerMain, "hooks.Work(w)\n", "", 1)),
			status: doctor.Fail, message: "Work", try: "hooks.Work(w)",
		},
		{
			name:   "work call on another value",
			files:  baseTree().with(workerPath, strings.Replace(workerMain, "hooks.Work(w)", "other.Work(w)", 1)),
			status: doctor.Fail, message: "Work",
		},
		{name: "no bindings file", files: baseTree().with(bindingsPath, ""), status: doctor.Fail, message: bindingsPath, try: "spinup module add webhooks"},
		{name: "no Bindings function", files: baseTree().with(bindingsPath, "package webhooks\n"), status: doctor.Fail, message: "Bindings", try: "func Bindings() []kitwebhooks.Binding"},
		{name: "no migration", files: baseTree().with(migrationPath, ""), status: doctor.Fail, message: migrationPath, try: "spinup upgrade"},
		{name: "syntax error", files: baseTree().with(workerPath, "package main\nfunc {"), status: doctor.Fail, message: workerPath},
		{name: "no module", files: tree{}, packs: []string{"base", "api", "web", "auth", "jobs"}, status: doctor.Skip, message: "no webhooks module"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := packs
			if tc.packs != nil {
				p = tc.packs
			}
			got := runCheck(t.Context(), &doctor.Context{Root: write(t, tc.files, p...)})
			if got.Status != tc.status || !strings.Contains(got.Message, tc.message) || !strings.Contains(got.Try, tc.try) {
				t.Fatalf("result=%+v, want status %v with %q and Try %q", got, tc.status, tc.message, tc.try)
			}
			if got.Status == doctor.Fail && (got.Try == "" || !strings.Contains(got.Try, "docs/build/webhooks.md")) {
				t.Errorf("a failure has no fix that names the docs page: %+v", got)
			}
		})
	}
}

func TestCheckOutsideProject(t *testing.T) {
	t.Parallel()
	if got := runCheck(t.Context(), &doctor.Context{}); got.Status != doctor.Skip {
		t.Fatalf("result=%+v", got)
	}
	if got := runCheck(t.Context(), &doctor.Context{Root: t.TempDir()}); got.Status != doctor.Skip {
		t.Fatalf("result=%+v", got)
	}
}

func TestRegistered(t *testing.T) {
	t.Parallel()
	for _, check := range doctor.Checks(doctor.Local, true) {
		if check.ID == "webhooks-wired" {
			return
		}
	}
	t.Fatal("webhooks-wired is not a quick local check")
}
