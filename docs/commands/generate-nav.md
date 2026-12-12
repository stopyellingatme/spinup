---
title: generate nav — rebuild sidebar links
parent: Command guides
---

# generate nav — rebuild sidebar links

`spinup g nav` rebuilds the sidebar links from resource pages and marked pages.
The app needs the web pack.
The command accepts no arguments.

```console
$ spinup new demo --module example.com/demo --no-git --non-interactive
...
$ cd demo
$ spinup g page calls --nav
Created 1, updated 1 files
...
$ spinup g nav
Created 0, updated 0 files
```

## Mark an existing page

Add one marker line to the page file:

```svelte
<!-- spinup:nav label="Call log" order=20 -->
```

The marker must occupy its own line in `+page.svelte`.
Each page can have one marker.
The `label` and `order` parts are optional and can appear in either order.

| Part | Rule |
| --- | --- |
| No parts | Use the route label and order 100. |
| `label="<text>"` | Use 1 to 40 characters without quotes, backslashes, angle brackets, or line breaks. |
| `order=<n>` | Use an integer from 0 to 9999. |

The default label uses the last plain segment with an upper-case first letter.
For example, `reports/monthly` gets `Monthly`.
Groups do not enter the address, so `(app)/inbox` gets `/inbox`.
Entries sort by order, then by address.
A resource entry keeps its existing label unless its marker sets a label.

After a manual marker edit or a page removal, run `spinup g nav`.
Use `--dry-run` to preview the changes:

```console
$ spinup g nav --dry-run
unchanged web/src/lib/nav.gen.ts (managed)
```

## The generated file

The command plans only `web/src/lib/nav.gen.ts`.
It writes the file only when the content differs.
The file remains managed.
Do not edit it because a rebuild replaces your changes.

The `home` export uses the address of the first entry.
With no entries, it uses `/`.
A sidebar entry appears for each signed-in user.
A role guard on the page still controls access to the page.

## Troubleshooting

| Symptom | Cause and fix |
| --- | --- |
| `the app has no web pack` | Run the command in an app made without `--api-only`. |
| The marker error names a file and line | Correct the marker parts on that line. |
| The root page has a marker | Remove it because the root page redirects to `home`. |
| A route has a parameter | Use a page with a fixed address. |
| A route is under `admin/` | Remove the marker because the sidebar cannot restrict entries to operators. |
| Two pages give the same address | Keep one entry for that address. |

## See also

- [generate page](generate-page.md): add a page with `--nav`
- [The web app](../web.md#the-sidebar-and-the-home-page): the sidebar and the home page
- [generate](generate.md): common flags and overwrite rules
