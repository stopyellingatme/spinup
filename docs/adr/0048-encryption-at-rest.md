# ADR 0048: Encryption at rest for small secrets

Status: accepted (owner, 2026-12-12).
Date: 2026-12-10
Extends: ADR 0043 (tenancy)
Related: ADR 0013 (the OIDC sign-in and its cookie key), ADR 0049 (connected accounts, the first user)

## Context

An app that connects to an outside service for a tenant holds OAuth tokens of that tenant. A token in a database column is readable in each backup, in each replica, and for each person with read access to the database.
The kit has no encryption for a column today.

A study of the code on 2026-12-10 found these facts.

- The only authenticated encryption in the kit is the flow cookie of the OIDC sign-in (`kit/auth/oidc.go`). It uses AES-256-GCM from the standard library.
- That code makes a random key when its variable is empty. A cookie lives for minutes, so a new key at each start does no harm there. A value in a database must open after each start, so a data key must never come from that rule.
- The config loader reads a tagged field from the environment, then from the file that `<NAME>_FILE` names, then from the file `<NAME>` in the secrets directory (`kit/config/config.go`). A secret needs no new mechanism.
- The default of `SPINUP_ENV` is `production`. The kit treats only the value `dev` in a special way.
- The audit trigger of ADR 0025 copies the changed columns of a row into an event, apart from the columns that its arguments list as redacted.

The owner fixed these decisions before this ADR. They are not open here.

- The package uses the standard library only. It adds no module.
- A stored value names its key, so that a key can rotate.
- A value is bound to its place. A value that someone moves to another tenant, another row, or another column does not open.
- A plaintext secret never reaches a log, an error text, or an audit event.

## Decisions

### 1. Promise and limits

1.1 The package is new: `kit/crypt/`. It seals a small secret for one place in the database, and it opens the value again only for that place.

1.2 The package is for a value of at most 65536 bytes: a token, a client secret of a tenant, a signing key. It is not for a file, a stream, or a password. A password gets a hash (`kit/auth`). Reason: one call holds the whole value in memory, and a column with a larger value needs another design.

1.3 A sealed column cannot be searched, sorted, or compared in SQL. Two seals of one plaintext give two different values. Reason: each seal uses a new random value (3.2). An app that must find a row by a secret stores a digest in a second column, as the API keys of ADR 0030 do.

1.4 The package protects a value in the database, in a backup, and in a replica. It does not protect against a person who reads the memory or the environment of the process. The keys are in the process.

1.5 The package has no pack and no module entry. Reason: it has no table, no route, and no file from `spinup.toml`. A pack that needs it wires it in its own branch of the `main.go` templates (ADR 0049 is the first).

### 2. The API

```go
package crypt

// Context names the place of one sealed value. Each field is a part of the check (section 4).
type Context struct {
	// Table is the table name. Required.
	Table string
	// Column is the column name. Required.
	Column string
	// TenantID is the tenant of the row. It is 0 only for a table with no tenant.
	TenantID int64
	// Row names the row inside the table and the tenant: the primary key as text, or a unique key of the row.
	// It never changes for the life of the row. Required.
	Row string
}

// Keyring holds the data keys of the process. It is safe for use by many goroutines.
type Keyring struct { /* no exported field */ }

// Env holds the variable of the package. Load it with config.Load.
type Env struct {
	Keys string `env:"DATA_KEYS"`
}

// Load returns the keyring of the app by the rules of section 6. It returns ErrNoKeys when no rule gives a key.
func Load(cfg config.Base, env Env) (*Keyring, error)

// Parse reads a value in the format of DATA_KEYS (section 5). A test uses it.
func Parse(value string) (*Keyring, error)

// Seal encrypts plaintext for the place c with the primary key. The result is text for a text column.
func (k *Keyring) Seal(c Context, plaintext []byte) (string, error)

// Open decrypts a value of Seal. It succeeds only with the Context of the Seal call.
func (k *Keyring) Open(c Context, sealed string) ([]byte, error)

// Reseal returns sealed again under the primary key. changed is false, and out is sealed,
// when the value already uses the primary key.
func (k *Keyring) Reseal(c Context, sealed string) (out string, changed bool, err error)

// Primary returns the ID of the key that Seal uses. It returns the empty text for a nil keyring.
func (k *Keyring) Primary() string

// IDs returns each key ID of the keyring. The primary ID is first. It returns nil for a nil keyring.
func (k *Keyring) IDs() []string

// KeyID returns the key ID of a sealed value. It does not decrypt.
func KeyID(sealed string) (string, error)

// ErrNoKeys marks a process with no data key.
var ErrNoKeys = errors.New("crypt: no data key is set")

// ErrUnknownKey marks a value whose key is not in the keyring.
var ErrUnknownKey = errors.New("crypt: the key of the value is not in the keyring")

// ErrOpen marks a value that does not open: it is damaged, it has another format, or it belongs to another place.
var ErrOpen = errors.New("crypt: the value does not open")
```

2.1 `Seal` and `Open` take and return bytes and text, and they know no type of an app. Reason: the caller owns the column, and a helper for each type would grow with each user.

2.2 `Seal` fails for a plaintext over the limit of 1.2 and for a `Context` that breaks a rule of section 4. It does not fail for an empty plaintext. Reason: an empty value is a value, and the caller decides what `NULL` means.

2.3 `ErrOpen` has one meaning for three causes. Reason: an error that says "wrong tenant" or "wrong column" helps an attacker who moves values between rows.

2.4 A nil `*Keyring` is valid as a parameter of a module, and no method of a nil keyring panics. Each method with an error result (`Seal`, `Open`, and `Reseal`) returns an error that wraps `ErrNoKeys`. `Primary` returns the empty text, and `IDs` returns nil. Reason: an app with no key still starts (section 6), and a module must not check for nil before each call. `Primary` and `IDs` have no error result, so they cannot return `ErrNoKeys`. Their empty results are what the command `crypt status` reads to print that no key is set.

### 3. The stored format

3.1 A sealed value is text with three parts and two dots.

```text
sc1.<key id>.<data>
```

- `sc1` is the format version.
- `<key id>` is the ID of the key (5.2).
- `<data>` is unpadded base64url of these bytes: a random value of 12 bytes, then the ciphertext, then the tag of 16 bytes.

The column type is `text`. Reason: a text value shows its key ID in SQL, so the command of section 8 counts and finds the values of an old key with a prefix match, and no row must be opened for that.

3.2 The cipher is AES-256 in GCM (`crypto/aes`, `crypto/cipher`). The random value of 12 bytes comes from `crypto/rand` for each seal. The associated data is the place (section 4). Reason: the cipher is in the standard library, the kit already uses it, and GCM checks the value and the place in one step.

3.3 One key seals at most 2^32 values. The package does not count. The docs page tells the owner to rotate a key each year. Reason: with random values of 12 bytes, a repeat becomes likely only near that count. The first user writes two values for each token refresh, so one tenant with a refresh each hour makes about 17500 values in a year.

3.4 A value with another version, with a part missing, or with data that does not decode returns `ErrOpen`. A later format gets a new version name, and `Open` reads both.

### 4. The binding of a value to its place

4.1 The associated data of a value is built from its `Context`:

```text
"sc1" 0x00 <Table> 0x00 <Column> 0x00 <TenantID as decimal text> 0x00 <Row>
```

4.2 `Table` and `Column` match `^[a-z_][a-z0-9_]{0,62}$`. `Row` has 1 to 500 bytes and holds no zero byte. `TenantID` is 0 or more. A `Context` outside these rules is an error of `Seal` and of `Open`. Reason: the zero byte is the separator, so no two different places give the same bytes.

4.3 A value that is copied to another table, another column, another tenant, or another row does not open. `Open` returns `ErrOpen`. Reason: a person with write access to the database could else put the token of tenant A into a row of tenant B, and the app would use it for B.

4.4 `Row` is a key that the row has before the insert, or the primary key. A module that makes the ID in the insert uses a unique key of the row. ADR 0049 uses the provider name and the external account ID. Reason: the caller must know the place before it can seal the first value.

4.5 A change of `Table`, `Column`, or the row key is a data migration: open with the old place, seal with the new place. No rename of a sealed column is safe without that step. The docs page states this.

4.6 The `Context` is not secret and is not stored with the value. The reader of a row builds it again from the row.

### 5. The keys

5.1 The variable `DATA_KEYS` holds one or more entries with a comma between them.

```text
DATA_KEYS=<id>:<key>[,<id>:<key>...]
```

The first entry is the primary key: `Seal` uses it. Each entry can open a value. Spaces around an entry are removed.

5.2 A key ID matches `^[a-z0-9]{1,16}$`. Reason: the ID is a part of the stored text, and a dot or a colon in it would break the format.

5.3 A key is 32 random bytes in standard base64 with padding: 44 characters. The command `openssl rand -base64 32` prints one. Reason: one encoding, and the common tool makes it. The alphabet of that encoding holds no comma and no colon.

5.4 `Load` and `Parse` refuse the value, each with a `Try:` line, in each of these cases.

- No entry, or more than 16 entries.
- An entry with no colon, an ID outside the pattern, or an ID that is used two times.
- A key that does not decode, or a decoded key with a length that is not 32 bytes.
- Two entries with the same key bytes.
- A key whose 32 bytes are all the same byte.

The error names the position of the entry (`entry 2`) and the rule. It never holds the entry, the key, or a part of them. Reason: the text of a start error goes to the log.

5.5 The key is used as it is. The package derives no second key from it. Reason: one key for each ID is the smallest design, and the place is already bound by the associated data.

### 6. The start

6.1 `Load` decides in this order.

| Case | Result |
|---|---|
| `DATA_KEYS` is set | The keyring of the value. A value that breaks 5.4 is an error, in each environment. |
| `DATA_KEYS` is empty, and `cfg.Env` is `dev` | A keyring with the one key of 6.3. Its ID is `dev`. |
| `DATA_KEYS` is empty, in each other environment | `nil` and `ErrNoKeys` |

6.2 Production with no key. The generated `main.go` logs one warning with a `Try:` line and passes the nil keyring on. The app starts. Each function that needs a key fails closed: a route answers 503 with a `Try:` line, and a call from code returns an error that wraps `ErrNoKeys`. No module stores a secret as plaintext when the key is missing. Reason: the migration command and each other module must run with no key, as the app runs with no Stripe key (ADR 0032). A missing key must stop the feature, not the app, and it must never change what the database holds.

6.3 Dev with no key. The dev key is the SHA-256 digest of the text `spinup dev data key, not a secret`. It is a constant of the package, and it is public. Reason: dev must work with no setup, and a value in the dev database must open after a new start. A random key at each start would break the second rule.

6.4 The dev key never works outside dev. Outside dev, `Load` refuses an entry with the ID `dev` and an entry with the key bytes of 6.3. So a value that was sealed in dev returns `ErrUnknownKey` in production. Reason: a copy of a dev database or of a dev `.env` file must not bring a public key into production.

6.5 A value in `DATA_KEYS` that breaks a rule fails the start. Reason: a wrong key that seals new values makes rows that no correct key opens. A stop at the start is the smaller damage.

### 7. Rotation

7.1 The path. Each step is one deploy or one command.

| Step | Action | State after it |
|---|---|---|
| 1 | Add the new entry at the end of `DATA_KEYS`. Start each process again. | Each process can open a value of the new key. `Seal` still uses the old key. |
| 2 | Move the new entry to the front. Start each process again. | `Seal` uses the new key. Each old value still opens. |
| 3 | Run `crypt rotate` (section 8). | Each value uses the new key. |
| 4 | Run `crypt status`. When it shows no value under the old key, remove the old entry. Start each process again. | The old key is gone from the process. |

7.2 Step 1 is a separate step. Reason: the API and the worker do not start again at the same instant. A process that still has the old list must open what a new process sealed.

7.3 An entry that the owner removes too soon leaves values that return `ErrUnknownKey`. No module deletes or replaces such a value by itself. The owner puts the entry back. Reason: a lost value of a token cannot be made again without the user, and a missing key is an error of the operator that has a fix.

7.4 A backup holds the values of the keys of its day. The docs page tells the owner to keep each key for as long as a backup with its values can be restored, outside the database and outside the backup. Reason: a restore with a key that is gone gives rows that do not open.

7.5 The keys are not in the database, not in `spinup.toml`, and not in the lock. Reason: the purpose of the package is that the database alone is not enough.

### 8. The command and the rotators

8.1 Each owner of a sealed column gives the command a rotator.

```go
// Rotator seals the values of one owner again. The owner is a kit module or the app.
type Rotator interface {
	// Name names the owner in the output, for example "connect".
	Name() string
	// Count returns the number of sealed values for each key ID.
	Count(ctx context.Context) (map[string]int64, error)
	// Rotate seals each value that does not use the primary key again. It returns the number of values
	// that it changed and the number of values that did not open.
	Rotate(ctx context.Context, k *Keyring) (changed, failed int64, err error)
}

// Columns is a Rotator for the sealed columns of one table with a bigint primary key "id".
type Columns struct {
	Owner string
	Pool  *pgxpool.Pool
	// Table and each name of Sealed match the pattern of 4.2.
	Table  string
	Sealed []string
	// Tenant is the tenant column. Empty means a table with no tenant.
	Tenant string
	// Row is an SQL expression over the row that gives Context.Row, for example "id::text".
	// It is code of the program. It is never input.
	Row string
}

// Command returns the app command crypt.
func Command(k *Keyring, rotators ...Rotator) func(ctx context.Context, args []string) error
```

8.2 `Columns.Rotate` works in batches of 100 rows. Each batch is one transaction. It selects the rows with a value that does not start with `sc1.<primary id>.`, with `FOR UPDATE SKIP LOCKED`, opens each value, seals it again, and updates the row. Reason: a writer of the same row waits for the lock or wins it, so the command and a token refresh never overwrite each other with an old value.

8.3 A value that does not open is not changed. The command counts it, prints the table and the row ID, and goes on. It never prints a value. At the end it exits with an error when a value failed. Reason: one bad row must not stop the rotation of each other row.

8.4 The command of the app binary.

| Command | Output |
|---|---|
| `crypt status` | The primary key ID, then one line for each rotator and key ID with the number of values. With a nil keyring it prints that no key is set, and it still counts. |
| `crypt rotate` | One line for each rotator: `<name>: <changed> changed, <failed> failed`. With a nil keyring it fails with a `Try:` line. |

`crypt rotate` is safe to run two times and safe to stop. A second run changes only what is left.

8.5 The command makes no key. The docs page gives the `openssl` command. Reason: a key that a command prints is a secret in a terminal log, and the standard tool exists on each host.

8.6 The pack that owns the first sealed column mounts the command: `app.WithCommand("crypt", crypt.Command(keys, ...))`. ADR 0049 states that line. An app with its own sealed column adds its rotator to that call.

### 9. Secrets in logs, errors, and events

9.1 No error of the package holds a plaintext, a key, a sealed value, or the `Row` of a `Context`. An error can hold the table name, the column name, a key ID, and the position of an entry. Reason: `Row` can hold an account name of an outside service, and that is personal data.

9.2 `Keyring` and `Env` implement `fmt.Stringer`, `fmt.GoStringer`, `fmt.Formatter`, and `slog.LogValuer`. The `Format` method prints the `String` text for each verb. Each form prints the key IDs and no key byte, for example `crypt.Keyring(primary=k2, keys=2)`. Reason: a log line with `%v` or with a `slog` attribute of a config struct is a common accident.

9.3 The package writes no log line. Reason: a log line near a secret tends to hold it.

9.4 A test proves 9.1 and 9.2 with a marker: it seals a marker text, makes each error of the package, formats the keyring and the env with each verb, and finds the marker and the key text in no output.

### 10. Rules for a table with a sealed column

10.1 The audit trigger of a table with a sealed column lists that column as redacted, or the trigger does not fire for it. Reason: an audit event must not hold a sealed value. The value is not plaintext, but an event outlives the row, and an old value under an old key stays readable for each person who gets that key later.

10.2 A list route and a log line never return a sealed value. Reason: the value is of no use to a client, and each copy widens the place where an old key matters.

10.3 The ADR of each module with a sealed column states its `Context` for each column and gives its rotator.

### 11. The environment variables

| Name | Secret | Default | Meaning |
|---|---|---|---|
| `DATA_KEYS` | yes | none. In dev, the key of 6.3. | The data keys: `<id>:<key>` entries with a comma between them. The first entry seals. |

The value goes through `spinup secrets` on a VM and through `.env` in dev. The config loader reads it from the secrets directory with no change of a managed file.

### 12. Stability, tests, and docs

12.1 The package `crypt` is a stable package of the kit. Each exported name of sections 2 and 8 goes into `kit/api/current.txt`. The main loop adds the lines.

12.2 The tests of `Seal`, `Open`, `Parse`, and `Load` need no database and no socket. They cover: a round trip, a change of each field of the `Context` (each one gives `ErrOpen`), a changed byte in each part of the value, a value of an old key after a rotation of the list, an unknown key ID, each refusal of 5.4, the three rows of 6.1, the two refusals of 6.4, a nil keyring (2.4), and the marker test of 9.4.

12.3 The tests of `Columns` need PostgreSQL. They cover: a rotation of two columns of a test table, a second run that changes nothing, a row with a damaged value (the count of 8.3, and each other row still rotates), a row that another transaction holds with a lock (the command skips it and a second run rotates it), and a table with no tenant column.

12.4 The page new: `docs/build/encryption.md` covers: what the package protects and what it does not (1.3, 1.4), a sealed column with its `Context`, the key format with the `openssl` command, the start rules, the rotation path as numbered steps, the backup rule of 7.4, the rules of section 10, and the command. `docs/reference/configuration.md` gets the variable, and `docs/reference/app-commands.md` gets the command.

## Not done, with the reason

- No key from a key service of a cloud. Reason: the generated deploy is one VM with a secrets directory, and no user needs more. `Load` is the one place that a later source changes.
- No automatic rotation and no schedule for it. Reason: a rotation needs a new secret from the owner.
- No encryption of a whole table, of a file, or of a backup. Reason: the backup tools have their own encryption (ADR 0011), and the first user has two small columns.
- No key for each tenant. Reason: the place binds a value to its tenant (section 4), and a key for each tenant needs a key store that the kit does not have.
- No blind index for a search on a sealed column (1.3). Reason: no user needs one.
- No move of the OIDC cookie key onto this package. Reason: the cookie works, and its key has another life.

## Consequences

- A token in the database is ciphertext. A copy of the database alone does not give the token.
- A sealed value works only in its own row, column, and tenant.
- The owner has one more secret to keep. A lost key means that each value under it is lost, and each user must connect again.
- An app with no key in production starts, and each feature that needs the key answers with an error. No plaintext fallback exists.
- A key change needs four steps and no downtime.

## Notes on acceptance

- Key custody includes keys for all restorable backups (section 7.4).
- Rotation remains manual (section 7).

## Appendix A: Verification of the claims

| Claim | Evidence |
|---|---|
| AES-256-GCM is in use in the kit, with a random key as the fallback | `kit/auth/oidc.go` (`oidcRoutes`) |
| The config loader reads the environment, a named file, and the secrets directory | `kit/config/config.go` (`walk`, `secretPath`) |
| The default environment is `production` | `kit/config/config.go` (`Base.Env`) |
| An app command mounts with `app.WithCommand` | `kit/app/options.go` |
| The audit trigger takes redacted columns | `internal/templates/packs/audit/files/api/db/kit/00006_audit_events.sql` |
| The app starts with no Stripe key and warns | `internal/templates/packs/api/files/api/cmd/api/main.go.tmpl` (the billing branch) |
| The stable API file of the kit | `kit/api/current.txt` |

## Appendix B: Units

- M3c-1: the package new: `kit/crypt/` with `Columns` and the command, and the page new: `docs/build/encryption.md`. It needs no earlier unit of this step.
