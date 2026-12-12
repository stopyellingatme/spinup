---
title: Encryption at rest
parent: Build your app
nav_order: 26
---

# Encryption at rest

Use `kit/crypt` to keep a small secret in a database column, such as an OAuth token of a tenant.
The package seals a value for one place: a table, a column, a tenant, and a row.
It opens the value again only for that place.
The package uses AES-256-GCM from the Go standard library. It writes no log line.

## What it protects

A sealed value is safe in the database, in each backup, and in each replica.
A person with read access to the database sees text such as `sc1.k2.<data>`, not the secret.
A person with write access cannot move a value to another tenant, row, or column. The moved value does not open.

The package has limits:

- It does not protect against a person who reads the memory or the environment of the process. The keys are in the process.
- You cannot search, sort, or compare a sealed column in SQL. Two seals of one plaintext give two different values.
- If you must find a row by a secret, store a digest of the secret in a second column, as [API keys](api-keys.md) do.
- A value has at most 65536 bytes. Use it for a token, a client secret, or a signing key. Do not use it for a file or a password. A password gets a hash.

## Seal a column

This example keeps one token for each vendor of each tenant.
Add a migration with a `text` column for the sealed value:

```sql
CREATE TABLE vendor_tokens (
    id bigserial PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants (id),
    vendor text NOT NULL,
    token text NOT NULL,
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, vendor)
);
```

The `Context` names the place of each value.
`Row` must be a key that the row has before the insert, so the vendor name is the row key here.
A `Row` never changes for the life of the row.

Save this file as `api/internal/vault/store.go` from the app root:

```go
package vault

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/crypt"
)

// Store keeps one token for each vendor of each tenant.
type Store struct {
	pool *pgxpool.Pool
	keys *crypt.Keyring
}

func New(pool *pgxpool.Pool, keys *crypt.Keyring) *Store {
	return &Store{pool: pool, keys: keys}
}

// place returns the Context of the token of one vendor of one tenant.
// The vendor name is the row key: the row has it before the insert.
func place(tenantID int64, vendor string) crypt.Context {
	return crypt.Context{Table: "vendor_tokens", Column: "token", TenantID: tenantID, Row: vendor}
}

// Put seals the token and stores it. With no key, Seal fails, and Put stores nothing.
func (s *Store) Put(ctx context.Context, tenantID int64, vendor, token string) error {
	sealed, err := s.keys.Seal(place(tenantID, vendor), []byte(token))
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO vendor_tokens (tenant_id, vendor, token) VALUES ($1, $2, $3)
ON CONFLICT (tenant_id, vendor) DO UPDATE SET token = EXCLUDED.token`, tenantID, vendor, sealed)
	return err
}

// Get reads the token and opens it.
func (s *Store) Get(ctx context.Context, tenantID int64, vendor string) (string, error) {
	var sealed string
	err := s.pool.QueryRow(ctx, `SELECT token FROM vendor_tokens WHERE tenant_id = $1 AND vendor = $2`,
		tenantID, vendor).Scan(&sealed)
	if err != nil {
		return "", err
	}
	token, err := s.keys.Open(place(tenantID, vendor), sealed)
	if err != nil {
		return "", err
	}
	return string(token), nil
}

// Rotator gives the command crypt the sealed column of the table.
func (s *Store) Rotator() crypt.Rotator {
	return crypt.Columns{Owner: "vendor_tokens", Pool: s.pool, Table: "vendor_tokens",
		Sealed: []string{"token"}, Tenant: "tenant_id", Row: "vendor"}
}
```

The reader builds the `Context` again from the row. The `Context` is not secret, and the table does not store it.
`Seal` fails for a `Context` with a table or column name outside `^[a-z_][a-z0-9_]{0,62}$`.
It also fails for an empty `Row`, a `Row` over 500 bytes, and a `Row` with a zero byte.

## Test the binding

Save this file as `api/internal/vault/store_test.go` from the app root.
The test makes its own key, so it needs no variable and no database.

```go
package vault

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/stopyellingatme/spinup/kit/crypt"
)

// testKeys makes a keyring with a random key. The key exists only in the test.
func testKeys(t *testing.T) *crypt.Keyring {
	t.Helper()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	keys, err := crypt.Parse("t1:" + base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func TestPlaceBindsTheTenant(t *testing.T) {
	keys := testKeys(t)
	sealed, err := keys.Seal(place(1, "example"), []byte("value"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keys.Open(place(2, "example"), sealed); !errors.Is(err, crypt.ErrOpen) {
		t.Fatalf("a value of tenant 1 opens for tenant 2: %v", err)
	}
}
```

Run the test from `api/` after you save both files:

```sh
go test -race ./internal/vault
```

## Make a key

The keys are in the variable `DATA_KEYS`. Each entry is `<id>:<key>`, with a comma between two entries.
The first entry is the primary key: `Seal` uses it. Each entry can open a value.

```text
DATA_KEYS=<id>:<key>[,<id>:<key>...]
```

An ID has 1 to 16 lowercase letters and digits, such as `k1`.
A key is 32 random bytes in standard base64 with padding: 44 characters.
This command prints a new key:

```sh
openssl rand -base64 32
```

On a VM, set the value with `spinup secrets`. In dev, put it in `.env`.
Never put a key in the database, in `spinup.toml`, or in a file that git tracks.

The start fails for a value that breaks a rule. These rules apply:

- The value has 1 to 16 entries.
- Each entry has a colon, and each ID is used one time.
- Each key decodes to 32 bytes, and no two entries have the same key.
- A key does not have the same byte 32 times.
- A key holds no line break.
- A value of only white space has no entry. It is not an empty value.

The error names the entry, such as `entry 2`, and the rule. It never shows the key.

## The start rules

`crypt.Load` reads `DATA_KEYS` and `SPINUP_ENV`:

| Case | Result |
| --- | --- |
| `DATA_KEYS` is set | The keyring of the value, in each environment. A value that breaks a rule fails the start. |
| `DATA_KEYS` is empty, and `SPINUP_ENV` is `dev` | A public dev key with the ID `dev`. A dev value opens after each start. |
| `DATA_KEYS` is empty, in each other environment | No keyring, and the error `crypt.ErrNoKeys`. |

Only the empty text is empty. A value of only white space is set, and the start fails in each environment.

With no key in production, the app starts and logs one warning.
Each function that needs a key fails: a route answers 503, and a call returns an error that wraps `crypt.ErrNoKeys`.
No module stores a secret as plaintext when the key is missing.

The dev key never works outside dev. Outside dev, the start fails for an entry with the ID `dev` and for an entry with the dev key.
So a copy of a dev database or a dev `.env` file brings no public key into production.

Mount the command `crypt` with each rotator of your app.
This part of `main.go` shows the pattern:

```go
var cryptEnv crypt.Env
if err := config.Load(&cryptEnv); err != nil {
	return err
}
keys, err := crypt.Load(cfg, cryptEnv)
if errors.Is(err, crypt.ErrNoKeys) {
	slog.Warn("crypt: DATA_KEYS is not set, so no secret can be sealed. Try: set DATA_KEYS, then restart.")
} else if err != nil {
	return err
}
store := vault.New(pool, keys)
// Add this option to app.New:
// app.WithCommand("crypt", crypt.Command(keys, store.Rotator())),
```

When a module with a sealed column, such as `connect`, already mounts the command, add your rotator to that call.

## Rotate a key

Rotate each key one time each year, and at once when a key leaks.
Each step is one deploy or one command:

1. Add the new entry at the end of `DATA_KEYS`. Start each process again. Each process can now open a value of the new key, and `Seal` still uses the old key.
2. Move the new entry to the front. Start each process again. `Seal` now uses the new key, and each old value still opens.
3. Run `crypt rotate`. Each value now uses the new key.
4. Run `crypt status`. When it shows no value under the old key, remove the old entry. Start each process again.

Do step 1 as a separate step. The API and the worker do not start again at the same instant.
A process that still has the old list must open what a new process sealed.

<!-- doctest: skip -->
```console
$ go run ./cmd/api crypt status
primary key: k2
vendor_tokens k2: 12
vendor_tokens k1: 3
$ go run ./cmd/api crypt rotate
vendor_tokens: 3 changed, 0 failed
```

`crypt rotate` works in batches of 100 rows, and it locks each row that it changes.
It skips a row that another transaction holds. Run it again to rotate that row.
You can stop the command and run it again. A second run changes only what is left.

A value that does not open stays as it is. The command prints the table, the row ID, and the column, and it goes on.
At the end, it fails when a value did not open. It never prints a value.

If you remove an entry too soon, the values of that key do not open. No module deletes or replaces such a value.
Put the entry back, then run `crypt rotate` again.

## Keep each key for your backups

A backup holds the values of the keys of its day.
Keep each old key for as long as you can restore a backup with its values.
Keep the keys outside the database and outside the backups.
A restore with a key that is gone gives rows that do not open.

## Rules for a sealed column

- List the sealed column as redacted in the trigger of the [audit trail](../audit.md) of its table, or do not audit the column.
- Never return a sealed value from a list route or write it to a log line.
- A change of the table name, the column name, or the row key is a data migration. Open each value with the old place, then seal it with the new place. A rename with no such step makes values that do not open.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| `crypt: no data key is set` | `DATA_KEYS` is empty outside dev. | Set `DATA_KEYS` with `spinup secrets`, then start the process again. |
| `DATA_KEYS entry 2: ...` at the start | The entry breaks a rule. | Correct the entry that the error names. |
| `the key of the value is not in the keyring` | Somebody removed the entry of the key too soon. | Put the entry back. |
| `the value does not open` | The value is damaged, or it moved to another place. A line break in the value also stops it. | Seal the value again from its source. |
| `the database answered with SQLSTATE ...` | The query of a rotator failed. The error names the table, the columns, and the SQLSTATE, and never the text of the database. | Look up the SQLSTATE. Check the table, the columns, and the `Row` expression of the rotator. |

## See also

- [Configuration](../reference/configuration.md#encryption-at-rest)
- [App binary commands](../reference/app-commands.md#crypt)
- [ADR 0048](../adr/0048-encryption-at-rest.md)
