# ADR 0046: The voice provider interface, the first adapter, and fakes in dev

Status: accepted (owner, 2026-12-12).
It was proposed and revised on 2026-12-10 after the review of the main loop, which accepted all ten findings.
Date: 2026-12-10
Extends: ADR 0044 (signed webhooks), ADR 0045 (the outbound HTTP client)
Related: ADR 0032 section 5 (the fake `stripefake`, the pattern for each vendor fake)

## Context

An app with a phone agent uses a voice vendor. The vendor answers the call, speaks with the caller, and reports each call to the app with signed events.
The app must set up one agent for each tenant, bind a phone number to the agent, and read the events.
The kit has no voice code today.

The owner fixed these decisions before this ADR. They are not open here.

- The kit holds a neutral interface and one adapter. The first adapter is for Retell.
- The kit holds no vendor SDK. An adapter is a thin client, as the Stripe client is.
- Each vendor has a fake in the kit. Each behavior of a fake has a provenance note: the vendor page and the date.
- Each adapter reads an `_API_BASE` variable, so that dev and tests point at the fake.
- Dev works with no vendor account.

The vendor facts in this ADR come from the public pages of the vendor, read on 2026-12-10. No account was made and no vendor API was called. Section 6 lists each fact with its page. A fact with the status "not verified" is a guess, and the design stays open to it.

A study of the code on 2026-12-10 found these facts.

- The only starter of a fake outside a Go test is a testscript command (`internal/testutil/scripttest/stripefake_test.go`). `spinup dev` starts no fake.
- `spinup dev` starts the processes `api`, `worker`, and `web` (`internal/devloop/run.go`). It passes the environment of the shell to each one and adds a few names.

## Decisions

### 1. Promise and limits

1.1 The packages. The interface is new: `kit/x/voice/`. The adapter is new: `kit/x/voice/retell/`. The fake is new: `kit/x/voice/retell/retellfake/`. The dev server for fakes is new: `kit/x/devfakes/`.

1.2 The interface covers what the first app needs: put an agent, bind a number, verify and read the call events. It does not cover a function that the agent calls during a call, a web call, an outbound call, the purchase of a number, or the audio of a call.

1.3 The package `voice` imports no adapter, and no exported name of it holds a vendor word. A test states both rules. Reason: no second adapter exists to prove that the interface is neutral, so the test guards what can be guarded.

1.4 Voice has no pack and no module entry. An app imports the packages and wires them in its own code. Reason: the feature has no kit table, no route of its own, no page, and no file from `spinup.toml`. A pack would add a module entry, a golden tree, two scripts, and a doctor check with nothing to hold. The agents and the calls of an app are app tables.

### 2. The interface

```go
package voice

// Provider is one voice vendor.
type Provider interface {
	// Name is the stable name of the adapter, for example "retell". It is also the name of the webhook source.
	Name() string
	// PutAgent makes the agent of spec when ref is the zero value. With a ref it changes that agent to spec.
	// It returns the ref to store. After an error it returns the ref of the parts that exist.
	PutAgent(ctx context.Context, ref AgentRef, spec AgentSpec) (AgentRef, error)
	// BindNumber sends each inbound call of number to the agent of ref. number is in E.164 form.
	BindNumber(ctx context.Context, number string, ref AgentRef) error
	// Source returns the webhook source that verifies the events of the vendor (ADR 0044 section 3).
	Source() webhooks.Source
	// EventTypes returns the event names of the vendor that ParseEvent maps to a neutral type.
	EventTypes() []string
	// ParseEvent reads a verified payload into the neutral form.
	ParseEvent(payload []byte) (Event, error)
}

// AgentSpec describes one agent in neutral terms.
type AgentSpec struct {
	// Name is a label for the dashboard of the vendor. It can be empty.
	Name string
	// Instructions is the prompt of the agent. Required.
	Instructions string
	// Greeting is the first sentence that the agent speaks. Required.
	Greeting string
	// Voice is the voice name of the vendor. Empty means the default voice of the adapter.
	Voice string
	// EventsURL is the address that gets the events of the agent. Required.
	EventsURL string
	// Storage states what the vendor keeps of each call, and for how long. Required (2.7).
	Storage Storage
}

// StorageMode states what a vendor keeps of a call.
type StorageMode string

const (
	// StoreMetadata: the vendor keeps only the basic facts of a call. It keeps no transcript, no recording, and no log.
	StoreMetadata StorageMode = "metadata"
	// StoreContent: the vendor keeps the transcript, the recording, and the logs of a call.
	StoreContent StorageMode = "content"
)

// Storage is the storage policy of an agent at the vendor.
type Storage struct {
	// Mode is required. The zero value is refused.
	Mode StorageMode
	// Days is the number of days after which the vendor deletes what it kept of a call. Required: 1 or more.
	// Zero is refused. The field has no value that means "for ever".
	Days int
}

// AgentRef names one agent at the vendor. The app stores it and passes it back.
type AgentRef struct {
	// ID is the agent ID that the events of the vendor carry.
	ID string `json:"id"`
	// Parts holds the IDs of the other vendor objects of the agent. The adapter owns the names.
	Parts map[string]string `json:"parts,omitempty"`
}

// EventType is a neutral event name.
type EventType string

const (
	// CallStarted: a call began.
	CallStarted EventType = "call.started"
	// CallEnded: a call ended. The transcript is present when the vendor sends it with this event.
	CallEnded EventType = "call.ended"
	// CallSummarized: the vendor finished its work after the call. The summary is present.
	CallSummarized EventType = "call.summarized"
	// Other: an event that has no neutral type.
	Other EventType = ""
)

// Event is one call event.
type Event struct {
	Type EventType
	Call Call
}

// Call holds what an event says about one call. A field that the event does not hold has its zero value.
type Call struct {
	// ID is the call ID of the vendor.
	ID string
	// AgentID is AgentRef.ID of the agent of the call.
	AgentID string
	// Inbound is true for a call that the agent received.
	Inbound bool
	// From and To are phone numbers in E.164 form, or empty for a call with no phone number.
	From string
	To   string
	StartedAt time.Time
	EndedAt   time.Time
	Duration  time.Duration
	// Transcript is the text of the call.
	Transcript string
	// Summary is the summary that the vendor wrote.
	Summary string
}

// ErrNotFound marks an agent or a number that the vendor does not know.
var ErrNotFound = errors.New("voice: the vendor does not know this object")
// ErrNotConfigured marks an adapter with no credential.
var ErrNotConfigured = errors.New("voice: the adapter has no API key")
```

2.1 `PutAgent` is one method for the make and the change. Reason: the caller is a sync command or a job that runs again after a failure. With one method the caller stores the ref that came back and calls again, and it needs no knowledge of which vendor object is missing.

2.2 `AgentRef.Parts` exists because an agent can be more than one object at a vendor. The app stores the ref as one JSON value. Reason: the app then needs no column for each vendor object.

2.3 `Greeting` is required. Reason: an app with a legal notice at the start of a call always sets one. The vendor page of 2026-12-10 says that an empty first sentence makes the agent wait for the caller, and that a missing one lets the agent write its own. The fake does not model the two cases (6.6).

2.4 `Call` has no field for the audio of a call. Reason: the first app keeps no audio. The missing field does not stop the vendor: a vendor can record a call and keep the recording by its own default. The storage policy of 2.7 controls what the vendor keeps.

2.5 `Call` has no cost field. Reason: which event holds the cost is not verified, and no user needs it yet. The raw payload stays in the event store for the retention time, so a later field can be read from stored events.

2.6 The binding helper joins the interface with the webhooks module. The app names no vendor event.

```go
// ResolveAgent finds the tenant of an agent ID. It returns webhooks.ErrUnresolved for an unknown agent.
type ResolveAgent func(ctx context.Context, tx pgx.Tx, agentID string) (tenantID int64, err error)

// HandleCall works one call event of a tenant.
type HandleCall func(ctx context.Context, tx pgx.Tx, tenantID int64, ev Event) error

// Binding returns the webhook binding of p: its source, a resolver that reads the agent ID of the payload,
// and one handler for each name of p.EventTypes.
func Binding(p Provider, resolve ResolveAgent, handle HandleCall) webhooks.Binding
```

An event with another name gets the status `ignored` (ADR 0044 section 4.5). An event with no agent ID is unresolved.

2.7 The storage policy. `AgentSpec.Storage` is required: a mode and a number of days. Each adapter sends the policy with each call that makes an agent and with each call that changes one. It refuses a value that its vendor cannot hold. Reason: a vendor has its own default, and a field that the adapter leaves out gets that default. The default of the first vendor is to keep each transcript, each recording, and each log, with no end (3.13).

Zero days is an error. No value of the neutral interface means "for ever". An app that wants the longest time writes the largest number that its adapter accepts. Reason: a number that someone forgot must never become storage with no end for the calls of a third party.

### 3. The Retell adapter

3.1 The adapter and its config.

```go
package retell

// DevKey is the API key that the adapter and the fake use in dev.
const DevKey = "dev-fake-key"

// Env holds the variables of the adapter. Load it with config.Load.
type Env struct {
	APIKey   string `env:"RETELL_API_KEY"`
	APIBase  string `env:"RETELL_API_BASE"`
	VoiceID  string `env:"RETELL_VOICE_ID"`
	DevFakes string `env:"SPINUP_DEV_FAKES"`
}

// New returns the adapter. It returns voice.ErrNotConfigured when no rule of 3.2 gives a key.
func New(cfg config.Base, env Env, opts ...Option) (*Provider, error)

// WithTransport replaces the network. A test passes the transport of the fake.
func WithTransport(t http.RoundTripper) Option
// WithClock sets the clock of the signature check.
func WithClock(now func() time.Time) Option
```

`*Provider` implements `voice.Provider`. Its name is `retell`.

3.2 The base URL and the key, in this order.

| Case | Base URL | Key |
|---|---|---|
| `RETELL_API_BASE` is set | The value, by `httpc.APIBase` (ADR 0045 section 4). In production this fails the start. | `RETELL_API_KEY`, or `DevKey` when it is empty |
| `RETELL_API_KEY` is set | The real API | `RETELL_API_KEY` |
| Both are empty, `cfg.Env` is `dev`, and `SPINUP_DEV_FAKES` is set | `<SPINUP_DEV_FAKES>/retell` | `DevKey` |
| Each other case | none: `voice.ErrNotConfigured` | none |

Outside dev the adapter does not read `SPINUP_DEV_FAKES`. Reason: a fake must never serve a real tenant.

3.3 An app that gets `ErrNotConfigured` still starts. It logs one warning with a `Try:` line, and its voice functions answer with an error. Reason: the billing module does the same with no Stripe key, and a migration must run with no vendor key.

3.4 The calls. Each one is one `httpc` call with the header `Authorization: Bearer <key>` and a JSON body.

| Method of the interface | Vendor calls |
|---|---|
| `PutAgent`, zero ref | `POST /create-retell-llm` with `general_prompt` (the instructions) and `begin_message` (the greeting). Then `POST /create-agent` with `response_engine` (the type `retell-llm` and the `llm_id`), `voice_id`, `agent_name`, `webhook_url`, `webhook_events`, `data_storage_setting`, and `data_storage_retention_days` (3.13). |
| `PutAgent`, ref with the part `llm` and no ID | `PATCH /update-retell-llm/{llm_id}`, then `POST /create-agent`. |
| `PutAgent`, full ref | `PATCH /update-retell-llm/{llm_id}`, then `PATCH /update-agent/{agent_id}` with the same agent fields, the two storage fields included. |
| `BindNumber` | `PATCH /update-phone-number/{number}` with `inbound_agents` as one entry: the agent ID and the weight 1. |

The ref holds `ID` (the `agent_id`) and `Parts["llm"]` (the `llm_id`).

3.5 `webhook_events` is always the list `call_started`, `call_ended`, `call_analyzed`. Reason: the app then does not depend on the default list of the vendor.

3.6 A spec with no storage mode, with a mode that is not one of the two names, or with `Storage.Days` outside 1 to 730 is refused before a call. An empty voice with no `RETELL_VOICE_ID` is refused before a call. Each error ends with a `Try:` line.

3.7 A new try. The adapter repeats no call by itself. It sends no idempotency header, so the standard transport also sends no write a second time (ADR 0045 section 2.7). Reason: the vendor documents no idempotency value (not verified), so a repeat of a create call could make a second object. After a failure the caller stores the ref that came back and calls `PutAgent` again. A create call whose answer was lost can leave one object with no owner at the vendor. The docs page states this limit.

3.8 A 404 answer of an update call or of the number call returns an error that wraps `voice.ErrNotFound`. The app then puts the agent with a zero ref. Reason: the fake in dev forgets its objects at each start (section 5), and a real agent can be deleted in the dashboard of the vendor.

3.9 The adapter never publishes a version of an agent. An update of a published version is refused by the vendor. The docs page tells the owner not to publish a version by hand. Which version takes an inbound call when none is published is not verified. The real-vendor smoke of the app must prove it.

3.10 The source. `Source()` returns a `webhooks.Source` with the name `retell`.

- `Verify` reads the header `X-Retell-Signature`. The value has the form `v=<timestamp in milliseconds>,d=<hex digest>`. The digest is HMAC-SHA256 with the API key over the raw body followed by the timestamp text. The check compares in constant time. It refuses a timestamp that is more than 5 minutes from `Request.Now`.
- `Meta` reads `event` and `call.call_id`. For one of the three events of 3.5 the key is `<event>:<call_id>`. For each other event the key is `<event>:<call_id>:<the first 16 hex characters of the SHA-256 of the body>`. A body with no `event` or no `call_id` is an error. Reason: the vendor says to treat the event name with the call ID as the identity of an event, and it says that this does not hold for an event that repeats during one call.

3.11 One key signs each event of the account. The key is the API key that the vendor marks for webhooks. It is not for each tenant. The tenant comes from the agent ID of the payload.

3.12 `ParseEvent` uses `webhooks.DecodeJSON`. The map of the fields:

| Neutral field | Payload field |
|---|---|
| `Event.Type` | `event`: `call_started`, `call_ended`, `call_analyzed` give the three neutral types in that order. Each other name gives `Other`. |
| `Call.ID`, `Call.AgentID` | `call.call_id`, `call.agent_id` |
| `Call.Inbound` | `call.direction` is `inbound` |
| `Call.From`, `Call.To` | `call.from_number`, `call.to_number` |
| `Call.StartedAt`, `Call.EndedAt` | `call.start_timestamp`, `call.end_timestamp` (milliseconds) |
| `Call.Duration` | `call.duration_ms` |
| `Call.Transcript` | `call.transcript` |
| `Call.Summary` | `call.call_analysis.call_summary` |

3.13 The storage policy at this vendor. The adapter sends both fields with each `create-agent` call and with each `update-agent` call. It never leaves one out.

| Neutral value | Field of the vendor |
|---|---|
| `StoreMetadata` | `data_storage_setting` is `basic_attributes_only` |
| `StoreContent` | `data_storage_setting` is `everything` |
| `Storage.Days` | `data_storage_retention_days`. The vendor accepts 1 to 730. |

The defaults of the vendor, from the pages `api-references/create-agent` and `api-references/update-agent`, read on 2026-12-10: with no `data_storage_setting` the value `everything` applies, and the vendor stores the transcripts, the recordings, and the logs. With no `data_storage_retention_days` the vendor keeps the data for ever, with no automatic delete. The vendor has a third mode, `everything_except_pii`. The adapter does not send it.

Not verified: if an event of an agent with `basic_attributes_only` still holds the transcript and the summary. The real-vendor smoke of the app must prove it before the app uses `StoreMetadata` and also reads a transcript from the events.

### 4. The environment variables

| Name | Secret | Default | Meaning |
|---|---|---|---|
| `RETELL_API_KEY` | yes | none | The key for each API call and for the signature check of each event. |
| `RETELL_API_BASE` | no | empty | A base URL of a fake. Empty means the real API. A value in production fails the start. |
| `RETELL_VOICE_ID` | no | none | The voice of an agent whose spec names none. |
| `SPINUP_DEV_FAKES` | no | none | The address of the dev server for fakes. `spinup dev` sets it (section 5). An adapter reads it only in dev. |
| `SPINUP_DEV_FAKES_ADDR` | no | none | The listen address of the process `fakes`. `spinup dev` sets it. |

The key goes through `spinup secrets` on a VM and through `.env` in dev. Until a later ADR gives the deploy a way to pass a plain variable, a production value of `RETELL_VOICE_ID` goes into a file of the secrets directory.
The storage policy is a field of the spec (2.7). An app that wants a variable for it defines its own.

### 5. Fakes in dev

5.1 The package `devfakes` serves each fake of an app from one listener.

```go
package devfakes

// Fake is one vendor fake.
type Fake struct {
	// Name is the path prefix, for example "retell".
	Name string
	// Handler serves the API of the vendor. It sees each path with the prefix removed.
	Handler http.Handler
}

// Serve serves each fake under /<name>/ on addr until ctx ends. addr must be a loopback address.
func Serve(ctx context.Context, addr string, fakes ...Fake) error

// Main is the body of the dev program. It reads SPINUP_ENV and SPINUP_DEV_FAKES_ADDR, and it calls Serve.
// It exits with an error when SPINUP_ENV is not dev.
func Main(fakes ...Fake)
```

5.2 The app owns one small program, `api/cmd/fakes/main.go`. The owner writes it from the docs page. It lists the fakes that the app uses:

```go
package main

func main() {
	devfakes.Main(devfakes.Fake{Name: "retell", Handler: retellfake.New(retellfake.Options{Key: retell.DevKey}).Handler()})
}
```

Reason: the program of the API then imports no fake, so a fake cannot run in a production binary. No pack owns the file, because the list of fakes depends on the adapters that the app uses.

5.3 `spinup dev` starts the process `fakes` when the file `api/cmd/fakes/main.go` exists. The command is `go run ./cmd/fakes` in `api/`. The dev loop takes a port for it from its allocator, with 8089 as the first choice, and records it in `.spinup/dev.json` as `fakes`. It gives the process `SPINUP_ENV=dev` and `SPINUP_DEV_FAKES_ADDR=127.0.0.1:<port>`. It gives the API, the worker, and the migration step `SPINUP_DEV_FAKES=http://127.0.0.1:<port>`. It prints the address with the other addresses. With no such file the dev loop does nothing new.

5.4 A fake keeps its state in memory. A new start of `spinup dev` gives an empty fake. Reason: a state file would need a format and a cleanup. The rule of 3.8 lets a sync command put its agents again.

5.5 A command that the owner runs by hand in dev, for example a sync command of the app binary, gets the fake when `.env` holds `SPINUP_DEV_FAKES=http://127.0.0.1:8089`. The docs page states this, and it states that the dev loop prints another port when 8089 is in use.

5.6 `spinup dev` never sets `WEBHOOK_ORIGIN` (ADR 0044 section 8.3). In dev the external origin is the localhost address of the API. So a fake on the same machine reaches the webhook route with no tunnel.

5.7 The Stripe fake does not move into this flow in this step. Reason: the billing module works in dev with no key (its routes answer 503), and the move is a change of the billing wiring.

### 6. The fake and its provenance

6.1 The fake follows `stripefake`.

```go
package retellfake

type Options struct {
	// Key is the API key that the fake accepts and signs with. Empty means retell.DevKey.
	Key string
	// Now is the clock. Zero means time.Now.
	Now func() time.Time
	// Client sends the events. Zero means a client with a time limit of 10 seconds.
	Client *http.Client
}

func New(o Options) *Fake
// Handler serves the API of the vendor and the control routes of 6.3.
func (f *Fake) Handler() http.Handler
// Transport returns a transport that serves each request from the fake with no socket.
func (f *Fake) Transport() http.RoundTripper
// Requests returns each API request that the fake got: method, path, and body.
func (f *Fake) Requests() []Request
// FailNext makes the next request on path answer with status.
func (f *Fake) FailNext(path string, status int)
// Agent returns the stored agent with its prompt, greeting, voice, events URL, event list, storage setting, and retention days.
// A retention of 0 means that the vendor would keep the data for ever.
func (f *Fake) Agent(id string) (Agent, bool)
// AddNumber makes a phone number that BindNumber can use.
func (f *Fake) AddNumber(number string)
// Number returns the agent ID that the number is bound to.
func (f *Fake) Number(number string) (agentID string, ok bool)
// CheckStorage returns an error that names the first create or update call of an agent
// with no data_storage_setting or no data_storage_retention_days. It returns nil when each call had both.
func (f *Fake) CheckStorage() error
// Publish marks the current version of an agent as published.
func (f *Fake) Publish(agentID string) error
// Call runs one synthetic call: it sends call_started, call_ended, and call_analyzed to the events URL of the agent.
func (f *Fake) Call(ctx context.Context, c CallInput) (callID string, err error)
// Sign returns the header value for body at the time at.
func Sign(key string, body []byte, at time.Time) string
// Payload returns the body of one event for a call. A test posts it straight to a handler.
func Payload(event string, c CallInput, callID string) []byte

// CallInput describes a synthetic call.
type CallInput struct {
	AgentID    string
	From       string
	To         string
	Transcript string
	Summary    string
	Duration   time.Duration
}
```

6.2 Each payload that the fake builds is synthetic. The kit holds no recorded payload. A phone number in a test is a number from the range that is reserved for fiction, for example `+15555550100`.

6.3 The control routes, for dev. `POST /_fake/numbers` with `{"number": "..."}` calls `AddNumber`. `POST /_fake/calls` with the fields of `CallInput` calls `Call` and answers with the call ID. Reason: an owner with no vendor account can make a call appear in the app with one request.

6.4 The provenance. The fake exports the list. The test `TestProvenance` fails for an entry with no date or with an unknown status, for a `verified` or `partly` entry with no page, for an `assumed` or `control` entry with no reason, and for a route of the fake that no entry names. The control routes of 6.3 are routes of the fake.

```go
// Fact is one behavior of the fake and its source.
type Fact struct {
	ID       string // "F1"
	Behavior string
	// URL is the page. It can be empty for the status "assumed" and is empty for "control".
	URL      string
	// Reason says why the fake behaves so. Required for "assumed" and "control".
	Reason   string
	Date     string // the day the page was read or the choice was made, for example 2026-12-10
	Status   string // "verified", "partly", "assumed", or "control"
}

// Provenance lists each behavior of the fake.
var Provenance []Fact
```

`verified` means that the page states the behavior. `partly` means that the page states a part, and the entry says which part is a guess. `assumed` means that no page states it, and the fake picks the simple behavior. Such an entry can have no page, and it states its reason. `control` means a route of the fake itself, which the vendor does not have.

6.5 The entries. Each page is under `https://docs.retellai.com/`, and each one was read on 2026-12-10. That day is also the date of each entry with no page.

| ID | Behavior of the fake | Page | Status |
|---|---|---|---|
| F1 | Each API call needs the header `Authorization: Bearer <key>`. | `api-references/create-agent` | verified |
| F2 | A call with no key or a wrong key answers 401. | `api-references/create-agent` | partly: the body of the answer is a guess |
| F3 | `POST /create-retell-llm` accepts `general_prompt` and `begin_message`, and answers 201 with `llm_id`. | `api-references/create-retell-llm` | verified |
| F4 | `PATCH /update-retell-llm/{llm_id}` answers 200. | `api-references/create-retell-llm` and the update page beside it | verified |
| F5 | `POST /create-agent` needs `response_engine` and `voice_id`. It accepts `agent_name`, `webhook_url`, `webhook_events`, `data_storage_setting` (`everything`, `everything_except_pii`, or `basic_attributes_only`), and `data_storage_retention_days` from 1 to 730. It answers 201 with `agent_id`, `version`, and `is_published`. | `api-references/create-agent` | verified |
| F6 | A create call with a required field missing answers 400. | `api-references/create-agent` | assumed: the page does not state the status. Reason: 400 is the usual status for a missing field. |
| F7 | `PATCH /update-agent/{agent_id}` accepts the agent fields of F5, the two storage fields included, and answers 200 with the agent. | `api-references/update-agent` | verified |
| F8 | An update of a published version is refused. The fake answers 400. | `api-references/update-agent` | partly: the page states the rule, and the status is a guess |
| F9 | An update call or a number call for an unknown ID answers 404. | none | assumed. Reason: 404 is the usual status for an unknown ID, and the adapter maps it to `voice.ErrNotFound` (3.8). |
| F10 | `PATCH /update-phone-number/{phone_number}` accepts `inbound_agents`, a list of entries with `agent_id` and `weight`. The weights must add up to 1. It answers 200. | `api-references/update-phone-number` | verified |
| F11 | An event is a POST with a JSON body that has `event` and `call`. | `features/webhook` | verified |
| F12 | The default events of an agent are `call_started`, `call_ended`, and `call_analyzed`. | `features/webhook` and `api-references/create-agent` | verified |
| F13 | The `call` object has `call_id`, `agent_id`, `call_status`, `direction`, `from_number`, `to_number`, `start_timestamp`, `end_timestamp`, `duration_ms`, `transcript`, and `call_analysis.call_summary`. The times are in milliseconds. | `api-references/get-call` | verified for the call object of the API |
| F14 | `call_started` holds no end time and no transcript. `call_ended` holds the transcript. `call_analyzed` also holds the summary. | `features/webhook` | partly: the page does not list the fields of each event |
| F15 | The header `X-Retell-Signature` has the form `v=<milliseconds>,d=<hex>`: HMAC-SHA256 with the API key over the body followed by the timestamp. A receiver accepts a window of 5 minutes. | `features/secure-webhook` | verified |
| F16 | The sender waits 10 seconds for an answer, and each 2xx status is a success. After a failure it sends the event again, up to 3 times. | `features/webhook` | verified. The wait between two tries is a guess: the fake does not wait. |
| F17 | The base address of the API is `https://api.retellai.com`. | `api-references/update-agent` | verified: the page names it the production server |
| F18 | An agent call with no `data_storage_setting` stores `everything`. An agent call with no `data_storage_retention_days` stores no end of the retention. | `api-references/create-agent`, `api-references/update-agent` | verified |
| F19 | A storage setting outside the three names, or a number of days outside 1 to 730, answers 400. | `api-references/create-agent` | partly: the page states the values, and the status is a guess |
| F20 | `POST /_fake/numbers` makes a phone number. | none | control. Reason: an owner with no vendor account needs a number in dev. The vendor sells a number in its dashboard. |
| F21 | `POST /_fake/calls` runs one synthetic call and sends its events. | none | control. Reason: an owner with no vendor account needs a call in dev. At the vendor a person makes the call. |

6.6 Not verified, and so not in the fake: the signature of a function call during a call, the full field list of `call_analyzed`, the size of an event with a long transcript, an idempotency value for a create call, the behavior of an empty first sentence (the page `api-references/create-retell-llm` of 2026-12-10 now states it, and the adapter never sends one, 2.3), the list of voice names, which version of an agent takes an inbound call, and if an event of an agent with `basic_attributes_only` holds the transcript and the summary (3.13).

6.7 The body limit of the source is the limit of the webhooks module, 1 MiB by default. Reason: the size of an event with a long transcript is not verified. An owner raises `WEBHOOKS_MAX_BODY` when a real event is refused with 413. The access log shows that status.

### 7. Tests and docs

7.1 The tests of the adapter use `Fake.Transport`. They bind no socket. One test of the fake uses a real listener for `Call`, with a handler of the test as the target.

7.2 The flow test of the three packages together needs PostgreSQL. It builds a webhooks module with `voice.Binding`, lets the fake send the three events of one call, runs the jobs with `webhookstest.Run`, and checks that the handler saw each event once with the tenant of the agent. A second copy of each event changes nothing. An event with a wrong signature gets 400.

7.3 The page new: `docs/build/voice.md` covers the interface, the adapter with its variables, the binding helper, a test with the fake, the storage policy of 2.7 and 3.13 with the default of the vendor, the limits of section 3, and the list of 6.6. The page new: `docs/build/vendor-fakes.md` covers the `_API_BASE` rule, the program `api/cmd/fakes/main.go`, the process `fakes` of `spinup dev`, and the control routes. `docs/commands/dev.md` names the new process.

7.4 The storage test. After `PutAgent` with a zero ref, and after `PutAgent` with a full ref, `Fake.Agent` holds the setting and the days of the spec, and `Fake.CheckStorage` returns nil. A spec with no mode, and a spec with zero days, fail before any call: `Fake.Requests` is empty. A raw agent call to the fake with no storage field stores `everything` and a retention of 0, and `CheckStorage` then returns an error.

## Not done, with the reason

- No function that the agent calls during a call. Reason: its signature rule is not verified, and its first user comes in the next step. A route for it mounts with `app.WithPublicRoute` (ADR 0044 section 10.3).
- No second adapter. Reason: no user needs one.
- No storage mode that removes personal data from what the vendor keeps. Reason: the two modes cover the first app, and the detection of a vendor is not a promise that the neutral interface can make.
- No pack (1.4).
- No purchase of a phone number at the voice vendor. Reason: the owner does that in the dashboard of the vendor. ADR 0054 section 11 has the import.
- No state file for the fake (5.4).

## Consequences

- An app talks to the voice vendor through five methods and one binding helper.
- An app must state what the vendor keeps of a call and for how many days. No default exists, and the default of the vendor never applies.
- `spinup dev` works with no vendor account. One request to the fake makes a call appear.
- The fake states what it knows and what it guesses. A real-vendor smoke must prove each `partly` and `assumed` entry before a real user depends on it.
- A new vendor fake joins the dev program with one line.

## Notes on acceptance

- ADR 0049 Part 2 adds tool calls.
- ADR 0054 section 11.5 adds number import and removal.
- ADR 0056 section 4.7 adds agent deletion.
- The live checks of sections 3.9 and 3.13 remain open.

## Appendix A: Verification of the claims

| Claim | Evidence |
|---|---|
| The fake pattern | `kit/x/billing/stripe/stripefake/fake.go`, `docs/adr/0032-billing.md` section 5 |
| The thin client pattern | `kit/x/billing/stripe/client.go` |
| The only starter of a fake is a script command | `internal/testutil/scripttest/stripefake_test.go` |
| The dev processes and their environment | `internal/devloop/run.go` |
| The app starts with no Stripe key | `internal/templates/packs/api/files/api/cmd/api/main.go.tmpl` (the billing branch) |
| The vendor facts | section 6.5 |

## Appendix B: Units

- M2c-7: the packages `voice`, `retell`, and `retellfake`, and the page new: `docs/build/voice.md`. After M2c-2 and M2c-5.
- M2c-8: the package `devfakes`, the process `fakes` of `spinup dev`, the test that `spinup dev` never sets `WEBHOOK_ORIGIN`, and the page new: `docs/build/vendor-fakes.md`. After M2c-6 and M2c-7.
