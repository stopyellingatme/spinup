package modules

import "github.com/stopyellingatme/spinup/internal/render"

// LLMNextSteps returns the steps after spinup module add llm (ADR 0053 section 10.4).
// The review branch already holds the wiring of the two main.go files when the merge is clean, so
// the steps start with a review, not with a paste. The steps name no model of the vendor.
func LLMNextSteps() string {
	return `Next: after the merge, check api/cmd/api/main.go and api/cmd/worker/main.go, and add only what is missing. A clean merge already holds each line below one time.
 Repair the wiring by hand only after a conflict, or when your app keeps its wiring in another file.
Next: both main.go files import:
 appllm "<module>/api/internal/llm"
Next: api/cmd/api/main.go builds the service before app.New:
 llmSvc, err := appllm.New(pool, cfg)
 if err != nil { return err }
 _ = llmSvc // Pass this service to the handlers of the app that call a model.
Next: api/cmd/worker/main.go passes cfg to newWorker, and newWorker gets the parameter cfg config.Base.
 newWorker builds the same service before jobsapp.Register, returns nil, err for an error, and registers the daily prune job:
 llmSvc, err := appllm.New(pool, cfg)
 if err != nil { return nil, err }
 llmSvc.Work(w)
Next: to call a model from a job, add the field LLM *kitllm.Service to Deps in api/internal/jobs/deps.go, and pass the service:
 jobsapp.Register(w, jobsapp.Deps{DB: pool, LLM: llmSvc})
Next: set LLM_API_KEY with spinup secrets, and set LLM_MODEL to a model name from the models page of the vendor.
 With no key the app starts, logs one warning, and each model call returns ErrNotConfigured. A key with no LLM_MODEL stops the start.
Next: in dev, add this line to the list of api/cmd/fakes/main.go. Then the app needs no key in dev:
 devfakes.Fake{Name: "anthropic", Handler: llmfake.New(llmfake.Options{Key: anthropic.DevKey, Models: []string{anthropic.DevModel}}).Handler()},
Next: run spinup db migrate. It applies the kit migration 00024_llm_usage.sql.
Next: to give a tenant another daily limit, add kitllm.WithTenantLimit in api/internal/llm/llm.go.
Next: read ` + render.DocsBase + `build/llm.md
`
}
