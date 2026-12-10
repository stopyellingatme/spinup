package modules

import "github.com/stopyellingatme/spinup/internal/render"

// SMSNextSteps returns the steps after spinup module add sms (ADR 0050 section 11.4).
// The review branch already holds the wiring of the two main.go files when the merge is clean, so
// the steps start with a review, not with a paste.
func SMSNextSteps() string {
	return `Next: after the merge, check api/cmd/api/main.go and api/cmd/worker/main.go, and add only what is missing. A clean merge already holds each line below one time.
 Repair the wiring by hand only after a conflict, or when your app keeps its wiring in another file.
Next: the module needs the webhooks module. In an app with no webhooks module, run spinup module add webhooks first, and merge its branch.
Next: both main.go files import:
 appsms "<module>/api/internal/sms"
 kitsms "github.com/stopyellingatme/spinup/kit/x/sms"
 "github.com/stopyellingatme/spinup/kit/x/sms/twilio"
 "errors"
 "log/slog"
Next: api/cmd/api/main.go builds the service in the webhooks part, before kitwebhooks.New. The module gets the list as a variable:
 hookBindings := appwebhooks.Bindings()
 var twilioEnv twilio.Env
 if err := config.Load(&twilioEnv); err != nil { return err }
 var smsEnv kitsms.Env
 if err := config.Load(&smsEnv); err != nil { return err }
 smsOptions, err := smsEnv.Options()
 if err != nil { return err }
 var smsSender kitsms.Sender
 smsProvider, err := twilio.New(cfg, twilioEnv)
 switch {
 case errors.Is(err, kitsms.ErrNotConfigured):
  slog.Warn("sms: TWILIO_ACCOUNT_SID and TWILIO_AUTH_TOKEN are not set, so no text goes out and no reply arrives. Try: set both variables, then restart the API and the worker.")
 case err != nil:
  return err
 default:
  smsSender = smsProvider
  smsOptions = append(smsOptions, kitsms.WithReceiver(smsProvider))
 }
 smsSvc, err := kitsms.New(pool, smsSender, append(smsOptions, kitsms.WithLogger(slog.Default()))...)
 if err != nil { return err }
 if smsSender != nil {
  smsBinding, err := smsSvc.Binding(appsms.HandleInbound)
  if err != nil { return err }
  hookBindings = append(hookBindings, smsBinding)
 }
 hooks, err := kitwebhooks.New(pool, hookBindings, append(hooksOptions, kitwebhooks.WithJobs(jobsClient))...)
Next: app.New in api/cmd/api/main.go has this option:
 app.WithCommand("sms", smsSvc.Command()),
Next: api/cmd/worker/main.go builds the same service with the same binding in newWorker, before kitwebhooks.New. It returns nil, err for each error, passes kitsms.WithLogger(logger), and then registers the upkeep job:
 smsSvc.Work(w)
 hooks, err := kitwebhooks.New(pool, hookBindings, append(hooksOptions, kitwebhooks.WithLogger(logger))...)
Next: set TWILIO_ACCOUNT_SID and TWILIO_AUTH_TOKEN with spinup secrets. With no value the app starts, logs one warning, and sends no text.
Next: set SMS_VENDOR_STORAGE to keep or remove. With no value no text goes out.
Next: set WEBHOOK_ORIGIN to the external origin that the vendor calls, and give the vendor the address that go run ./cmd/api webhooks urls prints for twilio_sms.
Next: in dev, add this line to the list of api/cmd/fakes/main.go:
 devfakes.Fake{Name: "twilio", Handler: twiliofake.New(twiliofake.Options{}).Handler()},
Next: run spinup db migrate. It applies the kit migration 00021_sms.sql.
Next: run spinup doctor and read the sms-wired check.
Next: write the code for a reply of a person in HandleInbound in api/internal/sms/sms.go.
Next: read ` + render.DocsBase + `build/texts.md
`
}
