---
title: Vendor fakes in dev
parent: Build your app
nav_order: 25
---

# Vendor fakes in dev

A vendor fake is an in-memory copy of the API of a vendor.
With a fake, the app works in dev with no vendor account and no network.
You list the fakes of the app in one small program, `api/cmd/fakes/main.go`.
When that file exists, `spinup dev` starts it as the process `fakes` and gives the API its address.

A new app has no such program, so `spinup dev` starts no fakes:

```console
$ spinup new sample --module example.com/sample --api-only --no-git --non-interactive
...
$ cd sample
$ test -f api/cmd/fakes/main.go || echo "no fakes program"
no fakes program
$ mkdir -p api/cmd/fakes
```

## The `_API_BASE` rule

Each vendor adapter reads one variable `<VENDOR>_API_BASE`, for example `RETELL_API_BASE`.
An empty value means the real address of the vendor.
A value points the adapter at a fake.

| Case | Result |
| --- | --- |
| The variable is empty | The adapter calls the real address of the vendor. |
| The variable is set, and `SPINUP_ENV` is `production` | The app does not start. The error names the variable. |
| The variable is set, in each other environment | The adapter calls the value. |

A value is a URL with a host and no query and no user part.
Its scheme is `https`, or `http` for a loopback host: `localhost`, `127.0.0.0/8`, or `::1`.
So a key never goes over plain HTTP to another machine.

The production refusal keeps a fake away from a real tenant.
The generated deploy sets `SPINUP_ENV=production` for staging too.
A staging host therefore needs real vendor keys, or it runs with no vendor.

In dev you do not have to set `<VENDOR>_API_BASE`.
When the variable and the key of the vendor are empty, an adapter reads `SPINUP_DEV_FAKES` and calls `<SPINUP_DEV_FAKES>/<name>`.
An adapter reads `SPINUP_DEV_FAKES` only when `SPINUP_ENV` is `dev`.
[Voice agents](voice.md#configure-the-adapter) shows the full order of the rules for one adapter.

## The fakes program

Save this file as `api/cmd/fakes/main.go`.
It serves the voice fake under the prefix `/retell/`:

```go
// Command fakes serves the vendor fakes of the app in dev. spinup dev starts it.
package main

import (
    "github.com/stopyellingatme/spinup/kit/x/devfakes"
    "github.com/stopyellingatme/spinup/kit/x/voice/retell"
    "github.com/stopyellingatme/spinup/kit/x/voice/retell/retellfake"
)

func main() {
    devfakes.Main(devfakes.Fake{Name: "retell", Handler: retellfake.New(retellfake.Options{Key: retell.DevKey}).Handler()})
}
```

Each `devfakes.Fake` has a name and an `http.Handler`.
The name is the path prefix. The handler sees each path with the prefix removed.
A path with no known prefix gets 404.
To add a fake, add one `devfakes.Fake` to the call.

`devfakes.Main` reads two variables:

| Variable | What it does |
| --- | --- |
| `SPINUP_ENV` | Must be `dev`. Each other value stops the program with an error. |
| `SPINUP_DEV_FAKES_ADDR` | The listen address, for example `127.0.0.1:8089`. It must be a loopback address. |

The program of the API imports no fake.
So a fake cannot run in a production binary.
Do not import a fake package in `api/cmd/api` or `api/cmd/worker`.

## The process `fakes`

When `api/cmd/fakes/main.go` exists, `spinup dev` does these steps:

1. It takes a port for the fakes. The first choice is 8089. If 8089 is in use, it takes a free port.
2. It saves the port in `.spinup/dev.json` as `fakes`.
3. It runs `go run ./cmd/fakes` in `api/` with `SPINUP_ENV=dev` and `SPINUP_DEV_FAKES_ADDR=127.0.0.1:<port>`.
4. It gives the API, the worker, and the migration step `SPINUP_DEV_FAKES=http://127.0.0.1:<port>`.
5. It prints the address with the other addresses.

<!-- doctest: skip -->
```console
$ spinup dev --no-web
...
API      http://localhost:8080
Mailpit  http://localhost:8025
Fakes    http://127.0.0.1:8089
```

The lines of the process start with `fakes`.
If the process stops, the command starts it again, as it does for the other processes.
A Go change does not restart the fakes. The fakes keep their objects while the API reloads.

A fake sends events to the events URL of the object, for example the webhook route of the app.
In dev that address is `http://localhost:<PORT>`, the address of the API.
`spinup dev` never sets `WEBHOOK_ORIGIN`, so a fake on the same machine reaches the API with no tunnel.
See [Signed webhooks](webhooks.md).

## Commands that you run by hand

A command that you run yourself, for example a sync command of the app binary, does not get the variables of `spinup dev`.
Put this line in `.env` to give it the fakes:

```sh
SPINUP_DEV_FAKES=http://127.0.0.1:8089
```

If `spinup dev` prints another port for `Fakes`, use that port in the line.

## The control routes of the voice fake

The voice fake has two routes that the vendor does not have.
With them you make a call appear in the app with no vendor account.
Each route is under the prefix of the fake.

| Route | Body | What it does |
| --- | --- | --- |
| `POST /retell/_fake/numbers` | `{"number": "+15555550100"}` | Makes a phone number that the app can bind to an agent. |
| `POST /retell/_fake/calls` | `agent_id`, and the optional `from`, `to`, `transcript`, `summary`, and `duration_ms` | Runs one call. The fake sends `call_started`, `call_ended`, and `call_analyzed` to the events URL of the agent. It answers with the `call_id`. It answers 400 for an agent that stores metadata only, because the event content of such an agent is not verified. |

<!-- doctest: skip -->
```console
$ curl -s -X POST http://127.0.0.1:8089/retell/_fake/numbers -d '{"number": "+15555550100"}'
{"number":"+15555550100"}
$ curl -s -X POST http://127.0.0.1:8089/retell/_fake/calls -d '{"agent_id": "agent_1", "transcript": "Hello."}'
{"call_id":"call_1"}
```

Use a phone number from the range for fiction, for example `+15555550100`.
A call for an agent that the fake does not know gets 404.

## A fake forgets its objects

A fake keeps its objects in memory.
Each start of `spinup dev` gives an empty fake.
After a new start, put the agents and the numbers again, for example with the sync command of the app.
An update call for an object that the fake forgot gets 404, and the adapter returns a "not found" error.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| `SPINUP_ENV is "", and the fakes run only in dev` | You ran the program outside `spinup dev`. | Start it with `spinup dev`, or set `SPINUP_ENV=dev`. |
| `SPINUP_DEV_FAKES_ADDR is empty` | The program has no listen address. | Start it with `spinup dev`, or set `SPINUP_DEV_FAKES_ADDR=127.0.0.1:8089`. |
| `is not a loopback address` | The address is not `localhost`, `127.0.0.0/8`, or `::1`. | Use a loopback address. A fake must not serve another machine. |
| The app starts in production with an error that names `RETELL_API_BASE` | A `_API_BASE` variable is set in production. | Remove the variable. |
| An adapter reports that no key is set in dev | The fakes do not run, or `SPINUP_DEV_FAKES` is empty. | Add `api/cmd/fakes/main.go`, or put the `.env` line above. |

## See also

- [Voice agents](voice.md): the voice adapter and its fake
- [Outbound HTTP clients](http-clients.md): the client of each adapter
- [`dev`](../commands/dev.md): the local stack
- [Configuration](../reference/configuration.md#vendor-fakes-and-the-voice-adapter): the variables
