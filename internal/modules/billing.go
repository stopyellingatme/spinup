package modules

// BillingNextSteps returns the steps after spinup module add billing. The wiring part starts
// with the review rule of ADR 0044 section 11.5, because a clean merge of the module branch
// already holds the lines. The browser pages of the module read GET /api/me/billing in the
// root load (ADR 0039, section 11). Both programs call the hooks of the app (ADR 0052 section 17.2).
func BillingNextSteps() string {
	return `Next: declare plans in spinup.toml, for example:
 [billing]
 default_plan = "free"
 [[billing.plans]]
 name = "free"
 features = ["basic"]
 [[billing.plans]]
 name = "pro"
 prices = ["pro_monthly", "pro_yearly"]
 features = ["basic", "export"]
 # Optional: apikeys_plan = "pro", meter = "api_calls".
 # Declare matching [apikeys] plans before using apikeys_plan.
 # A plan grants features to the tenant and no role (ADR 0043). Guard a route with billing.Require.
Next: run spinup g billing.
Next: after the merge, check api/cmd/api/main.go and api/cmd/worker/main.go, and add only what is missing. A clean merge already holds each line below one time.
Next: api/cmd/api/main.go and api/cmd/worker/main.go import:
 appbilling "<module>/api/internal/billing"
 "github.com/stopyellingatme/spinup/kit/x/billing/stripe"
 kitbilling "github.com/stopyellingatme/spinup/kit/x/billing"
 "github.com/stopyellingatme/spinup/kit/config"
 "github.com/stopyellingatme/spinup/kit/jobs"
 "log/slog"
Next: in main.go, load the Stripe secrets with kit/config. Without a key, the API starts and the billing routes answer 503:
 var billingEnv struct {
  SecretKey string ` + "`env:\"STRIPE_SECRET_KEY\"`" + `
  WebhookSecret string ` + "`env:\"STRIPE_WEBHOOK_SECRET\"`" + `
  APIBase string ` + "`env:\"STRIPE_API_BASE\"`" + `
 }
 if err := config.Load(&billingEnv); err != nil { return err }
 var stripeClient *stripe.Client
 if billingEnv.SecretKey != "" {
  var stripeOptions []stripe.Option
  if billingEnv.APIBase != "" { stripeOptions = append(stripeOptions, stripe.WithBaseURL(billingEnv.APIBase)) }
  stripeClient, err = stripe.New(billingEnv.SecretKey, stripeOptions...)
  if err != nil { return err }
 }
 jobsClient, err := jobs.New(pool)
 if err != nil { return err }
Next: after web.PublicOrigin and keyStore exist, construct the service:
 billingSvc, err := kitbilling.New(pool, appbilling.Config, stripeClient,
  kitbilling.WithJobs(jobsClient),
  kitbilling.WithPublicOrigin(web.PublicOrigin),
  kitbilling.WithWebhookSecrets(billingEnv.WebhookSecret),
  kitbilling.WithLogger(slog.Default()),
  // With the apikeys module: kitbilling.WithAPIKeys(keyStore),
 )
 if err != nil { return err }
 appbilling.Hooks(billingSvc)
Next: the call appbilling.Hooks(billingSvc) comes after kitbilling.New and before Register and Routes, in both programs.
 It registers the handlers of api/internal/billing/hooks.go for billing events, such as a failed payment.
Next: with the apikeys module, add this option to apikeys.NewStore:
 apikeys.WithSessionOnly(kitbilling.SessionPrefix)
Next: add these options to app.New:
 app.WithRoutes(billingSvc.Routes(authn)),
 app.WithCommand("billing", billingSvc.Command()),
Next: in api/cmd/worker/main.go, add this code before returning w from newWorker:
 var billingEnv struct {
  SecretKey string ` + "`" + `env:"STRIPE_SECRET_KEY"` + "`" + `
  WebhookSecret string ` + "`" + `env:"STRIPE_WEBHOOK_SECRET"` + "`" + `
  APIBase string ` + "`" + `env:"STRIPE_API_BASE"` + "`" + `
  PublicOrigin string ` + "`" + `env:"PUBLIC_ORIGIN" default:"http://localhost:5173"` + "`" + `
 }
 if err := config.Load(&billingEnv); err != nil { return nil, err }
 var stripeClient *stripe.Client
 if billingEnv.SecretKey != "" {
  var stripeOptions []stripe.Option
  if billingEnv.APIBase != "" { stripeOptions = append(stripeOptions, stripe.WithBaseURL(billingEnv.APIBase)) }
  stripeClient, err = stripe.New(billingEnv.SecretKey, stripeOptions...)
  if err != nil { return nil, err }
 }
 jobsClient, err := jobs.New(pool, jobs.WithLogger(logger))
 if err != nil { return nil, err }
 // With the apikeys module, also add these lines:
 // keyStore, err := apikeys.NewStore(pool, appapikeys.Config, apikeys.WithSessionOnly(kitbilling.SessionPrefix))
 // if err != nil { return nil, err }
 billingSvc, err := kitbilling.New(pool, appbilling.Config, stripeClient,
  kitbilling.WithJobs(jobsClient),
  kitbilling.WithPublicOrigin(billingEnv.PublicOrigin),
  kitbilling.WithWebhookSecrets(billingEnv.WebhookSecret),
  kitbilling.WithLogger(logger),
 // With the apikeys module, also add these lines:
  // kitbilling.WithAPIKeys(keyStore),
 )
 if err != nil { return nil, err }
 appbilling.Hooks(billingSvc)
 billingSvc.Register(w)
Next: with apikeys, enable the commented worker lines and import:
 appapikeys "<module>/api/internal/apikeys"
 "github.com/stopyellingatme/spinup/kit/x/apikeys"
Next: set the secrets for each deployment environment:
 spinup secrets set STRIPE_SECRET_KEY --env production < stripe-key.txt
 spinup secrets set STRIPE_WEBHOOK_SECRET --env production < stripe-webhook.txt
 Use a comma list of webhook secrets during rotation.
Next: in the Stripe Dashboard, create the products for your plans.
Next: in the Stripe Dashboard, create recurring prices with the declared lookup keys.
Next: in the Stripe Dashboard, create the api_calls meter when you enable API key metering.
Next: in the Stripe Dashboard, add /api/billing/webhook at API version 2026-10-28.endive.
 Select checkout.session.completed and checkout.session.async_payment_succeeded.
 Select customer.subscription.created, updated, deleted, paused, and resumed events.
 Select invoice.paid and invoice.payment_failed.
 Also select each type that a handler of api/internal/billing/hooks.go reads. spinup cannot check that setting.
Next: in the Stripe Dashboard, enable and configure the Customer Portal.
Next: for local work, run stripe listen --forward-to localhost:5173/api/billing/webhook.
Next: link the public navigation to /pricing. The user menu of the root layout has the Billing link.
Next: in web/src/routes/+layout.ts, check that the load calls loadBilling from #lib/billing.js for a signed-in user and returns it as billing.
Next: run spinup db migrate, then api billing check.
Next: run spinup doctor and inspect billing-drift and billing-wired.
`
}
