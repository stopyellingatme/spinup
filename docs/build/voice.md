---
title: Voice agents
parent: Build your app
nav_order: 24
---

# Voice agents

A voice vendor answers a phone call, speaks with the caller, and reports each call to the app with signed events.
The kit holds three packages for this work:

| Package | What it holds |
| --- | --- |
| `kit/x/voice` | The neutral interface `voice.Provider` and the binding helper `voice.Binding`. |
| `kit/x/voice/retell` | The adapter for Retell. It is a thin client on `kit/httpc` with no vendor SDK. |
| `kit/x/voice/retell/retellfake` | An in-memory fake of the vendor API. Tests and dev use it with no vendor account. |

Voice has no module entry and no pack.
The app imports the packages and wires them in its own code.
The agents and the calls are tables of the app.
The decisions are in ADR 0046.

Create an API app for the examples:

```console
$ spinup new sample --module example.com/sample --api-only --no-git --non-interactive
...
$ cd sample/api
$ mkdir -p internal/calls
```

## The interface

A `voice.Provider` has five methods:

| Method | What it does |
| --- | --- |
| `PutAgent(ctx, ref, spec)` | Makes the agent of `spec` when `ref` is the zero value. With a ref it changes that agent. It returns the ref to store. |
| `BindNumber(ctx, number, ref)` | Sends each inbound call of `number` to the agent of `ref`. The number is in E.164 form. |
| `Source()` | Returns the webhook source that verifies the events of the vendor. |
| `EventTypes()` | Returns the event names that `ParseEvent` maps to a neutral type. |
| `ParseEvent(payload)` | Reads a verified payload into a `voice.Event`. |

`voice.AgentSpec` describes an agent in neutral terms: a name, the instructions, the greeting, the voice, the events URL, and the storage policy.
The instructions, the greeting, the events URL, and the storage policy are required.

`voice.AgentRef` names an agent at the vendor.
Store the whole ref as one JSON value, and pass it back on the next call.
`ID` is the agent ID that each event carries.
`Parts` holds the IDs of the other vendor objects of the agent.

A `voice.Event` has a neutral type and a `voice.Call`:

| Type | Meaning |
| --- | --- |
| `voice.CallStarted` | A call began. |
| `voice.CallEnded` | A call ended. The transcript is present when the vendor sends it with this event. |
| `voice.CallSummarized` | The vendor finished its work after the call. The summary is present. |
| `voice.Other` | An event with no neutral type. |

`voice.Call` has no audio field and no cost field.
The raw payload stays in the event store of the webhooks module.

## Configure the adapter

The adapter reads these variables. Load them with `config.Load` into `retell.Env`.

| Name | Secret | Meaning |
| --- | --- | --- |
| `RETELL_API_KEY` | yes | The key for each API call and for the signature check of each event. Use the key that the vendor marks for webhooks. |
| `RETELL_API_BASE` | no | The base URL of a fake. Empty means the real API. A value in production fails the start. |
| `RETELL_VOICE_ID` | no | The voice of an agent whose spec names none. |
| `SPINUP_DEV_FAKES` | no | The address of the dev server for fakes. The adapter reads it only in dev. |

`retell.New` selects the base URL and the key with the first rule that applies:

| Case | Base URL | Key |
| --- | --- | --- |
| `RETELL_API_BASE` is set | The value. In production this fails the start. | `RETELL_API_KEY`, or `retell.DevKey` when it is empty |
| `RETELL_API_KEY` is set | `https://api.retellai.com` | `RETELL_API_KEY` |
| Both are empty, `SPINUP_ENV` is `dev`, and `SPINUP_DEV_FAKES` is set | `<SPINUP_DEV_FAKES>/retell` | `retell.DevKey` |
| Each other case | none | `retell.New` returns `voice.ErrNotConfigured` |

Outside dev the adapter does not read `SPINUP_DEV_FAKES`, so a fake never serves a real tenant.
An app that gets `voice.ErrNotConfigured` still starts.
It logs one warning, and its voice functions answer with an error.
A migration then runs with no vendor key.

On a VM, set the key with `spinup secrets`.
In dev, put it in `.env`.
A production value of `RETELL_VOICE_ID` also goes into a file of the secrets directory.

Save this file as `api/internal/calls/provider.go` from the app root:

```go
package calls

import (
    "errors"
    "log/slog"

    "github.com/stopyellingatme/spinup/kit/config"
    "github.com/stopyellingatme/spinup/kit/x/voice"
    "github.com/stopyellingatme/spinup/kit/x/voice/retell"
)

// NewProvider returns the adapter, or nil when no key is set.
func NewProvider(cfg config.Base, log *slog.Logger) (voice.Provider, error) {
    var env retell.Env
    if err := config.Load(&env); err != nil {
        return nil, err
    }
    p, err := retell.New(cfg, env)
    if errors.Is(err, voice.ErrNotConfigured) {
        log.Warn("calls: the voice adapter has no API key, so the voice functions answer with an error. Try: set RETELL_API_KEY")
        return nil, nil
    }
    if err != nil {
        return nil, err
    }
    return p, nil
}
```

## The storage policy

`AgentSpec.Storage` states what the vendor keeps of each call, and for how many days.
It has no default.
The adapter refuses a spec with no mode, with an unknown mode, or with a number of days outside 1 to 730.
It refuses the spec before it sends a call.

| Mode | What the vendor keeps | Field of the vendor |
| --- | --- | --- |
| `voice.StoreMetadata` | Only the basic facts of a call. No transcript, no recording, and no log. | `data_storage_setting` is `basic_attributes_only` |
| `voice.StoreContent` | The transcript, the recording, and the logs of a call. | `data_storage_setting` is `everything` |

`Storage.Days` goes into `data_storage_retention_days`.
The vendor deletes what it kept of a call after that number of days.
Zero is an error, and no value means "for ever".
An app that wants the longest time writes 730.

The default of the vendor applies to an agent call with no storage field.
With no `data_storage_setting`, the vendor keeps each transcript, each recording, and each log.
With no `data_storage_retention_days`, the vendor keeps them for ever, with no automatic delete.
So the adapter sends both fields with each `create-agent` call and each `update-agent` call.
It never leaves one out.
The vendor also has a third mode, `everything_except_pii`. The adapter does not send it.

This point is not verified: an event of an agent with `basic_attributes_only` can still hold the transcript and the summary.
Before the app uses `voice.StoreMetadata` and also reads a transcript from the events, a test with the real vendor must prove it.

## Put an agent and bind a number

This example keeps one agent for each tenant in the app table `voice_agents`:

```sql
CREATE TABLE voice_agents (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    agent_id text UNIQUE,
    agent_ref jsonb NOT NULL,
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id)
);
```

Save this file as `api/internal/calls/agent.go`:

```go
package calls

import (
    "context"
    "encoding/json"
    "errors"

    "github.com/jackc/pgx/v5"
    "github.com/jackc/pgx/v5/pgxpool"

    "github.com/stopyellingatme/spinup/kit/x/voice"
)

// PutAgent makes or changes the agent of a tenant, and binds the number to it.
func PutAgent(ctx context.Context, db *pgxpool.Pool, p voice.Provider, tenantID int64, number, eventsURL string) error {
    var ref voice.AgentRef
    var raw []byte
    err := db.QueryRow(ctx, `SELECT agent_ref FROM voice_agents WHERE tenant_id = $1`, tenantID).Scan(&raw)
    if err != nil && !errors.Is(err, pgx.ErrNoRows) {
        return err
    }
    if raw != nil {
        if err := json.Unmarshal(raw, &ref); err != nil {
            return err
        }
    }
    spec := voice.AgentSpec{
        Name:         "Agent of tenant",
        Instructions: "Answer the questions of the caller in short sentences.",
        Greeting:     "Hello. This call is recorded.",
        EventsURL:    eventsURL,
        Storage:      voice.Storage{Mode: voice.StoreMetadata, Days: 30},
    }
    ref, err = p.PutAgent(ctx, ref, spec)
    if errors.Is(err, voice.ErrNotFound) {
        // The vendor does not know the agent. Make it again.
        ref, err = p.PutAgent(ctx, voice.AgentRef{}, spec)
    }
    // Store the ref also after an error: it holds the parts that exist.
    data, jerr := json.Marshal(ref)
    if jerr != nil {
        return jerr
    }
    _, serr := db.Exec(ctx, `INSERT INTO voice_agents (tenant_id, agent_id, agent_ref)
VALUES ($1, NULLIF($2, ''), $3)
ON CONFLICT (tenant_id) DO UPDATE SET agent_id = excluded.agent_id, agent_ref = excluded.agent_ref`,
        tenantID, ref.ID, data)
    if err != nil || serr != nil {
        return errors.Join(err, serr)
    }
    return p.BindNumber(ctx, number, ref)
}
```

Get the events URL from the webhooks module: `Module.URL("retell")` gives `<origin>/api/webhooks/retell`.
Run the function from a sync command of the app binary or from a job.
After a failure, call it again: the stored ref tells the adapter which vendor object exists.

## Read the call events

`voice.Binding` joins the adapter with the webhooks module.
The app names no vendor event.
The binding has the source of the adapter, a resolver that reads the agent ID of the payload, and one handler for each name of `EventTypes`.
An event with another name gets the status `ignored`.
An event with no agent ID is `unresolved`.

Save this file as `api/internal/calls/events.go`:

```go
package calls

import (
    "context"
    "errors"

    "github.com/jackc/pgx/v5"

    "github.com/stopyellingatme/spinup/kit/x/voice"
    "github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// Binding returns the webhook binding of the voice adapter.
func Binding(p voice.Provider) webhooks.Binding {
    return voice.Binding(p, resolveAgent, handleCall)
}

func resolveAgent(ctx context.Context, tx pgx.Tx, agentID string) (int64, error) {
    var tenantID int64
    err := tx.QueryRow(ctx, `SELECT tenant_id FROM voice_agents WHERE agent_id = $1`, agentID).Scan(&tenantID)
    if errors.Is(err, pgx.ErrNoRows) {
        return 0, webhooks.ErrUnresolved
    }
    return tenantID, err
}

func handleCall(ctx context.Context, tx pgx.Tx, tenantID int64, ev voice.Event) error {
    if ev.Type != voice.CallEnded {
        return nil
    }
    _, err := tx.Exec(ctx, `INSERT INTO voice_calls (tenant_id, call_id, caller, ended_at, duration_ms)
VALUES ($1, $2, $3, $4, $5) ON CONFLICT (tenant_id, call_id) DO NOTHING`,
        tenantID, ev.Call.ID, ev.Call.From, ev.Call.EndedAt, ev.Call.Duration.Milliseconds())
    return err
}
```

The table `voice_calls` is another table of the app, with a unique `(tenant_id, call_id)`.
Add the binding to the list of `Bindings` in `api/internal/webhooks/webhooks.go`, so that the API and the worker use the same list.
In the sqlc files of the app, the resolver query carries the annotation of the tenant-scope check:

```sql
-- name: TenantOfAgent :one
-- spinup:tenant-scope resolver: the agent ID of a call event finds the tenant
SELECT tenant_id FROM voice_agents WHERE agent_id = $1;
```

One key signs each event of the vendor account.
The source checks the header `X-Retell-Signature`, and it refuses a signature that is more than 5 minutes old.
The key of a call event is `<event>:<call_id>`, so the module stores a second copy of an event one time only.

The body limit of the source is the limit of the webhooks module, 1 MiB by default.
If a real event with a long transcript gets the status 413 in the access log, raise `WEBHOOKS_MAX_BODY`.

## Test with the fake

The fake serves the vendor API from memory.
Its transport needs no socket.
`Fake.CheckStorage` returns an error when an agent call had no storage field.

Save this file as `api/internal/calls/agent_test.go`:

```go
package calls

import (
    "testing"

    "github.com/stopyellingatme/spinup/kit/config"
    "github.com/stopyellingatme/spinup/kit/x/voice"
    "github.com/stopyellingatme/spinup/kit/x/voice/retell"
    "github.com/stopyellingatme/spinup/kit/x/voice/retell/retellfake"
)

func TestPutAgentWithFake(t *testing.T) {
    fake := retellfake.New(retellfake.Options{})
    p, err := retell.New(config.Base{Env: "dev"}, retell.Env{APIKey: retell.DevKey, VoiceID: "test-voice"},
        retell.WithTransport(fake.Transport()))
    if err != nil {
        t.Fatal(err)
    }
    ref, err := p.PutAgent(t.Context(), voice.AgentRef{}, voice.AgentSpec{
        Instructions: "Answer in short sentences.",
        Greeting:     "Hello.",
        EventsURL:    "https://app.example.test/api/webhooks/retell",
        Storage:      voice.Storage{Mode: voice.StoreMetadata, Days: 30},
    })
    if err != nil {
        t.Fatal(err)
    }
    agent, ok := fake.Agent(ref.ID)
    if !ok || agent.DataStorageSetting != "basic_attributes_only" || agent.DataStorageRetentionDays != 30 {
        t.Fatalf("agent = %+v", agent)
    }
    if err := fake.CheckStorage(); err != nil {
        t.Fatal(err)
    }
    fake.AddNumber("+15555550100")
    if err := p.BindNumber(t.Context(), "+15555550100", ref); err != nil {
        t.Fatal(err)
    }
}
```

Run the test from `api/`:

```sh
go test -race ./internal/calls
```

To test the events, call `Fake.Call` with an `http.Client` that reaches the webhook route of a test module.
The fake sends `call_started`, `call_ended`, and `call_analyzed`, each signed with its key.
The fake refuses a call of an agent with `voice.StoreMetadata`. Reason: the content of the events of such an agent is not verified at the vendor.
Put the agent of an event test with `voice.StoreContent`.
`retellfake.Payload` and `retellfake.Sign` build one signed event that a test posts straight to a handler.
Use a phone number from the range for fiction, for example `+15555550100`.

In dev, the fake also has two control routes that the vendor does not have.
`POST /_fake/numbers` with `{"number": "+15555550100"}` makes a phone number.
`POST /_fake/calls` with `agent_id` and the optional fields `from`, `to`, `transcript`, `summary`, and `duration_ms` runs one call and sends its events.

Each behavior of the fake has an entry in `retellfake.Provenance`: the page of the vendor, the date, and a status.
The status `partly` or `assumed` marks a guess.
Before a real user depends on such a behavior, a test with the real vendor must prove it.

## Limits

- The adapter repeats no call, and it sends no idempotency header. The vendor documents no idempotency value. After a failure the caller stores the ref that came back and calls `PutAgent` again. A create call whose answer was lost can leave one object with no owner at the vendor. Delete such an object in the dashboard of the vendor.
- An update call or a number call that gets 404 returns an error that wraps `voice.ErrNotFound`. Put the agent again with a zero ref. The fake in dev forgets its objects at each start.
- The adapter never publishes a version of an agent. The vendor refuses an update of a published version. Do not publish a version by hand in the dashboard of the vendor.
- Which version of an agent takes an inbound call when no version is published is not verified. A test with the real vendor must prove it.
- The interface does not cover a function that the agent calls during a call, a web call, an outbound call, the purchase of a number, or the audio of a call. Buy or import a number in the dashboard of the vendor.

These facts are not verified, so the fake does not hold them:

- the signature of a function call during a call
- the full field list of `call_analyzed`
- the size of an event with a long transcript
- an idempotency value for a create call
- the behavior of an empty first sentence
- the list of voice names
- which version of an agent takes an inbound call
- if an event of an agent with `basic_attributes_only` holds the transcript and the summary
