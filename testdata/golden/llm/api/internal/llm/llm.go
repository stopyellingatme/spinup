// Package llm builds the language model client of the app (ADR 0053).
//
// The kit service kitllm runs each completion for one tenant. It records the
// tokens of each call and refuses a call when the tenant reached its token
// limit for the UTC day. The API process and the worker call New.
//
// Read docs/build/llm.md for the rules: the call from a job with its error
// switch, the data parts for each text that the app did not write, the limit,
// what never goes into a log, and the tests with the fake.
package llm

import (
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/config"
	kitllm "github.com/stopyellingatme/spinup/kit/x/llm"
	"github.com/stopyellingatme/spinup/kit/x/llm/anthropic"
)

// New returns the service of the app. With no key the service still exists,
// and each call returns kitllm.ErrNotConfigured. The model name is the
// variable LLM_MODEL. Never write a model name in the code.
func New(pool *pgxpool.Pool, cfg config.Base) (*kitllm.Service, error) {
	var vendorEnv anthropic.Env
	if err := config.Load(&vendorEnv); err != nil {
		return nil, err
	}
	var llmEnv kitllm.Env
	if err := config.Load(&llmEnv); err != nil {
		return nil, err
	}
	options, err := llmEnv.Options()
	if err != nil {
		return nil, err
	}
	// Each tenant gets the limit LLM_MAX_TOKENS_PER_DAY. To give a tenant
	// another limit, for example by its plan, add an option here. The limit
	// must be larger than the largest reserve of a request of the app:
	//
	//	options = append(options, kitllm.WithTenantLimit(func(ctx context.Context, tenantID int64) (int64, error) {
	//		return limitOfPlan(ctx, pool, tenantID)
	//	}))
	var provider kitllm.Provider
	vendor, err := anthropic.New(cfg, vendorEnv)
	switch {
	case errors.Is(err, kitllm.ErrNotConfigured):
		slog.Warn("llm: LLM_API_KEY and LLM_MODEL are not set, so each model call returns ErrNotConfigured. Try: set both variables, then restart the API and the worker. Read https://raw.githubusercontent.com/stopyellingatme/spinup/main/docs/build/llm.md")
	case err != nil:
		return nil, err
	default:
		provider = vendor
	}
	return kitllm.New(pool, provider, options...)
}
