package modules

import (
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/render"
	"github.com/stopyellingatme/spinup/internal/templates"
)

func TestSelectSMS(t *testing.T) {
	t.Parallel()
	lock := manifest.New()
	lock.Packs = []string{"base", "api", "web", "auth", "jobs", "webhooks"}
	lock.Answers = map[string]any{"app_name": "demo", "module": "example.com/demo", "db_version": "18"}
	got, err := Select(t.Context(), SelectOptions{Config: &project.Config{}, Lock: lock, FS: templates.Embedded(), Names: []string{"sms"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Added, ",") != "sms" || len(got.Required) != 0 {
		t.Fatalf("selection=%+v", got)
	}
	if _, ok := embedPageSources["sms"]; ok {
		t.Error("the sms module has an embed page, and ADR 0050 section 11.1 gives it none")
	}
}

func TestSMSNextSteps(t *testing.T) {
	t.Parallel()
	steps := SMSNextSteps()
	// The steps start with the review rule of ADR 0044 section 11.5 for both main.go files.
	first, _, _ := strings.Cut(steps, "\n")
	for _, want := range []string{"api/cmd/api/main.go", "api/cmd/worker/main.go", "only what is missing"} {
		if !strings.Contains(first, want) {
			t.Errorf("the first line %q has no %q", first, want)
		}
	}
	for _, want := range []string{
		"spinup module add webhooks first",
		`appsms "<module>/api/internal/sms"`,
		`kitsms "github.com/stopyellingatme/spinup/kit/x/sms"`,
		`"github.com/stopyellingatme/spinup/kit/x/sms/twilio"`,
		"hookBindings := appwebhooks.Bindings()",
		"var twilioEnv twilio.Env",
		"config.Load(&twilioEnv)",
		"var smsEnv kitsms.Env",
		"config.Load(&smsEnv)",
		"smsOptions, err := smsEnv.Options()",
		"smsProvider, err := twilio.New(cfg, twilioEnv)",
		"errors.Is(err, kitsms.ErrNotConfigured)",
		"kitsms.WithReceiver(smsProvider)",
		"smsSvc, err := kitsms.New(pool, smsSender,",
		"smsBinding, err := smsSvc.Binding(appsms.HandleInbound)",
		"hookBindings = append(hookBindings, smsBinding)",
		"kitwebhooks.New(pool, hookBindings,",
		`app.WithCommand("sms", smsSvc.Command()),`,
		"smsSvc.Work(w)",
		"TWILIO_ACCOUNT_SID",
		"TWILIO_AUTH_TOKEN",
		"SMS_VENDOR_STORAGE",
		"WEBHOOK_ORIGIN",
		"api/cmd/fakes/main.go",
		`devfakes.Fake{Name: "twilio", Handler: twiliofake.New(twiliofake.Options{}).Handler()}`,
		"spinup db migrate",
		"00021_sms.sql",
		"spinup doctor",
		"sms-wired",
		"api/internal/sms/sms.go",
		render.DocsBase + "build/texts.md",
	} {
		if !strings.Contains(steps, want) {
			t.Errorf("missing %q", want)
		}
	}
	// The owner reviews the merge. The steps never ask for a paste with no check, and they do not
	// say that module add leaves main.go alone.
	for _, gone := range []string{"paste", "Paste", "does not change main.go", "leaves main.go", "leaves the main.go"} {
		if strings.Contains(steps, gone) {
			t.Errorf("the next steps hold %q", gone)
		}
	}
	for _, line := range strings.Split(strings.TrimSuffix(steps, "\n"), "\n") {
		if !strings.HasPrefix(line, "Next: ") && !strings.HasPrefix(line, " ") {
			t.Errorf("the line %q is not a Next: line or an indented line", line)
		}
	}
}
