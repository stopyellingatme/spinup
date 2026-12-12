package smswired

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

	appsms "example.com/demo/api/internal/sms"
	appwebhooks "example.com/demo/api/internal/webhooks"
	"github.com/stopyellingatme/spinup/kit/app"
	kitsms "github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio"
	kitwebhooks "github.com/stopyellingatme/spinup/kit/x/webhooks"
)

func run() error {
	hookBindings := appwebhooks.Bindings()
	var smsSender kitsms.Sender
	smsProvider, err := twilio.New(cfg, twilioEnv)
	switch {
	case errors.Is(err, kitsms.ErrNotConfigured):
		slog.Warn("no credential")
	case err != nil:
		return err
	default:
		smsSender = smsProvider
	}
	smsSvc, err := kitsms.New(pool, smsSender)
	if err != nil {
		return err
	}
	if smsSender != nil {
		smsBinding, err := smsSvc.Binding(appsms.HandleInbound)
		if err != nil {
			return err
		}
		hookBindings = append(hookBindings, smsBinding)
	}
	hooks, err := kitwebhooks.New(pool, hookBindings)
	if err != nil {
		return err
	}
	a := app.New(
		app.WithCommand("sms", smsSvc.Command()),
	)
	return a.Run(ctx, nil)
}
`
	workerMain = `package main

import (
	appsms "example.com/demo/api/internal/sms"
	appwebhooks "example.com/demo/api/internal/webhooks"
	"github.com/stopyellingatme/spinup/kit/jobs"
	kitsms "github.com/stopyellingatme/spinup/kit/x/sms"
	kitwebhooks "github.com/stopyellingatme/spinup/kit/x/webhooks"
)

func newWorker() (*jobs.Worker, error) {
	hookBindings := appwebhooks.Bindings()
	smsSvc, err := kitsms.New(pool, nil)
	if err != nil {
		return nil, err
	}
	smsBinding, err := smsSvc.Binding(appsms.HandleInbound)
	if err != nil {
		return nil, err
	}
	hookBindings = append(hookBindings, smsBinding)
	smsSvc.Work(w)
	hooks, err := kitwebhooks.New(pool, hookBindings)
	if err != nil {
		return nil, err
	}
	hooks.Work(w)
	return w, nil
}
`
	// helper keeps the wiring of both processes in a package under api/internal/.
	helper = `package texts

import (
	"github.com/stopyellingatme/spinup/kit/jobs"
	sms "github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

type Deps struct {
	Texts *sms.Service
}

func Wire(d Deps, w *jobs.Worker, list []webhooks.Binding) ([]webhooks.Binding, error) {
	b, err := d.Texts.Binding(nil)
	if err != nil {
		return nil, err
	}
	if w != nil {
		d.Texts.Work(w)
	}
	return append(list, b), nil
}
`
	plainMain = `package main

func run() error { return nil }
`
	scaffold  = "package sms\n"
	migration = "-- +goose Up\n"
)

func writeProject(t *testing.T, files map[string]string, packs ...string) string {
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

func generated() map[string]string {
	return map[string]string{
		apiPath:       apiMain,
		workerPath:    workerMain,
		scaffoldPath:  scaffold,
		migrationPath: migration,
	}
}

func run(t *testing.T, root string) doctor.Result {
	t.Helper()
	return runCheck(t.Context(), &doctor.Context{Root: root})
}

var smsPacks = []string{"base", "api", "auth", "jobs", "webhooks", "sms"}

func TestCheck(t *testing.T) {
	t.Parallel()
	withHelper := generated()
	withHelper[apiPath] = plainMain
	withHelper[workerPath] = plainMain
	withHelper["api/internal/texts/texts.go"] = helper

	noAPIBinding := generated()
	noAPIBinding[apiPath] = strings.Replace(apiMain, "smsSvc.Binding(appsms.HandleInbound)", "appsms.Other()", 1)

	noWorkerBinding := generated()
	noWorkerBinding[workerPath] = strings.Replace(workerMain, "smsSvc.Binding(appsms.HandleInbound)", "appsms.Other()", 1)

	noWork := generated()
	noWork[workerPath] = strings.Replace(workerMain, "smsSvc.Work(w)", "_ = smsSvc", 1)

	// A Binding call on a value that is not the texts service does not count.
	otherBinding := generated()
	otherBinding[apiPath] = strings.Replace(apiMain, "smsSvc.Binding(appsms.HandleInbound)", "other.Binding(appsms.HandleInbound)", 1)

	// The worker binding in the API directory does not count for the worker.
	onlyAPI := generated()
	onlyAPI[workerPath] = plainMain

	// A var declaration that infers the type from kitsms.New, in both processes.
	varDecl := generated()
	varDecl[apiPath] = strings.Replace(apiMain, "smsSvc, err := kitsms.New(pool, smsSender)\n\tif err != nil {\n\t\treturn err\n\t}",
		"var smsSvc, buildErr = kitsms.New(pool, smsSender)\n\tif buildErr != nil {\n\t\treturn buildErr\n\t}", 1)
	varDecl[workerPath] = strings.Replace(workerMain, "smsSvc, err := kitsms.New(pool, nil)\n\tif err != nil {\n\t\treturn nil, err\n\t}",
		"var smsSvc, buildErr = kitsms.New(pool, nil)\n\tif buildErr != nil {\n\t\treturn nil, buildErr\n\t}", 1)

	// A short declaration with other names, in both processes.
	shortDecl := generated()
	shortDecl[apiPath] = strings.ReplaceAll(strings.Replace(apiMain, "smsSvc, err := kitsms.New", "texts, textsErr := kitsms.New", 1), "smsSvc.", "texts.")
	shortDecl[workerPath] = strings.ReplaceAll(strings.Replace(workerMain, "smsSvc, err := kitsms.New", "texts, textsErr := kitsms.New", 1), "smsSvc.", "texts.")

	// A var declaration of another package call does not count.
	varOther := generated()
	varOther[workerPath] = strings.Replace(workerMain, "smsSvc, err := kitsms.New(pool, nil)", "var smsSvc, err = other.New(pool, nil)", 1)

	noScaffold := generated()
	delete(noScaffold, scaffoldPath)

	noMigration := generated()
	delete(noMigration, migrationPath)

	badSyntax := generated()
	badSyntax["api/internal/texts/texts.go"] = "package texts\nfunc {"

	for _, tc := range []struct {
		name    string
		files   map[string]string
		status  doctor.Status
		message string
		try     string
	}{
		{"generated wiring", generated(), doctor.OK, okMessage, ""},
		{"wiring in a helper package", withHelper, doctor.OK, okMessage, ""},
		{"a var declaration in both processes", varDecl, doctor.OK, okMessage, ""},
		{"a short declaration with other names", shortDecl, doctor.OK, okMessage, ""},
		{"a var declaration of another package", varOther, doctor.Fail, "api/cmd/worker/ or api/internal/ calls the method Binding", workerPath},
		{"no binding in the API", noAPIBinding, doctor.Fail, "api/cmd/api/ or api/internal/ calls the method Binding", apiPath},
		{"a binding of another value", otherBinding, doctor.Fail, "api/cmd/api/ or api/internal/ calls the method Binding", apiPath},
		{"no binding in the worker", noWorkerBinding, doctor.Fail, "api/cmd/worker/ or api/internal/ calls the method Binding", workerPath},
		{"no worker wiring", onlyAPI, doctor.Fail, "api/cmd/worker/ or api/internal/ calls the method Binding", workerPath},
		{"no upkeep job", noWork, doctor.Fail, "calls the method Work", "smsSvc.Work(w)"},
		{"no scaffold file", noScaffold, doctor.Fail, scaffoldPath + " is missing", "spinup module add sms"},
		{"no migration", noMigration, doctor.Fail, migrationPath + " is missing", "spinup upgrade"},
		{"bad syntax", badSyntax, doctor.Fail, "cannot parse api/internal/texts/texts.go", "correct the Go syntax"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := run(t, writeProject(t, tc.files, smsPacks...))
			if got.Status != tc.status || !strings.Contains(got.Message, tc.message) {
				t.Fatalf("result = %+v, want %v with %q", got, tc.status, tc.message)
			}
			if tc.status != doctor.Fail {
				return
			}
			if !strings.Contains(got.Try, tc.try) || !strings.Contains(got.Try, "docs/build/texts.md") {
				t.Errorf("Try = %q, want %q and the docs page", got.Try, tc.try)
			}
		})
	}
}

// TestCheckNoModule gives no result when the lock has no pack sms, also with no wiring at all.
func TestCheckNoModule(t *testing.T) {
	t.Parallel()
	got := run(t, writeProject(t, map[string]string{apiPath: plainMain}, "base", "api", "auth", "jobs", "webhooks"))
	if got.Status != doctor.Skip || got.Message != "no sms module" {
		t.Fatalf("result = %+v", got)
	}
	if got := run(t, ""); got.Status != doctor.Skip {
		t.Fatalf("outside a project = %+v", got)
	}
	if got := run(t, t.TempDir()); got.Status != doctor.Skip {
		t.Fatalf("no lock = %+v", got)
	}
}

func TestRegistered(t *testing.T) {
	t.Parallel()
	for _, check := range doctor.Checks(doctor.Local, true) {
		if check.ID == "sms-wired" {
			return
		}
	}
	t.Fatal("sms-wired is not a quick local check")
}
