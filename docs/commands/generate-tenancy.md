---
title: generate tenancy — complete the resource list
parent: Command guides
---

# generate tenancy — complete the resource list

`spinup g tenancy` writes or completes `spinup.resources.toml` from the app migrations.
The app needs the `auth` module.
The command takes no argument.

```console
$ spinup new demo --module example.com/demo --modules ci,auth --no-git --non-interactive
...
$ cd demo
$ spinup g resource note title:string --api-only
...
$ rm spinup.resources.toml
$ spinup g tenancy
Created 1, updated 0 files
Next: check the scope of each table in spinup.resources.toml
Next: set confirmed = true and commit the file
$ cat spinup.resources.toml
# The tables of this app and their tenant scope (ADR 0043).
# `spinup g resource` adds an entry. Edit `scope` and `reason` by hand for a handwritten table.
schema = 1
confirmed = false

[[tables]]
name = "notes"
scope = "tenant"
generated = true
```

## The three scopes

| Scope | Meaning |
| --- | --- |
| `tenant` | The table has `tenant_id` and a unique key on `(tenant_id, id)`. For an older table, the command requires `user_id bigint NOT NULL REFERENCES users(id)`. It accepts a primary key on `id` alone or a unique key on `(user_id, id)`. |
| `shared` | The table has no tenant. A generated table without `user_id` or `tenant_id` gets the reason `generated with --shared`. |
| `manual` | The proposal rules cannot determine the scope. The reason names the missing column or key. Review the table and choose its scope. |

`generated = true` means that the lock records the query file as output of the resource generator.
A handwritten table can have the scope `tenant` with `generated = false`.
The command reads only the `Up` sections in `api/db/migrations/`.
It excludes kit tables and tables that a later migration drops.
An `ALTER TABLE` action that the command cannot apply, such as `RENAME` or a type change of `user_id`, gives the table the scope `manual`.

## Before an upgrade

For an app from before the tenancy change, run `spinup g tenancy` before `spinup upgrade`.
Review the scope of each table.
Set `confirmed = true` and commit the file.
ADR 0043 section 15.3 requires this confirmation before the codemod can change the app.

## After a handwritten table

After you add a table in a handwritten migration, run `spinup g tenancy` again.
The command adds entries for tables that have none.
It preserves each existing entry, its comments, and the value of `confirmed`.
A complete, confirmed list gets no `Next:` instruction.

## Preview

Run `spinup g tenancy --dry-run --diff` to inspect the proposed entries without a write.
The command has no step that runs a tool after the write.
