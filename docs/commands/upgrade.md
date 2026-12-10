---
title: upgrade — move an app to a new version
parent: Command guides
---

# upgrade — move an app to a new version

`spinup upgrade` brings the template files of your app up to a newer template version.
It works in a separate Git worktree and branch, so your main checkout stays as it is until you merge.

```console
$ spinup new todo --api-only --module example.com/todo --no-git --non-interactive
...
$ cd todo
$ spinup upgrade --plan
Already up to date.
```

## Upgrade in four steps

1. Commit your work. Check that `.gitignore` lists `.spinup/`. New apps already list it.
2. Preview the change: `spinup upgrade --plan`.
3. Apply it: `spinup upgrade --yes`.
4. Merge the branch that the command prints, then remove the worktree.

<!-- doctest: skip -->
```console
$ spinup upgrade --yes
...
Next: git merge spinup/upgrade-0.2.0
Worktree: .spinup/upgrade/0.2.0
Remove it with: git worktree remove .spinup/upgrade/0.2.0
$ git merge spinup/upgrade-0.2.0
$ git worktree remove .spinup/upgrade/0.2.0
```

The branch stays after the merge, so you can still inspect it.
To upgrade the spinup binary itself, use [self-update](self-update.md).
New to the terms managed, scaffold, and seed file? Read [Concepts](../concepts.md).

## Preview with --plan

`--plan` shows what the upgrade would do and changes nothing.
It writes `.spinup/plan.json` with the decision for each file, but no file contents.
It also prints the notes for the kit library.
It does not ask for confirmation.

```console
$ spinup upgrade --plan
Already up to date.
```

When a newer version exists, the plan counts each action and lists the files:

<!-- doctest: skip -->
```console
$ spinup upgrade --plan
Upgrade 0.1.0 -> 0.2.0
merge: 3
  api/cmd/api/main.go (...)
overwrite: 12
  deploy/compose.yml
create: 4
  ...
keep: 98
  README.md (seed)
```

| Action | Meaning |
| --- | --- |
| `overwrite` | A managed file that you did not edit gets the new version. |
| `merge` | You edited the file, so spinup merges the old, your, and new versions. Scaffold files such as `api/cmd/api/main.go` and `spinup.toml` use this action, and a merge can conflict. |
| `create` | The new version adds the file. |
| `keep` | The file is a seed, you deleted it, or a generator owns it, so your copy stays. A scaffold file that you edited is merged (`merge`), not kept. |

## Choose the target version

By default the upgrade goes to the newest version that spinup can load.
It steps through each minor version with that minor's latest patch, then the exact target.
Use `--to <version>` for another target.

<!-- doctest: skip -->
```console
$ spinup upgrade --to 0.2.0 --yes
```

## Apply the upgrade

`spinup upgrade --yes` needs Git 2.44 or later and a valid `spinup.lock`.
The worktree starts from `HEAD`, so commit first.
Without `--yes`, the command asks for confirmation in a terminal.
Without a terminal, it needs `--yes`.

| Flag | What it does | Example |
| --- | --- | --- |
| `--allow-dirty` | Allow uncommitted changes in the main checkout. They are not in the worktree. | `spinup upgrade --yes --allow-dirty` |
| `--force-managed` | Overwrite managed files that you edited. Your edits are lost. | `spinup upgrade --yes --force-managed` |
| `--no-verify` | Skip the build and tests in the worktree. | `spinup upgrade --yes --no-verify` |
| `--offline` | Never download template versions. | `spinup upgrade --yes --offline` |

{: .warning }
`--force-managed` replaces your edits in managed files with the new template. Run `--plan` first and read the `overwrite` list.

The worktree is `.spinup/upgrade/<target>` and the branch is `spinup/upgrade-<target>`.
Each step commits the template changes and the lock as separate commits.
If a codemod or `go fix` rewrites a generator file that you did not edit, the lock commit records the new hash of that file.
`spinup destroy` then still deletes the file.

Before verification, the upgrade regenerates billing, API keys, flags, and roles from `spinup.toml` for your modules.
It rebuilds MCP registrations from the tool files in `api/internal/mcp/` and records the generated hashes in `spinup.lock`.
The preview compares the final generated content with your files.
If the content stays the same, the preview counts the file as `unchanged`.
If a generator fails, the upgrade stops with its error and a `Try:` line that names the generator command.

The upgrade reports a conflict if you edited a generated file after spinup last wrote it.
It keeps your content and names the generator command in a `Try:` line.
Run that command in the worktree.
Run `spinup upgrade --continue --yes` from the main checkout.

If you want to replace your edits, abort the upgrade.
Restart the upgrade with `--force-managed`.
An ejected generated file stays unchanged, even with `--force-managed`.
The plan lists it as `keep` with the reason `ejected: generator skipped`.

## If files conflict

If a file has changes that spinup cannot merge, the command exits with code 3 and lists the files.
Fix them in the upgrade worktree, then continue from the main checkout.

1. Open each listed file in the worktree.
2. Remove the `<<<<<<<`, `=======`, and `>>>>>>>` lines. Keep the code you want.
3. Run `spinup upgrade --continue --yes`.

<!-- doctest: skip -->
```console
$ spinup upgrade --yes
Error: Upgrade has conflicts
  api/cmd/api/main.go
  Try: resolve the markers in .spinup/upgrade/0.2.0, then run spinup upgrade --continue
[exit 3]
$ vim .spinup/upgrade/0.2.0/api/cmd/api/main.go
$ spinup upgrade --continue --yes
```

The command checks every conflicted file before it continues.
`spinup module add --continue` follows the same flow.

To give up, run `spinup upgrade --abort --yes`.
It removes the worktree, the branch, and `.spinup/upgrade.json`.

Use `--commit-conflicts` to commit the markers and fix them later.
Do not merge the branch until the markers are gone.

## What an upgrade changes

An upgrade does these things in the worktree, in this order:

1. It runs the codemods that belong before the template change. A codemod is a small script that rewrites your code for a new version. Each one prints its ID and a description, and the lock records it, so it runs once.
2. It applies the template changes to the files, then runs the codemods that belong after them.
3. It runs `go mod tidy`, which can need the network for modules that are not cached.
4. If the app has `web/package.json`, it runs `bun install --lockfile-only` in `web/` to refresh the lockfile. If `web/package.json` has a conflict, it skips this. Run `bun install` after you fix the conflict.
5. If the OpenAPI bundle differs from its sources, it regenerates the bundle and Go types. If the app has a web app, it also regenerates the TypeScript client. The step commits changes as `spinup upgrade: g openapi`. If a tool cannot start, it prints `Skipped` and continues. If a tool fails, fix the cause in the worktree. Run `spinup upgrade --continue --yes` to repeat the step. If the upgrade stops during this step, `--continue` runs the tools again, also when the bundle is current. The step does not write through a symbolic link at `api/openapi/bundle.gen.yaml`. Replace the link with a regular file.
6. If the app has `api/sqlc.yaml` and a query, it runs `sqlc generate` in `api/`, as `spinup db sqlc` does. New kit migrations can change the schema, so the old query code can be stale. The step commits changed output on its own. If sqlc fails, fix the cause in the worktree and run `spinup upgrade --continue --yes`. That command runs the step again.
7. It runs `go fix ./...` in `api/` and commits those changes on their own. `go fix` type-checks the code, so it runs after the generated output is fresh.
8. After the lock commit, it runs steps 5 and 6 again. A later codemod can change a source file.
9. It checks the result: `go build`, `go vet`, and `go test` in `api/`, then every local doctor check.

If a check fails, the commits stay in the worktree.
Fix the code there and run `spinup upgrade --continue --yes` to check again.

### Local kit

If you set `SPINUP_KIT_REPLACE`, the upgrade writes that local kit path to `api/go.mod`.
If you did not, it keeps a local kit `replace` that the file already has.
If that path does not exist, the upgrade stops and tells you.
The upgrade raises a Go requirement only when the new stack pins a higher version.
It moves the kit requirement to the target version.
`spinup module add` follows the same rules.

## Update UI components

The shadcn-svelte components in `web/src/lib/components/ui/` are seed files, so a normal upgrade leaves them alone.
Add `--ui` to merge the new component versions too.

<!-- doctest: skip -->
```console
$ spinup upgrade --ui --yes
```

The merge compares the old render, your file, and the new render.
Files that you did not edit get the new version.
Components that you deleted stay deleted, and new components are created.
A component that you edited and that changed gets conflict markers and exit code 3.

## Troubleshooting

| Symptom | Cause and fix |
| --- | --- |
| `the Git tree has uncommitted changes` | Commit your work, or pass `--allow-dirty`. |
| `--plan, --continue, and --abort are mutually exclusive` | Pass only one of them. |
| Exit code 3 | A file conflicts. Resolve it, then run `spinup upgrade --continue --yes`. |
| A verification error after the merge step | Fix the code in the worktree. Run `spinup upgrade --continue --yes`. |
| The locked development template is unavailable | Build the CLI from the commit that made the project, or set `SPINUP_TEMPLATES_DIR` to a directory that holds that version. |
| The target version is not available offline | Run `spinup cache warm <version>` online. |

```console
$ spinup upgrade --plan --continue
Error: Invalid upgrade flags
  --plan, --continue, and --abort are mutually exclusive
  Try: select only one upgrade mode
[exit 2]
```

## See also

- [self-update — update the spinup binary](self-update.md)
- [cache — manage template versions](cache.md)
- [module — add optional features](module.md)
- [Upgrade guide](../upgrading.md)
- [Flag reference: upgrade](../site/commands/upgrade.md)
