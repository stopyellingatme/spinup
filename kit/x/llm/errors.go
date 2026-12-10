package llm

import (
	"errors"
	"fmt"
	"time"
)

// ErrNotConfigured marks a module with no key.
var ErrNotConfigured = errors.New("llm: no model vendor is configured, because LLM_API_KEY is not set.\nTry: set LLM_API_KEY and LLM_MODEL and restart the API and the worker")

// ErrDailyLimit marks a tenant that reached its token limit for the UTC day.
var ErrDailyLimit = errors.New("llm: the tenant reached its token limit for this UTC day.\nTry: wait for the next UTC day, or raise LLM_MAX_TOKENS_PER_DAY")

// ErrTenantNotFound marks a call for a tenant that does not exist.
var ErrTenantNotFound = errors.New("llm: the tenant does not exist.\nTry: check the tenant ID. A job of a deleted tenant returns jobs.Cancel")

// Kind is the class of a vendor error.
type Kind string

const (
	KindAuth       Kind = "auth"
	KindCredit     Kind = "credit"
	KindRequest    Kind = "request"
	KindRateLimit  Kind = "rate_limit"
	KindOverloaded Kind = "overloaded"
	KindNetwork    Kind = "network"
)

// Error is an error of a vendor call. It holds no prompt, answer, key, or vendor message.
type Error struct {
	Provider string
	Kind     Kind
	// Status is the HTTP status, or zero with no complete answer.
	Status int
	// VendorType is the type of the vendor error.
	VendorType string
	RequestID  string
	// RetryAfter is the wait requested by a 429. Zero means no usable value.
	RetryAfter time.Duration
	// Uncertain marks a try that the vendor can have billed without a complete answer.
	Uncertain bool
}

// Error describes the failure and a next action. It never includes the vendor message.
func (e *Error) Error() string {
	try := "check the request and the configured model"
	switch e.Kind {
	case KindAuth:
		try = "check the API key and its access"
	case KindCredit:
		try = "check the billing details of the vendor account"
	case KindRateLimit:
		try = "wait for the rate limit to reset"
	case KindOverloaded:
		try = "wait and try the call again"
	case KindNetwork:
		try = "check the connection and the request deadline"
	}
	return fmt.Sprintf("llm: %s completion failed: kind=%s status=%d vendor_type=%s request_id=%s\nTry: %s", e.Provider, e.Kind, e.Status, e.VendorType, e.RequestID, try)
}
