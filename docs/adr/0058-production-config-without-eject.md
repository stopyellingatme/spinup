# ADR 0058: Production configuration without an eject

Status: accepted (owner, 2026-12-12).
Date: 2026-12-10
Extends: ADR 0009 (M5 contracts: production Compose, environments, secrets), ADR 0016 section 7 (the CDN recipe)
Related: ADRs 0044 to 0054 (their environment variables), ADR 0056 section 8 (the delete list), ADR 0057 section 1.2 (`SPINUP_API_REPLICAS`)

## Context

`deploy/compose.yml` is a managed file. It sets a fixed list of variables on the services `api`, `worker`, and `migrate`. The deploy refuses a managed file with local edits. `deploy/compose.override.yml` is a seed file, but `compose.yml` includes it with `include:`, and Compose rejects a service that both files define. So an app cannot add a plain variable to the API in production, apart from `spinup eject deploy/compose.yml`.

Secrets already work. `spinup secrets set` writes a value to `secrets/<env>.enc.yaml`. The deploy writes each value as a file to `/opt/<app>/secrets/`, and Compose mounts that directory at `/run/secrets` on the three services. `kit/config` reads `/run/secrets/<NAME>` when the variable is not set.

The ADRs 0044 to 0054 add about twenty plain variables, such as `WEBHOOK_ORIGIN`, `LLM_MODEL`, and `SMS_MAX_PER_DAY`. None of them reaches production today. The docs disagree: `docs/data-handling.md` tells the reader to set a variable of `api` in `compose.override.yml`, and `docs/deploy.md` says that this fails.

## Decisions

### 1. Promise and limits

1.1 An app sets a plain variable for the services `api`, `worker`, and `migrate` of one environment in `deploy/environments/<env>.toml`. It edits no managed file.

1.2 A secret stays in `spinup secrets`. The deploy refuses a secret in the plain file.

1.3 The plain values are for deployed environments only. `spinup dev` reads the local `.env` as before.

1.4 The values apply to the three services together. Reason: the API and the worker read the same settings of one module, and two lists would drift apart.

### 2. The table `[env]`

2.1 `deploy/environments/<env>.toml` (class `scaffold`, so the file belongs to the app) gets the table `[env]`:

```toml
[env]
WEBHOOK_ORIGIN = "https://app.example.com"
LLM_MODEL = "model-name"
SMS_MAX_PER_DAY = 500
AUTH_TRUSTED_PROXIES = "private,203.0.113.0/24"
```

A value is a TOML string, integer, or boolean. The deploy writes an integer in base 10 and a boolean as `true` or `false`. Another type is an error.
Reason for this file: a value differs for each environment, and this file already holds the settings of one environment.

2.2 The parse of the file becomes strict. A key that `EnvFile` does not know is an error: "deploy/environments/<env>.toml: unknown key <key>\nTry: correct the key, or move a variable into the table [env]".
Reason: with a lax parse, a typo such as `[evn]` drops each value with no message.

2.3 The two scaffold files of the deploy pack get a commented example of the table. Existing apps get no change: no table means no value.

### 3. The rules for a name and a value

3.1 A name matches `^[A-Z][A-Z0-9_]{0,127}$`.

3.2 A value matches `^[A-Za-z0-9._:/@+=,%?&~-]*$` and has at most 4096 bytes. An empty value is allowed.
Reason: Compose reads the file with its own rules for quotes, `$`, `#`, and spaces. A value with none of these characters means the same thing in each version. A value that needs other characters is a secret or a file.

3.3 The deploy and the doctor refuse these names. Each error names the variable and the file, and ends with a `Try:` line.

| Refused name | Reason | `Try:` |
|---|---|---|
| A name that `deploy/compose.yml` sets on one of the three services: `SPINUP_ENV`, `SPINUP_BEHAVIOR_VERSION`, `SPINUP_COLOR`, `PUBLIC_ORIGIN`, `DATABASE_URL`, `SPINUP_API_REPLICAS`, `TENANT_DELETE_LIST`, `SECRETS_DIR`, and each name with the prefix `OTEL_` | The `environment:` of Compose wins over the file, so the value would have no effect. | "remove the variable: spinup deploy sets it" |
| A name with the suffix `_FILE` | It points at a file, and the secrets path owns files. | "use spinup secrets set --env <env> <NAME> without the suffix" |
| A name that holds `PASSWORD`, `SECRET`, `TOKEN`, `API_KEY`, `PRIVATE_KEY`, or `DATA_KEYS`, apart from a name of the plain list of 3.5 | It is a secret by its name. This is the pattern of the doctor check `compose-security` plus `DATA_KEYS` of ADR 0048. | "spinup secrets set --env <env> <NAME>" |
| A name that is also in `secrets/<env>.enc.yaml` | Two sources for one name are a conflict in `kit/config`. | "remove the variable from [env] or from the secrets" |
| A name with the suffix `_API_BASE` in the environment `production` | The kit fails the start with such a value (ADR 0045 section 4). | "remove the variable: an API base is for tests only" |

3.4 The list of names that Compose sets is one Go value in `internal/deploy`. A test reads `deploy/compose.yml` of the deploy pack, renders it for each module set of the golden tests, and fails when a name of an `environment:` of the three services is not in the list.
Reason: a new name in the Compose file must not open a silent override.

3.5 The plain list. One Go value in `internal/deploy` holds the names of plain variables of the kit that hold a word of the secret pattern: `LLM_MAX_TOKENS_PER_DAY` (ADR 0053). The secret rule does not refuse a name of this list. A name joins the list only through a change of the kit, with a test.
Reason: `TOKENS` in a quota name is a count, not a secret. The pattern stays strict for each other name, so a list of exact names is the smallest change.
A test reads each plain variable of the table of 6.1 and passes it through each rule of section 3. A name with a part in brackets, such as `CONNECT_<NAME>_CLIENT_ID`, gets the value `EXAMPLE` for that part. Each plain variable must pass, and each secret variable of the table must be refused.

### 4. The deploy

4.1 Preflight reads `[env]` and checks section 3. The check of the secret names uses the decrypted values that the deploy already reads.

4.2 When `[env]` holds a name and `deploy/compose.yml` has no `env_file` entry `app.env` on the service `api`, the deploy stops: "deploy/compose.yml does not read app.env, so the values of [env] would be lost\nTry: run spinup upgrade to get the current deploy pack".
Reason: an old Compose file would drop each value with no message.

Amendment (build, REV-M9c13): a project file `deploy/app.env` stops the deploy in preflight, because the deploy writes this file and would discard its values.

4.3 The deploy writes `app.env` into the release directory, next to `.env`. The first line is `# Written by spinup deploy from deploy/environments/<env>.toml. It holds no secret.` Then one line `NAME=value` for each name, in the byte order of the name. The mode is 0644. With no table, the file holds the first line only.

4.4 `release.json` gets the field `app_env_sha256` with the SHA-256 of `app.env`. `spinup deploy status` prints `app.env changed` when the value differs from the release before.

4.5 A rollback uses the `app.env` of the old release directory, as it uses the `compose.yml` of that directory.
Reason: the values belong to the release in which they were deployed.

### 5. The Compose file

5.1 `internal/templates/packs/deploy/files/deploy/compose.yml.tmpl` (managed) gets these changes:

- `env_file: [app.env]` on the services `api`, `worker`, and `migrate`. The path is next to `compose.yml` in the release directory.
- `SPINUP_API_REPLICAS: ${API_REPLICAS:-1}` in the `environment:` of `api` (ADR 0057 section 1.2).
- With the `auth` module: `TENANT_DELETE_LIST: /run/deletions/tenants.jsonl` in the `environment:` of `worker` and `migrate`, and the volume `/opt/<app>/deletions:/run/deletions` with read and write on `worker` and on `migrate` (ADR 0056 section 8.1).

Reason for write on both: the worker removes tenants and appends to the list. The service `migrate` runs the replay of ADR 0056 section 8.4 in a restore, and the replay writes the audit file of a replayed tenant into the same directory. The `api` service does not mount the directory.

5.2 The deploy creates `/opt/<app>/deletions` with the mode 0700 and the owner `DEPLOY_UID:DEPLOY_GID` before the first start of a color, when the directory does not exist.
Reason: Docker creates a missing source directory of a bind mount as `root`, and the worker runs as the deploy user.

5.3 The change of the managed file needs no codemod. The 3-way merge of `spinup upgrade` applies it.

### 6. How the variables of ADRs 0044 to 0054 reach production

6.1 A secret goes through `spinup secrets set --env <env> <NAME>`. The services read it from `/run/secrets/<NAME>` with no change. A plain value goes into `[env]`.

| Variable | ADR | Class | Way |
|---|---|---|---|
| `RETELL_API_KEY` | 0046 | secret | `spinup secrets set` |
| `DATA_KEYS` | 0048 | secret | `spinup secrets set` |
| `CONNECT_<NAME>_CLIENT_SECRET` | 0049 | secret | `spinup secrets set` |
| `TWILIO_AUTH_TOKEN` | 0050 | secret | `spinup secrets set` |
| `RETELL_SIP_PASSWORD` | 0054 | secret | `spinup secrets set` |
| `LLM_API_KEY` | 0053 | secret | `spinup secrets set` |
| `STRIPE_SECRET_KEY`, `STRIPE_WEBHOOK_SECRET` | 0032 | secret | `spinup secrets set` (as today) |
| `WEBHOOK_ORIGIN`, `WEBHOOKS_MAX_BODY`, `WEBHOOKS_RETENTION_DAYS` | 0044 | plain | `[env]` |
| `RETELL_VOICE_ID` | 0046 | plain | `[env]` |
| `CONNECT_<NAME>_CLIENT_ID` | 0049 | plain | `[env]` |
| `TWILIO_ACCOUNT_SID`, `SMS_VENDOR_STORAGE`, `SMS_MAX_PER_DAY`, `SMS_RETENTION_DAYS` | 0050 | plain | `[env]` |
| `SMS_MAX_NUMBERS`, `TWILIO_TRUNK_SID`, `RETELL_SIP_TERMINATION_URI`, `RETELL_SIP_USERNAME` | 0054 | plain | `[env]` |
| `LLM_MODEL`, `LLM_TIMEOUT`, `LLM_MAX_TOKENS_PER_DAY`, `LLM_USAGE_RETENTION_DAYS` | 0053 | plain | `[env]` |
| `TENANT_DELETE_WAIT_DAYS`, `TENANT_EXPORT_MAX_BYTES`, `TENANT_EXPORT_DAYS`, `TENANT_AUDIT_FILE_DAYS` | 0056 | plain | `[env]` |
| `TENANT_DELETE_LIST` | 0056 | plain | set by Compose (5.1) |
| `PUBLIC_RATE_LIMIT`, `PUBLIC_RATE_LIMIT_<CLASS>`, `PUBLIC_RATE_LIMIT_CLIENTS`, `PUBLIC_MAX_IN_FLIGHT` | 0057 | plain | `[env]` |
| `SPINUP_API_REPLICAS` | 0057 | plain | set by Compose (5.1) |
| `AUTH_TRUSTED_PROXIES`, `AUTH_RATE_LIMIT*` | 0016 | plain | `[env]` |

6.2 The ADR of a module names the class of each variable. A module ADR after this one states the way of each new variable in the same form.

6.3 The deploy does not check that each variable of a module has a value. Reason: the kit fails the start of a module with a missing value, with a `Try:` line, and the deploy stops at the health check before the switch of color.

### 7. The doctor check `deploy-env`

7.1 new: `internal/doctor/deployenv/`. The check reads each file `deploy/environments/*.toml` and reports:

- an error for a parse error and an unknown key (2.2),
- an error for each name or value that breaks section 3, apart from the overlap with the secrets,
- an error when a file has a non-empty `[env]` and `deploy/compose.yml` has no `env_file` entry `app.env` on `api` (4.2),
- an error for a name of `[env]` that is also a name in `secrets/<env>.enc.yaml`. The check reads the names of that file with no key, because sops keeps each name in plain text and encrypts only the values. A file that it cannot parse gives a warning, and the deploy then checks the overlap (4.1).

7.2 The check registers itself with `Register(...)` in `init()`. The main loop adds the blank import to `cmd/spinup/wire_gen.go` and the stub of the package before the unit starts.

### 8. Docs

- `docs/deploy/environments.md` gets the section "Plain variables" with the table `[env]`, the rules of section 3, and the example of 2.1.
- `docs/deploy/secrets.md` links to that section and states the split of 6.1.
- `docs/data-handling.md`: the part that sets `OTEL_EXPORTER_OTLP_ENDPOINT` in `compose.override.yml` is wrong. The new text: an `OTEL_` name is set by Compose and cannot be in `[env]`. To stop the export in production, set the monitoring profile `none` and run `spinup upgrade`.
- `docs/deploy.md`, the CDN recipe: the step "run `spinup eject deploy/compose.yml`" becomes "add `AUTH_TRUSTED_PROXIES` to `[env]`".
- `docs/reference/doctor-checks.md` gets the row of `deploy-env`.

### 9. Tests

- `LoadEnvFile`: each type of 2.1, an unknown key, and each refusal of section 3 with its `Try:` line.
- The test of 3.5: each plain variable of the table of 6.1 passes, and `LLM_MAX_TOKENS_PER_DAY` is one of them. Each secret variable of the table is refused. `LLM_API_TOKEN`, a name with a secret word and not in the list, is refused.
- The deploy flow test with the fake transport: `app.env` holds the sorted lines, `release.json` holds its hash, and a rollback reads the old file. An old `compose.yml` with a non-empty `[env]` stops the deploy before any upload.
- The list test of 3.4.
- The golden trees of the deploy pack show `env_file`, `SPINUP_API_REPLICAS`, and the delete list lines.
- A render test of `compose.yml` with the `auth` module: the delete list volume is on `worker` and on `migrate` with no `:ro`, and not on `api`.
- `deploy-env`: one case for each rule of 7.1, and a case with a sops file whose names overlap.
- The doctor check `compose-security` passes on the new Compose file.

## Not done, with the reason

- No values for one service only. Reason: 1.4.
- No value with spaces or quotes. Reason: 3.2.
- No `[env]` in `spinup.toml`. Reason: the values differ for each environment (2.1).
- No check that a module has each variable that it needs. Reason: 6.3.

## Consequences

- An app sets the plain variables of each module with no eject, and `spinup upgrade` keeps working.
- A secret that lands in `[env]` by mistake stops the deploy when its name looks like a secret. A secret with a plain name passes. The docs page says to put each credential in `spinup secrets`.
- Each release directory holds its own `app.env`, so a rollback restores the old values.
- The strict parse breaks a file with an unknown key. The error names the key.

## Notes on acceptance

- A secret with a plain name still passes the name check (section 3).
- The REV-M9c13 amendment refuses an existing project file `deploy/app.env` (section 4.2).

## Appendix A: Verification of the claims

| Claim | Evidence (read 2026-12-10) |
|---|---|
| `compose.yml` is managed, includes `compose.override.yml`, and sets a fixed `environment:` on `api`, `worker`, and `migrate` | `internal/templates/packs/deploy/pack.toml`, `internal/templates/packs/deploy/files/deploy/compose.yml.tmpl` |
| The environment files are `scaffold` | `internal/templates/packs/deploy/pack.toml` |
| `EnvFile` has `smoke_urls`, `replicas`, and `resources`, and the parse ignores other keys | `internal/deploy/flow_release.go` |
| The release `.env` holds no secret and uses one value pattern | `internal/deploy/flow_release.go` (`dotEnv`) |
| The secrets directory is mounted at `/run/secrets`, and `kit/config` reads it by default | `compose.yml.tmpl`, `kit/config/secrets_dir_test.go` |
| `compose.override.yml` cannot redefine `api` | `docs/deploy.md` (the CDN recipe) |
| `docs/data-handling.md` sets an `api` variable in `compose.override.yml` | `docs/data-handling.md` |
| The literal secret pattern of the Compose lint | `internal/doctor/composelint/composelint.go` |
| Caddy uses `round_robin` | `internal/templates/packs/deploy/files/deploy/Caddyfile.tmpl` |

## Appendix B: Units

- M9c-13: the table `[env]`, the strict parse, the refusals, `app.env`, the release hash, the Compose changes of section 5, the directory of 5.2, the doctor check, and the docs of section 8. No PostgreSQL.
