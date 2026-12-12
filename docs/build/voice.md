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
| `kit/x/voice` | The neutral interface `voice.Provider`, the binding helper `voice.Binding`, and the tool route `voice.ToolHandler`. |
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
| `ImportNumber(ctx, number)` | Makes a number of the texts vendor known at the voice vendor, so that `BindNumber` can use it. See [One number for calls and texts](#one-number-for-calls-and-texts). |
| `ForgetNumber(ctx, number)` | Removes an imported number at the voice vendor. A number that the vendor does not have is a success. |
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

The adapter also reads the variables of a phone trunk: `RETELL_SIP_TERMINATION_URI`, `RETELL_SIP_USERNAME`, and `RETELL_SIP_PASSWORD`.
[One number for calls and texts](#one-number-for-calls-and-texts) explains them with `TWILIO_TRUNK_SID` of the texts module.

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
`POST /_fake/numbers` with `{"number": "+15555550100"}` makes a phone number. The fake gives it the type of a number that the vendor sold, so `ImportNumber` refuses it.
The fake also serves the import, the read, and the delete of a number. `Fake.Imported` returns the termination address and the user name of an imported number.
`POST /_fake/calls` with `agent_id` and the optional fields `from`, `to`, `transcript`, `summary`, and `duration_ms` runs one call and sends its events.

Each behavior of the fake has an entry in `retellfake.Provenance`: the page of the vendor, the date, and a status.
The status `partly` or `assumed` marks a guess.
Before a real user depends on such a behavior, a test with the real vendor must prove it.

## Tools during a call

An agent can call a function of the app during a call, for example to read the status of an order.
The kit names such a function a tool.
The decisions are in ADR 0049 Part 2.

The vendor calls the tool route of the app: `POST /api/voice/tools/<name>`.
The request has a signature and no session.
The handler checks the signature, finds the tenant of the agent, runs the tool, and answers with the result.
The answer goes to the agent, and the agent can speak it.

Tools are not proven against the real vendor.
The vendor page states the header `X-Retell-Signature`, the hash HMAC-SHA256, the API key, and the raw body.
It does not state the form of the header value for a tool call, or a time window.
The adapter uses the form of an event: `v=<milliseconds>,d=<hex>` with a window of 5 minutes.
One unexported function of the adapter holds this check (entry F25 of `retellfake.Provenance`).
Before a real user depends on a tool, a test with the real vendor must prove the form.

### Give the agent a tool

`voice.ToolSpec` describes one tool:

| Field | Meaning |
| --- | --- |
| `Name` | The name. It matches `^[a-z][a-z0-9_]{0,63}$` and is unique in one agent. |
| `Description` | When the agent calls the tool. Required. |
| `Parameters` | A JSON Schema object for the arguments. Empty means a tool with no argument. |
| `URL` | The address that the vendor calls. Required. Build it with `voice.ToolURL`. |
| `Timeout` | How long the vendor waits for the answer. Zero means 10 seconds. The range is 1 to 120 seconds. |

Put the tools in `AgentSpec.Tools`.
`PutAgent` sends the list with each call, so a tool that leaves the list leaves the agent.
An empty list gives an agent with no tool.
The adapter refuses a tool with no description, no URL, a name outside the pattern, a name that another tool has, or a time limit outside 1 to 120 seconds.
It refuses the spec before it sends a call.

The adapter sends each tool with `max_retry` 0, so the vendor sends each tool request one time.
It sends `args_at_root` false, so the body holds the name, the call, and the arguments.

Save this file as `api/internal/calls/tools.go`:

```go
package calls

import (
    "context"
    "encoding/json"
    "errors"
    "net/http"
    "time"

    "github.com/jackc/pgx/v5"
    "github.com/jackc/pgx/v5/pgxpool"

    "github.com/stopyellingatme/spinup/kit/x/voice"
)

// ToolSpecs returns the tools of each agent. origin is the value of webhooks.Origin.
func ToolSpecs(origin string) ([]voice.ToolSpec, error) {
    u, err := voice.ToolURL(origin, "lookup_order")
    if err != nil {
        return nil, err
    }
    return []voice.ToolSpec{{
        Name:        "lookup_order",
        Description: "Read the status of an order. Call it when the caller says an order number.",
        Parameters:  json.RawMessage(`{"type":"object","properties":{"number":{"type":"string"}},"required":["number"]}`),
        URL:         u,
        Timeout:     10 * time.Second,
    }}, nil
}

// ToolHandler returns the handler of the tool route.
func ToolHandler(p voice.ToolCaller, db *pgxpool.Pool) (http.Handler, error) {
    return voice.ToolHandler(p, db, resolveAgent, map[string]voice.Tool{
        "lookup_order": lookupOrder(db),
    })
}

// lookupOrder reads one order of the tenant of the agent.
func lookupOrder(db *pgxpool.Pool) voice.Tool {
    return func(ctx context.Context, tenantID int64, call voice.ToolCall) (map[string]any, error) {
        var args struct {
            Number string `json:"number"`
        }
        if err := json.Unmarshal(call.Args, &args); err != nil || args.Number == "" {
            return map[string]any{"found": false, "say": "I did not get the order number. Please say it again."}, nil
        }
        var status string
        err := db.QueryRow(ctx, `SELECT status FROM orders WHERE tenant_id = $1 AND number = $2`,
            tenantID, args.Number).Scan(&status)
        if errors.Is(err, pgx.ErrNoRows) {
            return map[string]any{"found": false, "say": "I cannot find an order with this number."}, nil
        }
        if err != nil {
            return nil, err
        }
        return map[string]any{"found": true, "status": status}, nil
    }
}
```

The table `orders` is a table of the app with a `tenant_id` column.
`resolveAgent` is the resolver of the call events in `events.go`.
Add the result of `ToolSpecs` to `AgentSpec.Tools` in `PutAgent`.

### Mount the tool route

Mount the handler in `api/cmd/api/main.go` as a public route:

```go
app.WithPublicRoute(voice.ToolPattern, tools, app.PublicMaxBody(voice.ToolMaxBody), app.PublicRateLimit("webhook")),
```

`tools` is the handler of `calls.ToolHandler`.
The adapter of `retell.New` implements `voice.ToolCaller`, so pass it to `calls.ToolHandler`.
A public route is outside the session middleware and the API key middleware.
The handler uses no session guard. The signature is the only proof of the sender.
The body limit is `voice.ToolMaxBody`, 1 MiB.

The handler does these steps in this order:

| Step | Action | Answer when it fails |
| --- | --- | --- |
| 1 | Read the body. | 413 over the limit, 400 for a read error |
| 2 | Check the signature, before any database call. | 400 |
| 3 | Read the body. The name of the body must be the name of the path, and a tool with that name must exist. | 400 for a body that is not a tool call or a name that differs, 404 for an unknown tool |
| 4 | Run the resolver in a read transaction with the agent ID of the body. | 404 for `webhooks.ErrUnresolved`, 500 for each other error |
| 5 | Run the tool with the tenant of step 4, under the time limit. | 500 for an error, a panic, or a passed time limit |
| 6 | Encode the result. | 500 for a result over 15000 bytes |
| 7 | Answer 200 with `Content-Type: application/json` and the result. | |

The time limit of a tool in the handler is 10 seconds. Change it with `voice.WithToolTimeout`.
The handler stores no tool request in `webhook_events`. A person waits on the phone for the answer, so the route is synchronous.

### The tenant of a tool

The tenant comes from the agent ID of the signed body, through the resolver of the app.
The tenant never comes from the arguments.
The speech model writes the arguments from what a caller says, so a caller can say the ID of another tenant.
Do not read a tenant, a user, or a role from `call.Args`.
Put the tenant predicate with `tenantID` in each query of a tool.

The resolver query carries the annotation of the tenant-scope check:

```sql
-- name: TenantOfAgent :one
-- spinup:tenant-scope resolver: the signed agent ID of a call finds the tenant
SELECT tenant_id FROM voice_agents WHERE agent_id = $1;
```

### A tool that writes

The kit gives a tool call no deduplication.
The vendor page states no ID of one tool call, and a retry or a second request can run the tool two times.
A tool that writes must be safe for a second copy by a key of its own.
Make the key from the call ID and the values that name the thing, and put a unique constraint on it.

This example stores one callback request for each call and each number:

```sql
CREATE TABLE callback_requests (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    call_id text NOT NULL,
    number text NOT NULL,
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, call_id, number)
);
```

```go
_, err := db.Exec(ctx, `INSERT INTO callback_requests (tenant_id, call_id, number)
VALUES ($1, $2, $3) ON CONFLICT (tenant_id, call_id, number) DO NOTHING`,
    tenantID, call.Call.ID, args.Number)
```

A second copy of the request adds no row.
A tool that records a consent of the person passes one reference for one act of the person, for example the call ID.

### The answer of a tool

A tool returns a map, and the handler sends it as one JSON object.
A nil map gives `{}`.
The vendor fills the variables of the agent only from a JSON object.
The adapter refuses a result over 15000 bytes. The vendor page states a limit of 15000 characters.

The vendor treats each 2xx status as a success, and each other status as a failed call.
What the agent says after a failed call is not verified.
When the caller must hear a fixed sentence, return it in the result, for example in a field `say`.
Use an error of the tool only for a fault of the app.

An error, a panic, and a passed time limit each give 500.
No answer and no log line holds the text of an error of a tool, a panic value, or a part of the body.
The log line holds a code, the tool name, the request ID, and the Go type of the cause.

| Code | Meaning |
| --- | --- |
| `tool_error` | The tool returned an error. |
| `panic` | The tool or the resolver panicked. |
| `timeout` | The tool ran past the time limit. |
| `resolver_error` | The resolver returned an error that is not `webhooks.ErrUnresolved`. |
| `result_error` | The result could not be encoded, or it is over 15000 bytes. |

### Test a tool with the fake

The fake stores the tools of each agent. `Fake.Agent` returns them in `Tools`.
`retellfake.ToolPayload` builds the body of one tool request, and `retellfake.Sign` signs it.
A test posts the body straight to the handler.
`Fake.ToolCall` signs one tool request and posts it to the URL of the tool of the agent. It returns the status and the body of the answer.
The fake sends the request one time, also after an answer outside 2xx.

In dev, the control route `POST /_fake/tool-calls` runs one tool call.
The body holds `agent_id`, `name`, and the optional fields `args`, `call_id`, and `from_number`.
`from_number` is the caller number in the call object of the request. Use it to try a tool that reads the signed caller number.
The answer holds the status and the body of the answer of the app.
The vendor does not have this route. At the vendor a caller makes a tool call by speaking.

## One number for calls and texts

One number of a tenant can get texts through the texts vendor and calls through the voice vendor.
The texts vendor sends each call of the number to a phone trunk, and the voice vendor imports the number.
The [texts module](texts.md#buy-a-number-for-a-tenant) buys the number.
The kit makes each API call for one number. You make the trunk one time, by hand.

### Make the phone trunk

The voice vendor describes the trunk in its guide [Connect a Twilio number](https://docs.retellai.com/deploy/twilio).
The guide gives console steps only, and no API call for the trunk. So the kit does not make the trunk.
Do these steps one time for the account at the texts vendor:

1. Make one elastic SIP trunk in the console of the texts vendor.
2. Give the trunk a termination address. Let the voice vendor use it with an allowlist or with a credential list. The guide gives the address range of the allowlist.
3. Add the SIP address of the voice vendor that the guide names as the origination address.
4. Give the app the values of the trunk. The next table names the variables.

The kit holds no address range and no SIP address of a vendor. The guide is the source of both, and a copy would go out of date.

### The variables of the trunk

| Name | Secret | Default | Meaning |
| --- | --- | --- | --- |
| `TWILIO_TRUNK_SID` | no | empty | The ID of the phone trunk at the texts vendor. Empty means no trunk: `RouteCalls` returns `ErrCallsNotConfigured`. |
| `RETELL_SIP_TERMINATION_URI` | no | empty | The termination address of the trunk, as a host name. Empty means no trunk: `ImportNumber` returns `voice.ErrTrunkNotConfigured`. |
| `RETELL_SIP_USERNAME` | no | empty | The user name of the credential list of the trunk. Leave it empty with an allowlist. |
| `RETELL_SIP_PASSWORD` | yes | none | The password of the credential list of the trunk. It needs the user name, and the user name needs it. |

The termination address is a host name with no scheme, no port, and no path.
A user name with no password, a password with no user name, and an address that is not a host name stop the start.
The password goes only into the body of the import request. No error and no log line holds it.
On a VM, set the password with `spinup secrets`. In dev, put the values in `.env`.
A production value of each other variable of the table also goes into a file of the secrets directory.

### Give a number to the voice vendor

Do these three calls in this order, after the order of the number is `bought`:

| Step | Call | Effect |
| --- | --- | --- |
| 1 | `smsSvc.RouteCalls(ctx, tenantID, number)` | The texts vendor sends each call of the number to the trunk. |
| 2 | `provider.ImportNumber(ctx, number)` | The voice vendor knows the number and the trunk. |
| 3 | `provider.BindNumber(ctx, number, ref)` | The voice vendor sends each call of the number to the agent of the tenant. |

Each call is safe to do again.
`ImportNumber` and `ForgetNumber` read the number first, and the read tries up to 3 times.
The import and the delete are one request each, with no retry.
`ImportNumber` sends no agent and no label. `BindNumber` sets the agent.

The kit has no function that does the three calls together.
The packages for texts and voice do not import each other, and an app can use only one of them.
So make the three calls a step of your [flow with steps](multi-step-flows.md).
Store which call is done in your own row. After a failure, the step starts again at the call that failed.

This example adds a column to the table `tenant_setup` of the flow recipe:

```sql
-- +goose Up
ALTER TABLE tenant_setup
    ADD COLUMN calls_step text NOT NULL DEFAULT 'route' CHECK (calls_step IN ('route', 'import', 'bind', 'done'));

-- +goose Down
ALTER TABLE tenant_setup DROP COLUMN calls_step;
```

Save this file as `api/internal/calls/number.go`:

```go
package calls

import (
    "context"
    "fmt"

    "github.com/jackc/pgx/v5/pgxpool"

    kitsms "github.com/stopyellingatme/spinup/kit/x/sms"
    "github.com/stopyellingatme/spinup/kit/x/voice"
)

// HandOver gives the bought number of a tenant to the voice vendor.
// It stores each finished call in tenant_setup.calls_step, so a new run starts at the call that failed.
func HandOver(ctx context.Context, db *pgxpool.Pool, texts *kitsms.Service, p voice.Provider, tenantID int64, number string, ref voice.AgentRef) error {
    var step string
    if err := db.QueryRow(ctx, `SELECT calls_step FROM tenant_setup WHERE tenant_id = $1`, tenantID).Scan(&step); err != nil {
        return err
    }
    for step != "done" {
        var err error
        var next string
        switch step {
        case "route":
            next = "import"
            err = texts.RouteCalls(ctx, tenantID, number)
        case "import":
            next = "bind"
            err = p.ImportNumber(ctx, number)
        case "bind":
            next = "done"
            err = p.BindNumber(ctx, number, ref)
        default:
            return fmt.Errorf("calls: the step %q is not known.\nTry: set calls_step to route", step)
        }
        if err != nil {
            return err
        }
        _, err = db.Exec(ctx, `UPDATE tenant_setup SET calls_step = $3, updated_at = now()
WHERE tenant_id = $1 AND calls_step = $2`, tenantID, step, next)
        if err != nil {
            return err
        }
        step = next
    }
    return nil
}
```

The row of the flow holds the order ID and `calls_step`.
The table `voice_agents` of [Put an agent and bind a number](#put-an-agent-and-bind-a-number) holds the ref of the agent.
The texts module stores the time of step 1 in the order. The release reads it.

### Release a number with routed calls

When the calls of a number go to the trunk, the voice vendor must forget the number before the texts vendor releases it.
Otherwise the voice vendor keeps a number that the account gave back.
`BeforeRelease` sets a function that runs before each such release.
Add these lines to `api/cmd/api/main.go` and to `api/cmd/worker/main.go`, after `smsSvc` and the voice provider exist:

```go
smsSvc.BeforeRelease(func(ctx context.Context, tenantID int64, number string) error {
    if voiceProvider == nil {
        return errors.New("calls: the voice adapter has no API key, so the number stays at the voice vendor.\nTry: set RETELL_API_KEY")
    }
    return voiceProvider.ForgetNumber(ctx, number)
})
```

`ForgetNumber` deletes only an imported number. A number that the voice vendor does not have is a success.
A number that the voice vendor sold gives an error, because its delete would give the number back to the carrier.
If the function fails, the order stays `releasing`, and the worker tries again.
A program with no function refuses the release of a number with routed calls.

### Before the first real number

These points are not verified at the vendors.
Do a smoke test with a real account and a real number before a tenant depends on this path.
Check the first point first. Each other point depends on it.

1. Check that a number whose calls go to the trunk still sends and gets texts through the API of the texts vendor. If it does not, a tenant needs two numbers: one for texts, and one for the three calls above.
2. Check the status of the update of a number with a trunk, and the form of a trunk ID.
3. Record the status of a read and of a delete of a number that the voice vendor does not have.
4. Check what the delete does with an imported number, and the answer to a second import of one number.
5. Check whether the voice vendor bills an imported number, and what the texts vendor bills for a trunk and its calls.
6. Check which way of the trunk the calls in each direction need: the allowlist or the credential list.
7. A call from the agent to a person through the trunk is not covered. This path covers inbound calls only.
8. Check whether the purchase can take the trunk. The kit does not send it.

The guide of the voice vendor also has a connection test in its dashboard. Use it when you import the first number by hand.

## Limits

- The adapter repeats no call, and it sends no idempotency header. The vendor documents no idempotency value. After a failure the caller stores the ref that came back and calls `PutAgent` again. A create call whose answer was lost can leave one object with no owner at the vendor. Delete such an object in the dashboard of the vendor.
- An update call or a number call that gets 404 returns an error that wraps `voice.ErrNotFound`. Put the agent again with a zero ref. The fake in dev forgets its objects at each start.
- The adapter never publishes a version of an agent. The vendor refuses an update of a published version. Do not publish a version by hand in the dashboard of the vendor.
- Which version of an agent takes an inbound call when no version is published is not verified. A test with the real vendor must prove it.
- The interface does not cover a web call, an outbound call, the purchase of a number at the voice vendor, or the audio of a call. Buy a number of the voice vendor in its dashboard. To import a number of the texts vendor, see [One number for calls and texts](#one-number-for-calls-and-texts).

These facts are not verified, so the fake does not hold them:

- the form of the signature of a tool call (see [Tools during a call](#tools-during-a-call))
- the full field list of `call_analyzed`
- the size of an event with a long transcript
- an idempotency value for a create call
- the behavior of an empty first sentence
- the list of voice names
- which version of an agent takes an inbound call
- if an event of an agent with `basic_attributes_only` holds the transcript and the summary

## Remove the agents of a tenant

The app owns the table of agents, so the templates cannot register this hook.
With auth and jobs, register `voice.agent` in both the API and worker.
Use order 300, after connected accounts and before number release.
The recipe uses `voice_agents` from this page.

```go
func RemoveAgents(ctx context.Context, pool *pgxpool.Pool, provider voice.Provider, tenantID int64) error {
    rows, err := pool.Query(ctx, "SELECT agent_ref FROM voice_agents WHERE tenant_id=$1 ORDER BY id", tenantID)
    if err != nil { return err }
    refs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (voice.AgentRef, error) {
        var ref voice.AgentRef
        err := row.Scan(&ref)
        return ref, err
    })
    if err != nil { return err }
    for _, ref := range refs {
        if err := provider.DeleteAgent(ctx, ref); err != nil { return err }
    }
    return nil
}
```

```go
tenantAdmin.AddHook(tenants.Hook{Name: "voice.agent", Order: 300, Run: func(ctx context.Context, tenantID int64) error {
    return RemoveAgents(ctx, pool, provider, tenantID)
}})
```

Keep the refs until every delete succeeds.
The cascade removes the rows after the hooks finish.
`DeleteAgent` permits another call and treats an absent agent or model object as success.
Retell removes the agent, then its model object.
Deleting an agent does not establish a promise about stored calls.
The configured `Storage.Days` still controls vendor retention.

Use admission checks in app paths that create vendor objects.
Call `db.TenantActive` inside the transaction that admits the operation.
Cleanup hooks must not require an active tenant.
See [Tenant lifecycle](tenant-lifecycle.md) for draining and retries.

Mount each voice tool route with the public class for vendor requests:

```go
app.WithPublicRoute(voice.ToolPattern, tools, app.PublicMaxBody(voice.ToolMaxBody), app.PublicRateLimit("webhook"))
```

Use the actual route pattern and handler of the app.
The `webhook` class counts signature failures and permits valid signed requests.
The public request limit still bounds concurrent requests.
