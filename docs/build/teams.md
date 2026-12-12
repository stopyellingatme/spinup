---
title: Teams
parent: Build your app
nav_order: 7
---

# Teams

The `teams` module adds the team pages to the web app: the members of a tenant, their roles, the invitations, and a tenant switcher.
The Go API part is in each app with the `auth` module, also with `teams` off: the member routes, the invitation routes, and the kit migration `00018_invitations.sql`.
The module only shows or hides the pages. It needs no data migration.

```console
$ spinup new crew --module example.com/crew --modules auth,mail,teams --no-git --non-interactive
...
$ cd crew
$ grep -c 'auth.WithTeamMailer(m)' api/cmd/api/teams.go
1
$ ls api/db/kit api/internal/mail/templates | grep invitation
00018_invitations.sql
invitation.html.tmpl
invitation.subject.tmpl
invitation.txt.tmpl
$ ls web/src/routes/invite
+page.svelte
+page.ts
```

Run `spinup db migrate up` after you create or upgrade the app. The migration adds the table `invitations`.

## Turn on the module

For a new app, add `teams` to `--modules`, as the first example shows. The module needs `auth`.
There is no question and no flag `--teams`.

For an app that exists, run `spinup module add`. The command makes a branch for you to review:

<!-- doctest: skip -->
```console
$ spinup module add teams --yes --non-interactive
...
Next: git merge spinup/module-teams
```

The command adds the web files of the module and renders `api/cmd/api/teams.go` again. It adds no migration.

An app with `auth` and no `mail` module has the same routes. Its `teams.go` calls `TeamRoutes` with no option:

```console
$ spinup new solo --module example.com/solo --modules auth --no-git --non-interactive
...
$ grep -c 'a.TeamRoutes(teams)' solo/api/cmd/api/teams.go
1
$ ls solo/api/db/kit | grep invitation
00018_invitations.sql
```

This app has the migration, but it has no invitation mail templates.

| Path | Class | When |
| --- | --- | --- |
| `api/cmd/api/teams.go` | managed | Each app with `auth` |
| `api/db/kit/00018_invitations.sql` | seed | Each app with `auth` |
| `api/internal/mail/templates/invitation.subject.tmpl`, `.txt.tmpl`, `.html.tmpl` | seed | Each app with `auth` and `mail` |
| `web/src/lib/team.ts`, `team.test.ts` | managed | Each app with `teams` |
| `web/src/lib/components/app/tenant-switcher.svelte` | managed | Each app with `teams` |
| `web/src/routes/settings/team/+page.ts`, `+page.svelte` | scaffold | Each app with `teams` |
| `web/src/routes/invite/+page.ts`, `+page.svelte` | scaffold | Each app with `teams` |

`teams.go` passes the mailer to `auth.TeamRoutes` only when the app has both `mail` and `teams`.
The web files of the module have the same bytes with and without `mail`.
The link of an invitation mail opens the page `/invite`, and only the module `teams` has that page.

## Members

Each route under `/api/tenant` acts on the active tenant of the session. A request with an API key gets 403.

| Route | Who | Answer |
| --- | --- | --- |
| `PUT /api/tenant` with `{"name": "Acme"}` | An admin | 200 with `{"tenant": {...}}` |
| `GET /api/tenant/members` | Each member | 200 with `members`, `roles`, `can_manage`, and `can_invite` |
| `PUT /api/tenant/members/{user_id}` with `{"role": "staff"}` | An admin | 200 with `{"member": {...}}`. 409 when the tenant would have no admin. 422 for a role that `spinup.toml` does not declare. |
| `DELETE /api/tenant/members/{user_id}` | An admin, or the member for the own row | 204. 409 when the tenant would have no admin, and for the own personal tenant. |

An admin is a member with the admin role of `[auth]` in `spinup.toml`. Read [Roles](roles.md) for the roles.
The members are sorted by email. `roles` lists the declared roles in their order.
`can_manage` is true for an admin. `can_invite` is true for an admin when the app sends invitation mail.
A `{user_id}` that is not a member of the active tenant gets 404, so an admin of one tenant cannot see or change the members of another tenant.

A member that leaves a tenant keeps the session until the next request. Then the session ends, and the next sign-in picks another tenant.

## Invitations

An admin invites an email address with a role. The app sends one mail with a link.

| Route | Who | Answer |
| --- | --- | --- |
| `GET /api/tenant/invitations` | An admin | 200 with the open invitations of the active tenant |
| `POST /api/tenant/invitations` with `{"email", "role"}` | An admin | 201. 409 when the email is already a member. 422 for a role that is not declared. 501 with no mailer. |
| `DELETE /api/tenant/invitations/{id}` | An admin | 204 |
| `POST /api/auth/invitations/lookup` with `{"token"}` | Anyone | 200 with `email`, `tenant_name`, `role`, and `account_exists`. 404 for a token that is unknown, used, or expired. |
| `POST /api/auth/invitations/accept` with `{"token", "password"}` | Anyone | See [Accept an invitation](#accept-an-invitation). |

- `role` is optional. The default is the default role of `[auth]`. An admin can invite with each declared role.
- A second invitation for the same email replaces the first one. The link of the first mail stops working.
- The token has 32 random bytes. The table stores only its SHA-256 hash. The token works once, for 7 days.
- The link is `<origin>/invite#<token>`. A browser never sends the fragment to a server, so no access log holds the token.
- A mail that fails stores no invitation.
- The two public routes use the rate limit of `POST /api/auth/reset/confirm`. Read [Sign-in security](auth-security.md#rate-limits).

With no mailer, `POST /api/tenant/invitations` answers 501 with the detail `This app sends no invitation mail. Try: ask an operator of this app to add the member.`
The other invitation routes still work, so an invitation from before stays valid until it expires.
An operator adds a member with the app binary:

<!-- doctest: skip -->
```console
$ cd api && go run ./cmd/api user add-member --email ana@example.com --tenant 12 --role staff
```

Change the text of the mail in `api/internal/mail/templates/invitation.*.tmpl`. Each template gets `.URL`, `.TenantName`, `.InviterEmail`, and `.Role`.

## Accept an invitation

The accept route has four cases:

| Case | Answer |
| --- | --- |
| A user is signed in with the email of the invitation | 200. The kit adds the membership, marks the invitation as used, and switches the session to the tenant with a new token. |
| A user is signed in with another email | 409 `This invitation is for another email address. Try: sign out, then open the link again.` |
| No user is signed in, and an account with the email exists | 401 `Sign in to accept this invitation. Try: sign in, then open the link again.` |
| No user is signed in, and no account with the email exists | 201. In one transaction the kit makes the account with `password`, adds the membership, and marks the invitation. It starts a session in the tenant. |

The answers 200 and 201 have the body of `GET /api/session`.
The last case works in each registration mode, also `closed`. The token proves the mailbox, so an invitation is the way into a closed app.
A password that breaks the password rule answers 422 and makes no account.
If the tenant has no admin, an invitation with another role answers 404 as an expired token, and the kit adds no member.
An account that joined by invitation has no personal tenant. If it loses the last membership, the next sign-in makes a personal tenant.

## The session

`GET /api/session` returns the active tenant and the memberships of the user:

```json
{
  "user": {"id": 7, "email": "a@example.com", "role": "manager", "tenant_id": 12, "operator": false},
  "tenant": {"id": 12, "name": "Acme", "personal": false},
  "tenants": [
    {"id": 3, "name": "a@example.com", "role": "manager", "personal": true},
    {"id": 12, "name": "Acme", "role": "manager", "personal": false}
  ]
}
```

`tenants` starts with the personal tenant, then lists the other memberships from the oldest.
A request with an API key gets only the tenant of the key, with the role of the key.

## The web pages

The module adds three parts to the web app. Each part calls the Go API, and the Go API checks each call again.

### The tenant switcher

The user menu holds the switcher. It lists the tenants of `tenants` in the order of `GET /api/session`.
It marks the active tenant and shows the role of the user in each one.
A user with one tenant sees the name of the tenant and no choice.

A choice calls `switchTenant(fetch, tenantID)` from `web/src/lib/auth.ts`. It posts to `POST /api/session/tenant`.
If the switch fails, the menu shows the reason, and the session stays in the old tenant.

### What a switch does to open pages and streams

After a successful switch, the tab loads the document again at the home page.
No page, form draft, or live stream of the old tenant stays.
The other tabs of the same session read the session at once.
Each tab that sees another tenant ID also loads the document again at the home page, and stops its live streams.

The same rule applies when the operator mark of the user changes.
The session layer compares `id`, `email`, `role`, `tenant_id`, and `operator` (`sameUser` in `web/src/lib/session.svelte.ts`).
A change of one of them ends the open pages of the tab.
The server does not end a stream that is open. A stream lives for at most 15 minutes. Read [Live data](live.md).

### The team page

The page `/settings/team` needs a signed-in user. It reads `GET /api/tenant/members`.

| Part | Who sees it |
| --- | --- |
| The member list with the role of each member | Each member |
| The rename form, the role change, the remove button, and the open invitations | A caller with `can_manage` |
| The invite form | A caller with `can_invite` |
| The line `This app sends no invitation mail.` | A caller with `can_manage` and no `can_invite` |

The role choices are the `roles` of the answer. The page reads no role name from a generated file.
Each member can leave the tenant. The page then loads the document again at the home page.
A 409 answer, for example for the last admin, shows its detail next to the control.

### The invitation page

The page `/invite` is public. The mail link is `<origin>/invite#<token>`.
The page reads the token from the fragment, removes the fragment from the address bar, and keeps the token in memory only.
The token never goes into a query, into `localStorage`, or into `sessionStorage`.
The page calls the lookup, then shows one of these states:

| State | What the page shows |
| --- | --- |
| A session with the email of the invitation | One button that accepts the invitation |
| A session with another email | The 409 text and a sign-out button |
| No session, and the account exists | The 401 text and a link to `/login?redirectTo=%2Finvite` |
| No session, and no account | A password form for the new account |
| A token that is unknown, used, or expired | One message with a `Try:` line |

The sign-in page does not keep the fragment. After the sign-in, open the link in the mail again.
After a successful accept, the session is in the tenant of the invitation. The other tabs read the session again, and the tab loads the home page.

## Limits

- No route deletes or exports a tenant.
- The tenants of an app use the role names of `spinup.toml`. A tenant cannot declare its own roles.
- An app with no mailer cannot send an invitation. A link that an admin copies by hand is not available.
- The rate limits stay keyed on the client address, not on the tenant.
- Sign-in picks the tenant by a fixed rule. It does not remember the last tenant.

## See also

- [Roles](roles.md)
- [Sign-in security](auth-security.md)
- [module](../commands/module.md)
- [Mail](../mail.md)
