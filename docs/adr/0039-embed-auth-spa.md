# ADR 0039: embed mode with sign-in and resource pages (spike)

Status: accepted (2026-11-25). The owner confirmed the ruling of section 6 on 2026-11-25. Stage 0 of section 7 is done. Stages 1 to 3 are in work under section 10. Stage 4 remains approved for later work.

Superseded in part by ADR 0041: embed is the only mode. Section 14 (the migration) is replaced by sections 13 and 14 of ADR 0041.
Extends: ADR 0014 (embed mode), ADR 0038 (Solid 2 investigation, section E10)  
Spike: branch `spike/embed-auth`, commit `a89ba5d`. The branch is a reference. Do not merge it. Do not delete it.

## 1. Context

Embed mode builds the web app with adapter-static and `ssr = false`. The Go binary serves the build with `app.WithSPA`.
ADR 0014 refuses the `auth` module and server pages in embed mode. The reason is that these pages use SvelteKit form actions.
ADR 0038, section "E10: SPA mode", showed that a Solid 2 SPA passes 10 of 16 web e2e tests. That result raised a question.

The question: can a generated app with the `auth` module and a resource run as one Go binary in embed mode on SvelteKit 3?
The pages must call the Go API directly from the browser. The spike stays on SvelteKit 3 and changes no framework.

The acceptance is the six specs of `testdata/e2e/web/tests`, unchanged. Both `E2E_BASE_URL` and `E2E_API_URL` point at the binary.
A test that cannot pass in an SPA is a finding. No spec was edited. A changed copy in `spikes/embed-auth/variant/` may show that a behavior works.

The spike changed nothing outside `spikes/embed-auth/`. The kit, the packs, the generators, and the golden files are as they were.

## 2. Spike results

The spike generated an app with `ci`, `auth`, `flags`, and `live`, plus the `todo` resource.
The API change is two lines in `main.go` and the `webdist` package. The Go API was already the authority for sessions, CSRF, and validation.
The shell, sign-in, register, sign-out, the guards, the flags, the admin flags page, the todo pages, and live data work in the one binary.

10 of the 16 tests pass. 6 fail. The probes and the changed copies of specs in `variant/` gave 23 passed and 0 failed.
One agent built the spike. A second agent reviewed it, and its 7 findings are fixed or recorded.
The orchestrator then ran `spikes/embed-auth/run.sh` from a clean directory on 2026-11-25. It gave exit 0 and "0 mismatches" against the record. `shell.spec.ts` and `auth.spec.ts` with `--repeat-each=10` gave 40 passed and 0 failed.

| Test | Result | Reason |
|---|---|---|
| `apidocs`: the API reference has a strict script policy | pass | |
| `auth`: three tests (redirect to sign-in and back, register, wrong password) | pass | |
| `ratelimit`: a client with too many logins is refused | pass | The API trusts the loopback peer and reads `X-Forwarded-For` (ADR 0016). |
| `shell`: the sidebar marks the page, and the user menu signs out | pass | |
| `todos`: empty title, 20 rows on a page, row menu, checked checkbox | pass | Four tests. |
| `todos`: create, toggle, edit, delete | fail | The spec waits for a POST whose URL has "toggle". The SPA sends `PUT /api/todos/{id}`. Coupling to node mode. |
| `todos`: the toggle on page 2 stays on page 2 | fail | The same wait for "toggle". Coupling to node mode. The changed copy passes. |
| `xss`: markup in a title stays text | fail | The nonce helper returns null, because the shell has a hash, not a nonce. Coupling. The changed copy passes. |
| `todos`: another user's todo gives 404 | fail | The binary answers 200 for each page path. The page shows "Page not found". A limit of a static shell. |
| `todos`: the checkbox toggles without JavaScript | fail | Without JavaScript the SPA renders no page. A limit of an SPA. |
| `xss`: each page response has its own nonce | fail | One `index.html` has one hash for all responses. A limit of a static shell. |

So 3 failures are coupling and 3 are real limits. `run.sh` checks each failure at its recorded line in the spec.
It also checks that no other test fails and that no expected failure passes.

## 3. Security differences from node mode

The spike records these differences. None is silent.

| Subject | Node mode | Embed mode in the spike |
|---|---|---|
| `script-src` | `'self'` and a nonce for each response | `'self'` and the hash of the boot script. Both block an injected inline script. |
| `form-action` | `'self'` | Absent. A form that an attacker injects can post to another origin. The probe saw `POST http://evil.example/steal`. |
| `img-src`, `font-src` | `'self' data:` | Absent. `default-src 'self'` applies, so `data:` is blocked. |
| `connect-src` | `'self'` | Absent. `default-src 'self'` gives the same result. |
| CSRF | SvelteKit `csrf.trustedOrigins` on form actions, then the Go check | The Go `http.CrossOriginProtection` only. Cross-site POST, PUT, and DELETE with the cookie gave 403. |
| Signed-out `GET /todos` | 303 to `/login?redirectTo=%2Ftodos` | 200 with the empty shell. The page code of each page is public, also the admin page. It holds no data. |
| Signed-out API | | `/api/session` 401, `/api/todos` 401, `/api/admin/flags` 401, `/api/flags` 200. The public flags are public in both modes. |
| Session cookie | `HttpOnly`, `SameSite=Lax` | The same. `Secure` is off only with `SPINUP_ENV=dev`. |
| Open redirect | `safeRedirect` | The same function, unchanged. Four hostile `redirectTo` values landed on `/todos`. |
| Failed sign-out | The server deletes the cookie | The `HttpOnly` cookie stays. The user sees an error and stays signed in. |
| Console of a signed-out visitor | Clean | One 401 line for each page load. |
| XSS | Svelte escapes text | The same. The changed copy shows the markup as text, with no CSP violation. |

A signed-in flow (register, `/account`, a client link, sign-out, sign-in) gave no CSP violation.
Rate limit behind Caddy: not checked.

## 4. Measurements

| Measure | Node build | SPA build |
|---|---|---|
| Client files | 41 | 47 |
| Raw bytes | 611,706 | 659,850 |
| Brotli bytes | 167,679 | 183,348 |
| Lines in `web/src` | 6,608 | 6,308 |
| Todo page lines | 787 | 776 |

The brotli difference is +15,669 bytes, or +9.3 %. The browser now carries superforms in SPA mode, the zod validators, and `openapi-fetch`.
A generator would no longer write 19 server files, with 1,148 lines. The spike writes browser files in their place.
First paint time: not measured.

## 5. What is lost

Each loss has evidence in `spikes/embed-auth/results.txt`, section "Lost against node mode".

- Forms without JavaScript. `curl` `POST /login` on the binary gives 405.
- A real 404 document status.
- A CSP nonce for each response. The hash stays strict.
- `form-action 'self'`, `img-src data:`, and `font-src data:` in the CSP.
- Server-side loading. A signed-out visitor gets the empty shell, not a 303.
- Cookie deletion when the sign-out call fails.
- A clean console for a signed-out visitor.
- The Node server telemetry. The Go spans remain. Browser traces: not checked.
- Server-side validation in the web tier. The Go API stays the authority.
- Bundle size: +9.3 % brotli bytes.

The password rule changes, and it is not a loss. The password stays in the field after a server error, because it never leaves the browser.

## 6. Decision

Go on feasibility. The spike run implemented nothing.
On 2026-11-25 the owner confirmed the ruling and approved the work, on the condition that each stage is an improvement. Stage 0 followed on the same day.
Embed mode can hold the `auth` module and resource pages on SvelteKit 3. The refusals of ADR 0014 can go in a later milestone.
Stage 0 does not remove them. Until stage 2 and stage 3 merge, the refusals stay as they are.

Reasons:

1. 10 of 16 unchanged tests pass against one binary. Of the 6 failures, 3 are spec coupling and 3 are real limits.
2. The API change is two lines in `main.go` plus the `webdist` package.
3. Each loss is known and has evidence.

The costs of an implementation:

1. **Two page families.** Each pack with pages (auth, flags, apikeys, billing) and the resource generator hold a node family and an embed family.
   Each later page feature is written two times. The golden trees of embed mode grow.
2. **A client session layer.** Node mode reads the session for each request. The SPA reads it one time.
   The spike needed `lib/session-watch.ts`. It reads the session again on `visibilitychange` and after an API 401.
   A visible tab that makes no API call keeps the old user. The review found the stale session. The fix pass found a race between the live helper and sign-out.
3. **The sign-out workaround must not ship.** The spike returns the plain `/login` for two seconds after a sign-out.
   A real implementation must remove the cause. It closes the live stream before the sign-out call. Or it stops the live helper from calling `invalidateAll()` after a 401 in embed mode.
4. **A larger bundle.** The brotli bytes grow by 9.3 %.

Rejected alternatives:

- One universal page family for both modes. Node mode would lose forms without JavaScript, which `todos.spec.ts` tests.
- A Go route `POST /api/todos/{id}/toggle` only to pass the two toggle tests. A spec that waits for the write request of either mode is the smaller change.
- A kit change in the spike, such as the `form-action` directive. The spike changes nothing outside `spikes/embed-auth/`.

## 7. Design

Do the stages in this order. The first stage helps embed mode without sign-in.

**Stage 0, the kit and the embed pack of today (done on 2026-11-25).**
- The shell policy in `kit/app/spa_index.go` has the directives of node mode (ADR 0036, section 2, item 1), with the script hashes in place of the nonce. It adds `form-action 'self'`, `img-src 'self' data:`, `font-src 'self' data:`, and `connect-src 'self'`.
- The embed `vite.config.js` sets `version.name` to a hash of the build inputs: `src/`, `static/`, `package.json`, the lockfile, `vite.config.js`, and each `PUBLIC_` value. Before, the build time in `index.html` changed the script hash for each build.
- Node mode keeps the build time as the version name. Its policy uses a nonce, so the script hash is not a concern there. Not changed.

**Stage 1, the web pack.**
- Add the embed root `+layout.ts` with the session and flags load.
- Add `lib/auth.ts` (the guards, the unchanged `safeRedirect`, `loginHref`), the session watch, and sign-out.
- Add the `zodJitless` plugin to the embed `vite.config.js`.
- One module owns the session state.

**Stage 2, the auth pack.**
- Add embed pages for login, register, account, reset, and reset with a token.
- Add the OIDC buttons and the callback return path.
- Generate zod schemas for the auth forms.
- Remove the refusals at `internal/gen/newapp/newapp.go:151` and `internal/modules/select.go:66`.

**Stage 3, the generators.**
- Add universal `+page.ts` twins for the four server templates of `internal/gen/resource/pages_server.go`.
- Add SPA Svelte templates and one `form.ts` for each resource.
- Write the navigation links in embed mode (`internal/gen/resource/nav.go:29`).
- Call `liveRefresh(feed, { invalidate })` for `--live`.
- Give `g page --server` a meaning in embed mode.

**Stage 4, the other modules.**
- Convert flags first. The admin page worked in the spike.
- Then convert apikeys, billing, and the audit history pages.
- Each module stays refused in embed mode until its pages exist. The refusal moves from "auth" to each module that is not converted.

**Tests.**
- Add an embed run of the six web e2e specs.
- Make the specs neutral where coupling is the only cause. Wait for the write request of either mode. Accept a nonce or a hash in the helper.
- Give the three real limits an expectation for each mode.
- Invert the refusal tests: `testdata/script/embed.txtar`, `module_add.txtar`, `live_module.txtar`, `newapp_test.go:538`, `select_test.go:89`, `pages_test.go:603`, and `page_test.go:144`.
- Update the golden trees and `packs.digest`.

**Docs.**
- `docs/embed.md` lists the losses.
- Remove the refusal text from `docs/embed.md`, `docs/web.md`, `docs/commands/module.md`, `docs/commands/generate-page.md`, `docs/build/flags.md`, and `docs/build/live.md`.
- Add notes in ADR 0014, ADR 0029, and ADR 0033 that point to this ADR.

## 8. Decisions for this run

- The first release adds auth, flags, live data, and resource pages to embed mode. Section 10 brings the flags page forward from stage 4.
- The release keeps separate refusals for apikeys, billing, audit, and mcp.
- The Go API keeps the 401 for a signed-out session read. The browser reports that response in its console.
- A cookie-clear route is declined for now. A failed sign-out shows an error and leaves the user signed in.
- Sign-out stops every local live stream before it sends the request. Completion depends on events. There is no grace period.
- The root reads public flags at bootstrap, on a session refresh, and after a successful admin write. Ordinary navigation reuses that result.
- This run makes one change in `kit/`: the option `auth.WithResetFragment` (section 10.10). The first plan had no kit change. A security finding of the build changed that.
  The owner confirmed this default on 2026-11-25. The other choice was the path link with a log filter. The owner declined it.
- Embed mode gets its own bundle budget, `perf/budgets-embed.json` (section 10.9). The node budget does not change.

## 9. Not done

- Firefox and WebKit.
- A Docker image, a deploy, and Caddy with TLS.
- A real tab switch. The probe dispatched `visibilitychange`, because headless Chromium does not fire it.
- First paint time.
- The reset pages, OIDC, the history pages, apikeys, billing, and mcp.
- Browser traces.
- A signed-in node page measurement. The node CSP came from a build with no API behind it.
- A stable version name in node mode. Stage 0 changed embed mode only.

## 10. Contracts of stage 1 to stage 3

These contracts govern the implementation. Sections 2 to 5 and 9 describe the historical spike. Section 8 records the release decisions.

### 10.1 Pack selection and file ownership

All pack paths below start at `internal/templates/packs/`. All paths in the output column start at the generated project root.
Braces enumerate files. Expand each brace once per listed name. Square brackets in SvelteKit route segments are literal.
The table specifies the **target** tree. New source paths are deliverables. Existing files and spike references provide the evidence.

Use these exact conditions in pack metadata. An omitted metadata condition means unconditional selection inside the selected pack.

| Key | `when` |
| --- | --- |
| E | `frontend_mode == 'embed'` |
| N | `frontend_mode != 'embed'` |
| EA | `frontend_mode == 'embed' && modules contains 'auth'` |
| NA | `frontend_mode != 'embed' && modules contains 'auth'` |
| EM | `frontend_mode == 'embed' && modules contains 'mail'` in the auth pack |
| NM | `frontend_mode != 'embed' && modules contains 'mail'` in the auth pack |

The loader rejects duplicate literal metadata keys at `internal/templates/loader.go:202`.
For an alternate output, use the expression `'[[ "web/src/routes/login/+page.svelte" ]]'` with the actual output path inside the quotes.
Keep the primary entry literal. Keep the existing expression for each embed root layout.
The renderer tests the condition before path expansion. Exactly one selected entry may produce a given path. See `internal/render/render.go:46` and `:57`.
The grammar supports conjunctions and positive membership. It has no negative membership operator. See `internal/templates/loader_when.go:48`.
Use the template branch for the no-auth layouts. It preserves their current bytes, including the final newline.

For the following table, `L` means `web/src/lib/` and `R` means `web/src/routes/` in the output column.
A trailing `.tmpl` belongs to the source. All other sources are literal files.
Separate metadata fragments allow a unit to ship the declaration with its source.

| Pack source | Output | Class | When | Answers used inside the source |
| --- | --- | --- | --- | --- |
| `web/embed/vite.config.js.tmpl` | `web/vite.config.js` | managed | E | none |
| `web/embed/layout.ts.tmpl` replaces `web/embed/layout.ts` | R`+layout.ts` | scaffold | E | modules, for auth |
| `web/embed/layout.svelte.tmpl` | R`+layout.svelte` | scaffold | E | app_name, modules for auth and flags |
| `web/embed/routes/+page.ts` | R`+page.ts` | scaffold | EA | none |
| `web/embed/components/app/user-menu.svelte` | L`components/app/user-menu.svelte` | scaffold | EA | none. Accept optional links in all auth builds |
| `web/embed/lib/{auth.ts,session-watch.ts,sign-out.ts}` | L`{auth.ts,session-watch.ts,sign-out.ts}` | managed | EA | none |
| `web/embed/lib/session.svelte.ts.tmpl` | L`session.svelte.ts` | managed | EA | modules, for flags |
| `web/embed/lib/{auth.test.ts,session-watch.test.ts,sign-out.test.ts}` | L`{auth.test.ts,session-watch.test.ts,sign-out.test.ts}` | managed | EA | none |
| `auth/embed/lib/auth-form.ts` | L`auth-form.ts` | managed | E | none |
| `auth/embed/routes/{login,register,account}/+page.ts` | R`{login,register,account}/+page.ts` | scaffold | E | none |
| `auth/embed/routes/login/+page.svelte.tmpl` | R`login/+page.svelte` | scaffold | E | auth_oidc, modules for mail |
| `auth/embed/routes/{register,account}/+page.svelte` | R`{register,account}/+page.svelte` | scaffold | E | none |
| `auth/embed/routes/login/schema.ts` | R`login/schema.ts` | scaffold | E | none |
| `auth/embed/routes/{reset,reset/[token]}/{+page.ts,+page.svelte,schema.ts}` | R`{reset,reset/[token]}/{+page.ts,+page.svelte,schema.ts}` | scaffold | EM | none |
| `flags/embed/lib/flags-admin.ts` | L`flags-admin.ts` | managed | E | none |
| `flags/embed/routes/admin/flags/{+page.ts,+page.svelte}` | R`admin/flags/{+page.ts,+page.svelte}` | scaffold | E | none |
| `live/embed/lib/{live.svelte.ts,live-session.test.ts}` | L`{live.svelte.ts,live-session.test.ts}` | managed | E | none |

- Declare the web helpers in `web/pack.d/embed-session.toml`. Declare the layouts, home load, and menu in `web/pack.d/embed.toml`. Change the menu condition in `web/pack.d/shell.toml` to NA.
- The existing node layout, home load, hooks, tracing, health route, and Vite config already have mode conditions. Keep the common root home component and error page.
- In `auth/pack.toml`, apply N to L`server/{auth.ts,auth.test.ts}`, R`{login,register,account}/{+page.server.ts,+page.svelte}`, and R`logout/+page.server.ts`.
  Declare the browser twins in `auth/pack.d/embed.toml`. The embed menu calls the API. It needs no logout page.
- In `auth/pack.d/reset.toml`, apply NM to R`{reset,reset/[token]}/{+page.server.ts,+page.svelte}`. Declare the EM entries there.
  Keep the API migrations, reset mail, and Go routes under their existing conditions.
  The managed reset Go template reads `module` and additionally `frontend_mode` for the new middleware. Keep L`components/OidcButtons.svelte` under `auth_oidc` in both modes.
- In `flags/pack.toml`, apply N to L`server/flags.ts` and R`admin/flags/{+page.server.ts,+page.svelte}`. Declare its embed entries there.
  Reuse the existing admin `schema.ts`, `lib/flags.ts`, and `lib/flags.gen.ts`. Put `FLAGS_ADMIN_DEP = 'app:flags-admin'` in the browser helper.
- In `live/pack.toml`, apply N to L`live.svelte.ts` and declare its embed entries. Share `live.core.ts` and `live.core.test.ts`.
- Copy the node `zodJitless` transform into both embed plugin lists. See `web/files/web/vite.config.js:15`, `:37`, and `:80`.
  Apply this to the embed config, including apps without auth. Preserve the stage 0 build hash.
  For a fresh embed app without auth, this config is the sole rendered difference. A later generator invocation can add resource pages.
- Preserve all existing node render bytes, including agent guidance. Test the conditional whitespace. Each managed source has a lock entry.

### 10.2 Session, navigation, and live data

The following TypeScript declarations specify the complete exports of the new session modules.
`F` below denotes `typeof globalThis.fetch`. It is a notation for the signatures, not an exported type.

```ts
// lib/auth.ts
export const SESSION_DEP = 'app:session'
export const FLAGS_DEP = 'app:flags'
export interface AuthErrors { email?: string; password?: string; form?: string }
export type AuthResult = { ok: true } | { ok: false; status: number; errors: AuthErrors }
export function safeRedirect(target: string | null, fallback: string): string
export function loginHref(url: URL): string
export function requireUser(user: App.User | null, url: URL): App.User
export function requireRole(user: App.User | null, url: URL, ...roles: string[]): App.User
export function requireGuest(user: App.User | null, url: URL): string
export function postAuth(fetch: F, path: `/api/${string}`, body?: Record<string, string>): Promise<AuthResult>
export function loadSession(fetch: F): Promise<App.User | null>
export function loadFlags(fetch: F): Promise<Record<string, boolean>>

// lib/session.svelte.ts
export type SessionData = { user: App.User | null; flags: Record<string, boolean> }
export const session: {
  readonly data: SessionData
  readonly signingOut: boolean
  readonly changingUser: boolean
  readonly generation: number
}
export function readSession(fetch: F): Promise<SessionData>
export function startSignOut(): void
export function cancelSignOut(): void
export function leaveSession(target: string): void
export function onSessionPause(stop: () => void, resume: () => void): () => void

// lib/session-watch.ts
export function watchSession(): () => void
export function recheckSession(): void
export function flushSessionCheck(): void
export function observedFetch(fetch: F): F
export function announceSessionChange(): void

// lib/sign-out.ts
export function signOut(): Promise<boolean>

// routes/+layout.ts (auth build)
export const ssr = false
export const load: LayoutLoad
```

`session.svelte.ts` owns the in-memory user, flags, transition state, and generation. Expose read-only Svelte state.
Layout data is a projection. There is no persisted user, token, flag map, second writable store, or cookie access in JavaScript.
The Go session response has `{user:{id,email,role}}`. Only its 401 means signed out. A session transport, protocol, or server error fails the load closed.
Hide protected content on verification failure. Show a retryable error. Do not broadcast a sign-out on failure.
Read public flags only when selected. On a flags failure, warn and publish an empty map. The API evaluates all rules.

1. The authenticated root imports the type `LayoutLoad` from `./$types`. It calls `depends(SESSION_DEP, FLAGS_DEP)` and returns `await readSession(fetch)`. Read both endpoints concurrently with the load's fetch and same-origin credentials.
   Without flags, resolve the map to `{}` locally. Root load never reads the URL and never issues a guard redirect.
   Without auth, generate just today's `ssr = false` layout. The SPA bootstrap must also work with no resource and home equal to `/`.
2. In each protected load, await `parent()`, then run the guard before any protected fetch. Only the leaf guard redirects on first access.
   `requireUser` returns the user or redirects with 303 to `loginHref(url)`. `requireRole` calls it first, then uses membership in the supplied roles.
   Use the exact 403 text from `auth/files/web/src/lib/server/auth.ts:14`.
   Copy `safeRedirect` and its hostile-input cases from that file and its test. Check raw and decoded paths.
   `loginHref` encodes pathname plus search once. On login and register it returns `/login` with the existing search only when `redirectTo` exists.
   Use `spikes/embed-auth/web/src/lib/auth.ts:25` on the spike branch without the clock branch. Node inlines the basic redirect in `requireUser`.
   `requireGuest` redirects a signed-in visitor to `home` with 303. Otherwise it returns `safeRedirect(url.searchParams.get('redirectTo'), home)`.
   The home load redirects a signed-in user only when `home !== '/'`.
3. Open the channel before the first client session fetch. Buffer change messages until bootstrap completes.
   Mount the watch once in the root. Adopt that channel and drain buffered work. Remove listeners and close the channel on teardown.
   Use channel `spinup:session` and message `{type:'session-changed'}`. Accept only that message. It carries no identity.
   On receipt, and whenever the document becomes visible, request a session check. Revalidate a restored back-forward cache entry on `pageshow` with `persisted`.
   Never trust an identity from another tab. Successful password sign-in, registration, sign-out, and reset confirmation announce the change.
   For OIDC, set sessionStorage key `spinup:oidc-pending` to `1` on the provider link click. Consume the marker on return after the first session read.
   Announce a successful return with a user. Clear the marker on failure. Store no return credentials.
4. All generated authenticated API consumers observe 401 responses. Use `observedFetch(fetch)` for resource calls, flag administration and form submissions.
   The wrapper passes through the response and requests a check for a same-origin `/api/` 401 in the current generation.
   Exclude the bootstrap reads and the explicit logout transaction. Route live stream and snapshot 401s to the same check.
   This works with both generated clients. The heyapi wrapper implements the request methods but has no `api.use` (`web/variants/api.ts`).
   Initial loads can queue a check before the component mounts. An HTTP failure during navigation must still deliver the check on the resulting page.
5. Coalesce events into one pending read and retain a dirty bit for an event during a read. After navigation settles, drain pending work.
   Register `onNavigate` in the root. Chain `flushSessionCheck` to its `complete` promise without blocking navigation. Use completion signals, without a timed retry.
   Retain the last accepted identity through a failed read. Hide its children until verification succeeds.
   On a superseded read, await the winning snapshot. During document replacement, terminate the old load without returning data to its guards.
   The watch invalidates `SESSION_DEP`. The root rereads session and flags. A flags save invalidates `FLAGS_DEP` and `FLAGS_ADMIN_DEP` together.
   Never invalidate on every page change. Use a generation check before publishing any asynchronous result.
6. After bootstrap, compare the verified ID, role, and email to the previous tuple, including null.
   On change outside a local auth transaction, hide the old shell and children immediately. Stop live work and clear flags and user data.
   Replace the document with plain `/login` for a lost user and `home` for a new or changed user.
   Use `window.location.replace(target)` for identity changes. A full document replacement discards page data, drafts, optimistic writes, snapshots, preloads, and pending callbacks from the previous identity.
   Reject completions from the older generation. A new root reads the cookie again.
   On local sign-in, use the sanitized return path instead. First bootstrap never overrides an OIDC return path.
7. `signOut()` is single-flight. Set `signingOut`, advance the generation, and suppress queued watcher invalidations synchronously.
   Invoke every registered stop callback before the first `await`. A subscription arriving while paused must start paused.
   Abort shared streams and snapshots. Cancel refresh, reconnect, and debounce callbacks. Prevent visibility and online handlers from reopening a stream.
   Register both `liveRefresh` and `liveList` through `onSessionPause`. Keep ADR 0033's public API and one shared stream per feed.
   Before calling `recheckSession()`, compare the captured generation with the current generation and check the pause. They never call `invalidateAll()` for an unauthorized response.
   Only after all stops return, send `POST /api/auth/logout`. On 204 announce the change and call `leaveSession('/login')`.
   This clears local state and replaces the document. Keep the pause active through departure. No old guard can win a client navigation.
   On failure keep the session and URL, release the pause, and recreate memberships under the new generation. Deliver any pending external change after recovery.
   Return false and display `Sign-out failed. ` followed by the mapped form error, with `Try again.` as fallback. Permit another attempt.
   A failed API call cannot clear the HttpOnly cookie. There is no timer in this protocol.
8. A signed-out document load produces one browser console line for `GET /api/session` returning 401. Visibility and explicit checks can cause further reads.
   Record this behavior in `docs/embed.md`. Do not log a second application error for an expected 401.

The spike supplies the form, guard, and live examples under `spikes/embed-auth/web/src/`. Its `NOTES.md` documents the double redirect and stale tabs.
The node stream and snapshot 401 paths are in `live/files/web/src/lib/live.svelte.ts:56` and `:212`.

### 10.3 Accounts and flags

Use same-origin JSON requests. Let the browser handle the session cookie.
Use `postAuth` for credential forms. Its error type is `{email?: string; password?: string; form?: string}`.
Its result is `{ok:true} | {ok:false; status:number; errors:AuthErrors}`.
Keep field messages for known inputs. Show the first message per field. Show the problem detail as a form error when no input matches.
Preserve the email and unsubmitted edits, including the password in the mounted form. Never put a password in load data, logs, URLs, or storage.
Map a transport exception to 503 and `The server is not available. Try again later.`
Map a server error other than 503 to `Something went wrong on the server. Try again later.`
Preserve a busy 503 detail. Fall back to `The server is busy. Try again in a moment.`
Use `The request failed (<status>).` for a problem without detail. Render text through Svelte escaping.

| Page | Load and schema | API, success, and errors |
| --- | --- | --- |
| `/login` | Guest guard. Return `redirectTo`. Use `login/schema.ts:loginSchema`. | POST `/api/auth/login`, JSON email and password. On 200 with user, announce and replace the document at the sanitized target. A credential 401 shows `The email address or password is incorrect.` on this page. |
| `/register` | Same guard and return link. Import `registerSchema` from `../login/schema`. | POST `/api/auth/register`, JSON email and password. On 201 with user, follow the same success path. Show the 409 email conflict at the email field. Show 422 field errors and the 403 registration detail. |
| `/account` | Return `{user:requireUser(user,url)}` from the parent result. No schema. | Display the session email. The button and the user menu both call `signOut()`. Logout sends no JSON body. |
| `/reset` | Public load returns `{}`. Local `resetRequestSchema` requires a trimmed email. | POST `/api/auth/reset/request` with `{email}`. On 202 stay here and show `If an account exists for this email address, you will receive a reset link.` |
| `/reset/[token]` | Public load supplies `params.token`. Local `resetConfirmSchema` validates the new password. | POST `/api/auth/reset/confirm` with `{token,password}`. On 204 announce and replace with `/login`. Invalid or expired tokens give a 422 form detail. Password errors belong at the password field. |

The paths and responses come from `kit/auth/handlers.go:46`, `:101`, `:190`, `:208`, `:222`, `:231`, and `kit/auth/registration.go:48`.
The reset handlers are in `kit/auth/reset.go:87`, `:113`, `:179`, and `:214`. Keep their non-disclosing answers.
For ADR 0016's network limiter, show the API detail unchanged, including the singular or plural retry interval. Preserve its 429 and `Retry-After`.
The per-email login lockout has its own 429 detail. Do not invent a countdown for it. See `kit/auth/ratelimit.go:625` and `kit/auth/handlers.go:154`.

- Use the spike's `authForm(schema: AuthSchema, path: '/api/auth/login' | '/api/auth/register', redirectTo: () => string): SuperForm<{email:string; password:string}>`.
  The helper exports only `authForm`. Its private `AuthSchema` is the spike's zod object with string email and password.
  Use `superForm`, `defaults(zod4(schema))`, `SPA:true`, the endpoint as form ID, and `resetForm:false`. Show form messages at `data-testid="form-error"`.
  Use required email inputs. Require a nonempty login password. Require 12 to 512 characters for registration and confirmation. Keep the 512-character login input limit.
  Preserve API validation for Unicode passwords. Measure password length in Unicode code points when enforcing Go's limits.
- The mail answer adds the reset link on login. OIDC adds the existing buttons on login.
  Give the buttons the sanitized `next`. Fetch `GET /api/auth/oidc/providers` for the 200 array of names and labels.
  Use ordinary document links to `/api/auth/oidc/{provider}/start?next=<encoded-path>`. Encode the provider segment.
  Capture the provider click for the pending-flow marker in the embed login component. Keep the shared component byte-identical.
  The start and successful callback both redirect with 303. Go validates state and the return path, signs in, and redirects to the stored path.
  The callback is `GET /api/auth/oidc/{provider}/callback`. A limited callback redirects to `/login?error=rate_limited`.
  Show `Too many sign-in attempts. Try again later.` there. See `kit/auth/oidc.go:118`, `:297`, `:401`, and `kit/auth/ratelimit.go:632`.
- Preserve token privacy on the first document response, including its first asset request.
  The node token load sets `Referrer-Policy: no-referrer` and `Cache-Control: no-store` in `auth/files/web/src/routes/reset/[token]/+page.server.ts:5`.
  For embed with auth and mail, add `resetPageHeaders` to `auth/files/api/cmd/api/reset.go.tmpl` and wire `app.WithMiddleware(resetPageHeaders)` in `api/files/api/cmd/api/main.go.tmpl`.
  Match GET and HEAD for `/reset/<single-segment>`. Set both headers at response commit, including implicit writes and 304 responses.
  The SPA handler sets its own cache header at `kit/app/spa.go:118`. Preserve its CSP, compression, ETag, and status.
  Keep the reset referrer meta on both Svelte pages. Do not change `web/files/web/src/app.html.tmpl`. Each request of the shell goes to the same origin, and the Go middleware covers the document response.
  Keep all node outputs and no-auth outputs byte-identical.
- The admin flag load calls `requireRole(user, url, adminRole)` before reading the admin endpoint. Pass the imported role from `#lib/flags.gen.js`.
  Show the menu link only for that role. Copy the names, signatures, types, and relative paths from the spike's `lib/flags-admin.ts`.
  Use `listFlags(fetch)`, `putRule(fetch,key,rule)`, `putUser(fetch,key,email,enabled)`, and `clearUser(fetch,key,email)`.
  Keep `ruleSchema`, `userSchema`, and `clearSchema` from the node schema. Show API errors at the corresponding form.
  GET returns the admin data. The two PUT operations return the updated entry. DELETE returns 204. Encode key and email segments.
  Keep the Go role checks on every call. See ADR 0029 sections 8 and 10. After a save, refresh both admin and public data in one invalidation.
  Clear pending UI state on all outcomes.

### 10.4 Module and generator boundaries

Replace the auth checks at `internal/gen/newapp/newapp.go:150` and `internal/modules/select.go:66` with the same policy.
Share the pure check in the newapp package, which select already imports. Check explicitly requested names before dependencies so a request for mcp names mcp.
At creation, retain the missing-dependency error for `--modules live` alone. At addition, resolve required packs as today.
Apply the check to resolved dependencies too. Keep the existing API-only checks. Module failures occur before writes, branch creation, and upgrade state.

The following table gives complete CLI errors. Join the two columns with a newline.

| First line | Last line |
| --- | --- |
| `cannot use apikeys in embed mode: the API key pages require a SvelteKit server` | `Try: use --frontend-mode node for apikeys` |
| `cannot use billing in embed mode: the billing pages require a SvelteKit server` | `Try: use --frontend-mode node for billing` |
| `cannot use audit in embed mode: the history pages require a SvelteKit server` | `Try: use --frontend-mode node for audit` |
| `cannot use mcp in embed mode: the module requires apikeys` | `Try: use --frontend-mode node for mcp` |

- Auth, flags, and live pass. Base, api, web, ci, deploy, console, jobs, mail, monitoring, backups, secrets, and tofu keep their existing requirements.
  None needs another SvelteKit server page. Mail enables the auth reset family. Console provides an independent operator service.
  CI already starts the tagged Go binary for embed smoke tests. Monitoring's web-server tracing already selects node mode.
  The evidence is each named pack's `pack.toml`, `web/pack.d/tracing.toml`, and `web/files/.github/workflows/e2e.yml.tmpl`. The internal example pack is `_sample`.
- `spinup g audit` and `spinup g resource --audit` cannot attach audit in a supported embed app, including with `--api-only`.
  Refuse explicit audit requests there with the audit error above, before the generic advice to add audit.
  Cover the entry points in `internal/gen/audit/audit.go` and `internal/gen/resource/audit.go`.
  Keep the lower-level check for a legacy or hand-edited lock that already contains audit.
  For an explicit request with audit already present and history pages enabled, return the history-page error.
  Its exact history-page error is `cannot generate history pages in embed mode: the history page requires a SvelteKit server` followed by `Try: use an app with --frontend-mode node`.
  A refusal returns no partial plan. See `internal/gen/resource/history_pages.go:21`.
- For module addition, inspect the **locked** auth pack for the embed login load source specified in section 10.1.
  If an old template archive lacks it, fail before preview with `cannot add auth in embed mode: the locked templates lack the browser auth pages` followed by `Try: run spinup upgrade, then repeat the module addition`.
  This applies to transitive additions. A new CLI must never render an old node login into an embed app.

### 10.5 Resource pages and standalone pages

Select the page family from the lock in `internal/gen/resource/pages.go:91`. Keep the existing node table and templates intact.
Use the existing page data, path inflection, component checks, registered part, and client post-step.
Under `web/src/routes/<plural-kebab>/`, write the following eleven scaffolds.

| Output | Implementation contract |
| --- | --- |
| `{+page.ts,+page.svelte}` | List and paginate. The list owns the row menu, toggle state, and delete dialog. |
| `new/{+page.ts,+page.svelte}` | Guard before showing inputs. POST the validated body to the collection. Navigate to the created item. |
| `[id]/{+page.ts,+page.svelte}` | Load one item. Show the read view, edit link, and delete dialog. |
| `[id]/edit/{+page.ts,+page.svelte}` | Load the item. Initialize from its values. PUT the full body and return to the item. |
| `fields.svelte`, `schema.ts` | Reuse `fieldsSvelte` from `pages_svelte.go` and `schemaTS` from `pages_schema.go`. Keep all field conversions. |
| `form.ts` | Share the dependency, ID parsing, typed item fetch, unreachable text, and problem mapping. |

Place the new Go template constants in `internal/gen/resource/pages_embed_load.go` and `internal/gen/resource/pages_embed_svelte.go`.
Name the constants `embedListTS`, `embedNewTS`, `embedItemTS`, `embedEditTS`, `embedFormTS`, `embedListSvelte`, `embedNewSvelte`, `embedItemSvelte`, and `embedEditSvelte`.
The source reference is the spike's `web/src/routes/todos/`. Keep its accessible labels, heading levels, menu behavior, and one-shot feedback.

- Export `RESOURCE_DEP = 'app:resource:<plural-kebab>'` in each `form.ts`. A namespaced key prevents collisions with `app:session` and `app:flags`.
  Export the spike's `id`, `getItem`, `notFound`, `unreachable`, and `applyFailure` under those names. Use the same resource key for loads and writes.
  Use `id(value: string | null): number`, `getItem(fetch: F, param: string): Promise<Item>`, and `applyFailure(form: SuperValidated<Values>, problem: Problem | undefined, status: number): void`.
  Both messages are strings. The not-found text is `This <resource in words> does not exist.`
- Omit all auth imports for no-auth resources. For auth, await the parent and call `requireUser` in each load.
  With `--role`, use `requireRole` with the declared roles instead. The Go API guards every operation, including direct writes.
  Default ownership and `--shared` follow ADR 0015. Never send an owner ID from the form.
  An invalid ID and another owner's ID both show the resource's 404 view. The Go endpoint returns 404 for the other owner's row.
- Use the browser's typed `api.GET/POST/PUT/DELETE` on the existing API paths. Supply the observed load fetch and observed mutation fetch when auth is present.
  Both API clients support the fetch option. Keep the original time value when the field converter needs it.
  Use superforms in SPA mode for create and edit. Preserve field errors, form errors, dirty values, and post-success navigation. Escape all rendered text.
- Read 20 rows with `limit=20` and `offset=(page-1)*20`. A missing, nonpositive, or invalid safe integer selects page one.
  Redirect past the end to the last page, with a minimum of one. Invalidate the current list after writes to retain its query and page.
  For `--live`, call `liveRefresh('<plural_snake>', { invalidate: RESOURCE_DEP })` on the list. Use this example in embed advice from `spinup g live`.
- Toggle only the first non-nullable bool. Suppress concurrent clicks for that row. GET the current item.
  Send a full PUT to `/api/<collection>/{id}` with the changed bool and the latest converted values. Restore the checkbox on failure.
  Confirm delete in the alert dialog before DELETE. Cancel sends nothing. Treat a successful delete and an already missing row as complete.
  Refresh the list in place. From the item view return to the list. Show the success toast once.
- Catch transport exceptions on reads and every mutation. Show `The server did not answer. Check the connection and try again.` for a transport failure.
  Use a retryable page error on load. Preserve user input on submit failure. Clear each pending flag in `finally`, including optimistic row state.
  A second attempt must work after a failed GET during toggle, PUT, POST, or DELETE.
- In `internal/gen/resource/nav.go:29`, remove the embed early return. For embed use `+page.svelte` **and** `form.ts` as the resource marker.
  Login and reset contain `schema.ts` and must never enter navigation. Keep the existing node marker.
  Combine disk files, planned files, and removals. Sort by href. Use the first href for home and `/` for an empty list.
- Destroy uses the unique union of both families and the existing legacy paths in `pageDestroyPaths`. Keep the existing lock hash and symlink protections.
  Never remove user edits, untracked files, or migrations. Rebuild nav and live registrations through `internal/gen/destroy/destroy.go:117`.
  Keep node-only page paths from claiming an unrelated tracked file in embed mode. For an extra family-specific candidate, require the locked template identity `gen/resource`. See `internal/gen/destroy/destroy_test.go:31`.
- In `internal/gen/page/page.go:120`, make `--server` request the mode's load file. A requested load gives role-aware projects the same CLI in both modes.
  Embed writes scaffold `web/src/routes/<route>/+page.ts` with `export const load: PageLoad` returning `{title}`.
  Use the same parent and role guards as a resource. With no auth, return the title directly. Show the correct filename in the generated Svelte component.
  Without the flag, generate only the plain component. Keep `--role` dependent on the load flag and a declared auth role.
  Preserve node's existing diagnostics and generated bytes. For embed without the flag, report `cannot generate a role-guarded page without a load function\nTry: add --server`.
  Change the CLI help and its row in `docs/site/commands/generate-page.md` to name both load files.
  The client guard controls navigation. A developer must authorize any data endpoint in Go.

### 10.6 Acceptance tests

`testdata/e2e/web/run.sh` selects `E2E_FRONTEND_MODE=node|embed`. Default to node and reject unknown values.
Pass the same variable to Playwright. Keep node's current fixture, API port, separate web port, forwarded-address configuration, and two processes.
Keep its port allocator. Select distinct free loopback ports. Exclude 55432. Embed uses one allocated API port for all three origins.
Set `PUBLIC_ORIGIN`, `E2E_BASE_URL`, and `E2E_API_URL` to that HTTP origin. Use the supplied disposable `DATABASE_URL` only.
Generate embed with `--modules ci,auth,flags,live --frontend-mode embed` and local `SPINUP_KIT_REPLACE`.
Generate `spinup g resource todo title:string done:bool 'due:date?' --live` and migrate.
In the generated web directory, run the frozen offline install, check, test, and build. The web pack has no `lint` script, and this run adds none. Build the web before compiling the tagged Go binary.
From `api/`, run `go build -tags embedweb -o ../api.bin ./cmd/api`. Start that binary with `SPINUP_API_DOCS=true`. Wait for its health check.
Use the repository's bundle check and all six specs, then the generated smoke spec. Keep browser specs in `web/e2e/` after Vitest finishes.
The existing launcher and generated workflow provide the build and cleanup examples. Run the modes serially on a disposable database. Enforce the budget immediately before serving the built app.
If the budget check fails, the launcher fails. A run without the budget check cannot satisfy the release gate.

| Spec | Assertions |
| --- | --- |
| `auth.spec.ts`, `shell.spec.ts`, `ratelimit.spec.ts`, `apidocs.spec.ts` | Keep all existing assertions in both modes. Repeat auth and shell on the embed live fixture with `--repeat-each=10`. |
| `todos.spec.ts`, two toggle waits | Before clicking, await the matching response concurrently with the click. Match the node POST action `?/toggle` at the list path or the embed PUT at the specific item's API path. Retain checkbox and pagination assertions. |
| `todos.spec.ts`, another owner's item | Node document 404. Embed document 200, client view “Page not found”, and direct owner-scoped API GET 404. Assert no other user's row appears in either mode. |
| `todos.spec.ts`, JavaScript disabled | Node submits the checkbox and persists the change. Embed serves the shell with no checkbox. Read the row through the API and verify its bool stayed unchanged. |
| `xss.spec.ts`, markup | In `helpers.ts`, parse **script-src** tokens. Accept a nonempty nonce or SHA-256 source. Reject unsafe-inline and unsafe-eval. Preserve all DOM, execution, dialog, and CSP-violation assertions. |
| `xss.spec.ts`, two documents | Node requires two distinct nonces. Embed requires the same valid SHA-256 hash across both responses. Verify it against the actual inline boot script and retain the stage 0 directives. |

Add embed cases in `auth.spec.ts`, `shell.spec.ts`, and `todos.spec.ts`. Use two pages in one browser context.
Cover account replacement, visibility recovery, API 401 recovery, failed logout, and aborted CRUD writes.
Open the live list before sign-out. Assert the exact final URL `/login`. Include a late stream 401 and a flags admin save under an authorized account.
Keep the source specs in `testdata/e2e/web/tests/`. Real navigation and an injected transport failure test the behavior that a rendering assertion cannot establish.

| Existing test | New expectation at its integration point |
| --- | --- |
| `testdata/script/embed.txtar` | Auth creation succeeds. Plain and load pages work. Resource dry-run plans browser pages without writing a migration. Retain the plain embed build and image checks. |
| `testdata/script/module_add.txtar` | Adding auth makes a review branch with browser pages and no server auth files. The main checkout stays clean. A forbidden module fails before creating state. Retain API-only refusal. |
| `testdata/script/live_module.txtar` | Embed auth plus live creates the Go wiring and browser helper. Live without explicit auth on new still fails for the missing dependency. |
| `internal/gen/newapp/newapp_test.go:538` | Exercise embed auth, flags with auth, and live with auth. Check all four exact refusals and the conflicting API-only option. |
| `internal/modules/select_test.go:89` | Add auth alone and via flags and live. Verify the dependency order, answers, each forbidden name, old archive guard, and existing jobs case. |
| `internal/gen/resource/pages_test.go:603` | Verify the eleven embed scaffolds, plain API-only plan, role and ownership variants, and absence of server files. |
| `internal/gen/page/page_test.go:144` | Check the one-file default and the two-file load variant, including title, auth, role, and no server import. |

Add the following regression files. Generated Vitest filenames and conditions are in section 10.1.

| Target | Cases |
| --- | --- |
| `internal/templates/embed_session_test.go` | Render root and watch with auth, flags, and neither. Verify conditions and no-auth bytes. |
| `internal/templates/embed_auth_test.go` | Auth with and without mail and OIDC, including the reset header wiring. Update the managed-helper expectation in `golden_auth_test.go`. |
| `internal/templates/embed_flags_live_test.go` | Verify shared schemas, browser admin calls, and live helper selection. |
| `internal/gen/resource/pages_embed_test.go` | Mixed field types, full-body toggle, both clients, guard before fetch, scoped live invalidation, and the plain no-auth family. |
| `internal/gen/resource/nav_embed_test.go` | Mix login, reset, real resources, and removals. Verify sorted nav and home. |
| `testdata/script/embed_auth_modules.txtar` | Both selection commands, all four exact errors, audit generator entry points, no writes, and recovery from a stale locked pack. |
| `testdata/script/embed_resource.txtar` | Generate, verify that repeated creation still reports the existing resource, then destroy. Verify removal of unchanged pages, retention of edits, nav rebuild, and the API-only path. |
| `auth.test.ts` | All node safe-redirect cases, guest and role guards, errors including 429, and no nested return target. |
| `session-watch.test.ts` | Parallel bootstrap, conditional flags, event coalescing, completed navigation, changed ID and role, rejected stale reads, teardown, and refresh after save. |
| `sign-out.test.ts`, `live-session.test.ts` | Record stop-before-POST ordering, duplicate calls, registration during pause, late callbacks, failed logout, resumed snapshots, and retry. |

Use single quotes for testscript quoting. Preserve existing node golden trees byte for byte.
Update only `testdata/golden/web-embed/web/vite.config.js` in the plain embed tree.
Add `TestGoldenWebEmbedAuth` in `internal/templates/golden_web_embed_auth_test.go`, selected by `PACK=web-embed-auth`.
Create `testdata/golden/web-embed-auth/` for the auth, flags, live, and ci selection.
Snapshot the selected browser twins, shared admin schema, root shell, menu, and rendered guidance. Omit duplicate UI vendor files.
Assert absence of node-only files against the **full** render before filtering. Run the deterministic render check.
The new golden is necessary because the plain embed tree exercises none of these conditional files.
Use explicit pack selection with `base,api,web,ci,auth,flags,live`. Set `app_name=todo`, `module=example.com/todo`, and the default pnpm and API client.
Enable agent guidance. Include `web/package.json`, `AGENTS.md`, and every selected output from the section 10.1 table, plus `web/src/routes/admin/flags/schema.ts`.
Use separate render cases with `mail` and `auth_oidc=true` for optional files.

### 10.7 Upgrade and digest

An upgrade renders the same locked answers against the new templates. An existing embed app without auth takes the managed Vite change.
Its layouts retain their content. It receives no auth helper, browser guard, session request, or new dependency. Normal lock provenance follows the selected sources.

Module addition renders old and new answers **at the same locked version**. See `internal/upgrade/module.go:54` and `:83`.
The planner compares disk bytes, locked hashes, and the two renders at `internal/upgrade/plan.go:176` and `:306`.
It creates missing new files. It replaces an untouched tracked scaffold. For edited text, it merges with the old render as base.
A conflict uses the existing review and continue procedure. A tracked missing file and a tombstone stay absent.
Ordinary scaffolds do participate in this process. The generator-owned and seed exceptions have separate rules.

In node mode, the layout and menu respond to the module answers this way. The auth-only menu first appears when adding auth.
Embed needs the same process for both root layouts, the home load and component, and the menu. Adding flags changes the selected shell links and flags reader.
Adding auth also updates the generated API wiring on the module branch. Review that branch before merge.
Adding auth to an app with existing public resources does not convert their database rows or retrofit generator-owned API guards. Document this boundary.
Adding auth renders the selected browser helpers directly. This requires no special scaffold overwrite.
For embed flags, replace the node wiring advice from `internal/modules/flags.go:21` with a check of the browser root load and admin link.
For embed live, give the scoped invalidation example from section 10.5. Select these instructions in `internal/upgrade/module.go` using the locked mode.
Preserve node advice. Test pristine and edited layouts and a subsequent flags addition in the review branch.

| Pack | Digest decision | Reason |
| --- | --- | --- |
| web | `none` | The existing managed config merges normally. The remaining outputs are conditional templates and new files. |
| auth | `none` | Browser files are new for a previously refused combination. Reset header wiring uses the normal template merge. |
| flags | `none` | The browser helper and admin pages first appear when this combination becomes available. |
| live | `none` | The browser helper is new for embed. Existing node helpers render identical bytes. |
| api | `none` | Only the new embed auth and mail combination enables reset header middleware. |
| deploy | `none` | The managed Caddy template merges normally. Its new clauses require live data or reset pages in embed mode. |

Refresh each changed pack's digest at its integration commit. Keep all lockfiles and kit sources outside this change.
The base `web/files/web/package.json.tmpl:14` has check and test scripts and no lint script. This run does not change `package.json.tmpl`, `pack.d/deps.toml`, or a lockfile.

### 10.8 User documentation and guidance

| File | Required change |
| --- | --- |
| `docs/embed.md` | Replace the mode and refusal tables. Describe auth, flags, live, resources, redirects, and the four refusals. Explain the observable losses below. |
| `docs/web.md` | Distinguish the universal browser load and the node server load. Describe HTTP authority, client validation, and API calls. |
| `docs/commands/module.md` | Document the release set, locked-template upgrade, review branch, and existing public resources. Remove the blanket auth refusal. |
| `docs/commands/generate-page.md` | Show both filenames for the load flag and the role guard. Replace the obsolete troubleshooting row. |
| `docs/build/flags.md` | Replace the limit at line 410. Describe public refreshes, save invalidation, admin visibility, and Go authorization. |
| `docs/build/live.md` | Replace the limit at line 385. Document scoped invalidation and stream shutdown on sign-out. |
| `docs/adr/0014-m10-contracts.md`, `docs/adr/0029-feature-flags.md`, `docs/adr/0033-live.md` | Add dated amendments pointing to section 10. Retain the historical decisions. |
| `CHANGELOG.md` | Add an Unreleased entry for embed sign-in, reset, OIDC, flags, live, resource pages, and the browser load flag. Name the four deferred modules. |
| `auth/fragments/agents-rows.md.tmpl` | For embed, qualify “Limit a page to roles” as a browser guard. Direct authors to protect the data in Go. Keep the command. |
| `web/fragments/agents-rows.md.tmpl` | For embed with auth, add “Read the signed-in user in a page” with `await parent()` in `+page.ts` and the embed guide. |

The flags and live guidance rows give valid CLI commands in both modes. Keep them. The base module-list row also applies in both modes.
Restrict both guidance changes to authenticated embed renders. The plain embed and node guidance have a byte contract.
For the first release, explain these differences in the embed guide:

- A signed-out protected document returns a public shell with 200. JavaScript redirects after reading the API. Deep-link and owner errors have a client 404 view.
- Forms require JavaScript. Validation in the browser improves feedback. Go remains responsible for validation, session, CSRF, role, and ownership.
- The shell uses a stable boot-script hash. Stage 0 already supplies `form-action`, image, font, and connection directives.
- A signed-out bootstrap produces the console 401. Another tab's auth transition discards old protected data. Failed sign-out retains the session and shows an error.
- Node server telemetry and SSR first paint do not apply. Browser trace coverage and first paint time are not checked.
- The spike measured 15,669 additional Brotli bytes. Report measurements from the release fixture separately.

The runnable block starting at `docs/embed.md:40` has two obsolete expected failures.
Replace the auth case at stage 2 with `spinup module add auth --dry-run --yes --non-interactive` inside the existing no-git fixture.
At stage 3 change the settings case to a successful dry run that lists `+page.svelte` and `+page.ts`.
The subsequent build preview depends on that fixture staying unmodified.
The node-mode “Limit a page to roles” transcript at `docs/commands/generate-page.md:81` keeps its current error and output.
The other section 7 documentation corrections are prose. No other existing runnable block requires different output for these behavior changes.

### 10.9 Deploy and budgets

The embed catch-all imports the API upstream at `internal/templates/packs/deploy/files/deploy/Caddyfile.tmpl:82`.
The default proxy discards untrusted incoming X-Forwarded-For and forwards the peer address. See the Caddy template at line 25 and ADR 0016.
The API trusts private proxy peers by default (`kit/auth/auth.go:205`). It walks the forwarded chain from the trusted end (`kit/auth/clientip.go:91`).
Thus a standard private Compose network supplies the client address to the limiter. A CDN deployment still requires the documented trusted proxy configuration.
The API service receives `PUBLIC_ORIGIN` at `internal/templates/packs/deploy/files/deploy/compose.yml.tmpl:41`.
The generated API reads it at `api/files/api/cmd/api/main.go.tmpl:102` and passes it to `auth.WithTrustedOrigins` at line 139.
Caddy replaces untrusted incoming forwarded addresses (`deploy/files/deploy/Caddyfile.tmpl:25`).
ADR 0016 records an IPv6 limitation on the default Docker bridge. Clients behind its gateway can share a bucket.
The kit calls `AddTrustedOrigin` at `kit/auth/auth.go:242`. Both checks already have the required inputs. A live TLS deploy was not checked.

Preserve ADR 0033 streaming behavior. The `/api/live/*` block at Caddy line 67 currently exists only inside the node branch.
In embed with live, emit the same API upstream with `flush_interval -1` **before** the API catch-all.
For embed with auth and mail, override the general referrer header at Caddy line 53 on the token document.
Set `Referrer-Policy: no-referrer` and `Cache-Control: no-store` on the downstream response for GET and HEAD to `/reset/<single-segment>`.
Use Caddy's deferred response header operation so the final response contains exactly one value for each header.
Keep the generated Go middleware for direct binary deployments. No change to address forwarding, Compose environment, or the kit is required.

| Check | Evidence and release decision |
| --- | --- |
| Repository e2e gate | `perf/budgets.json:2` sets 666,000 raw and 183,000 Brotli bytes. The spike used 659,850 raw and 183,348 Brotli bytes. Raw fits by 6,150. Brotli exceeds the gate by **348**. |
| Application doctor | `internal/doctor/webbundle/webbundle.go:21` sets defaults of 1,500,000 raw and 400,000 Brotli. Both spike totals fit. An app can supply stricter limits in `web/bundle-budget.json`. |
| Perf suite | `scripts/perf/suite_web.py:389` measures the node resource fixture. Its baseline is 578,548 raw and 158,359 Brotli bytes at `perf/baseline/apple-m1-max.md:191`. |
| Embed baseline | `scripts/perf/suite_web.py:529` uses ci alone with no resource. The baseline records a 35,110,130-byte binary and 53,618 requests/s at `perf/baseline/apple-m1-max.md:211`. It has no authenticated bundle baseline. |

The node limits in `perf/budgets.json` do not change. They belong to the node fixture (`ci,auth` and a `todo` resource).
The embed fixture is another app: it adds flags and live data, and its browser holds the forms, the validators, and the API client.
So the embed launcher checks against its own file, `perf/budgets-embed.json`, with the same two keys: `python3 -I scripts/perf/bundle.py check build <repo>/perf/budgets-embed.json`.
The main loop writes that file from the measured release fixture: each measured total plus 5 %, rounded up to the next 1,000 bytes.
Before that, the build units remove browser code that two files hold two times. Do not skip the check, and do not update a baseline from the spike.
The report of the run gives the measured raw and Brotli totals of both modes.

### 10.10 Rulings during the build

The build lanes found points that sections 10.2 and 10.6 left open. These rulings override the text above where it differs.

- `loadSession` fails closed. Only a 401 means signed out. A transport failure or another status throws `error(503)`.
- The root load does not throw. On a failed session read it returns the last verified session data and sets `sessionError` (a string, or `null`).
  The root layout then hides every page and shows a card with a retry button (`data-testid="session-error"`). A thrown error in the root load leaves a blank page.
- The 401 loop guard has no timer. `observedFetch` ignores a 401 of a request that was sent while a session check ran.
- `watchSession` consumes the storage key `spinup:oidc-pending`. The login page sets the key on the provider click itself.
- Any 2xx answer of the logout call counts as success.
- The root layout imports `session-watch` for its side effect, calls `watchSession()` one time, and chains `flushSessionCheck` on the completed navigation.
- `requireGuest` sends a signed-in visitor to `home`, as node mode does. It does not read `redirectTo` for a signed-in visitor.
- The marker of an embed resource for the navigation is `form.ts` plus `+page.svelte`. The login page has a `schema.ts`, so `schema.ts` cannot be the marker.
- `web/package.json` has no `lint` script, and this release adds none. The launcher runs `check`, `test`, and `build`.
- The embed launcher relies on the managed embed `vite.config.js`: its adapter writes the build into `api/internal/webdist/dist`. The launcher checks that `dist/index.html` exists before `go build -tags embedweb`.
- The test title "each page response has its own script nonce" stays in both modes. In embed mode the test checks the stable SHA-256 source.
- **The reset token of embed mode is in the URL fragment.** Sections 10.3 and 10.9 put the token in the path `/reset/<token>` and added response headers for that document.
  The build found that the Go access log and the server span then record the token, because the one binary serves that path. Node mode has no such record in the Go API.
  So the embed render passes `auth.WithResetURL(<origin>/reset/confirm)` and the new kit option `auth.WithResetFragment()`. The mail link is `<origin>/reset/confirm#<token>`.
  A browser does not send a fragment to a server. No access log, trace, proxy log, or `Referer` header holds the token.
  The page `/reset/confirm` reads the fragment one time, keeps the token in memory, and removes the fragment from the address bar with `history.replaceState`. The token goes only in the JSON body of the confirm call.
  The middleware `resetPageHeaders` and the Caddy header block for `/reset/<token>` are not necessary and do not ship. `main.go` of the API has no change.
  Node mode keeps the path link `/reset/<token>` and its bytes. A generated embed app with `mail` needs a kit version that has `auth.WithResetFragment`.
- **A guard never acts on a session that is not verified.** The first review and the browser run found that a leaf guard redirected after a failed session read. The retry card then did not show, and the deep link was lost.
  While the last session read failed, `requireUser`, `requireRole`, and `requireGuest` throw an HTTP error 503. They do not redirect, and they do not return.
  The root layout hides its children and shows the retry card. The address bar keeps the deep link. After a successful retry, the leaf load runs again and the guard decides on verified data.
  The signature of the guards does not change. The session module owns the state.
- An identity change does not wait for the flags read. The session read decides the identity. A slow `GET /api/flags` cannot keep the page of the earlier user visible.
- The resource edit page takes its form state from the item of the current load. A client navigation between two edit pages cannot save to the earlier item.
- The reset page takes the token in its load, before the root load settles, and keeps it in module memory. A failed session read does not leave the token in the address bar.
- The embed fixture of the e2e launcher is `ci,auth,flags,live,mail` with the `todo` resource (`--live`), a public flag `beta_banner`, and an admin account from the operator `user create` command.
  The reset specs read the mail from a small SMTP sink inside the Playwright process. The log transport of the kit writes no link, so a log cannot give the token. No second server process starts.
- The launcher fails when the budget file of its mode is missing. `perf/budgets-embed.json` holds the limits of the embed fixture: 707,000 raw bytes and 198,000 Brotli bytes (measured 672,925 and 188,370, plus 5 %, rounded up).
- Known limit of the browser suite: sign-out aborts the held live stream, so a 401 that the stream gets later has no receiver. The suite proves only that the page stays at `/login` with one document load.
- **The rulings of the second review.** The held reset token lives for one visit of `/reset/confirm`. A client navigation away drops it, also behind the retry card. A retry keeps it.
  A fragment that arrives while the document is at `/reset/confirm` is taken at once, and the form starts again for the new token.
  The edit page sets `multipleSubmits: 'allow'` and keeps a set of the item IDs whose save runs. So a held save of one item does not drop the submit of the next item, and a double submit of one item sends one request.
  The edit page, the item page, and the new page ignore the answer of a visit that ended: no `goto`, and no change of a value, an error, a dialog, or a draft. A success still shows its toast.
  Known effect: after a navigation from item A to item B and back, the save button of A shows busy until the held save of A answers.

## 11. Stage 4: browser pages for apikeys, billing, audit, and mcp (M1 contract)

This section is the M1 contract of the "remove Node" program. It continues section 10 of this ADR. It is stage 4 of the plan in section 8: embed mode gets browser pages for four modules, and the four refusals go away. Node mode keeps its bytes in M1. Every rule below is a ruling. A unit that finds a conflict stops and reports it.

### 11.1 Scope and non-goals

M1 does these things.

- The packs `apikeys` and `billing` render browser pages in embed mode.
- The generators `spinup g audit` and `spinup g resource --audit` render the history page family in embed mode.
- The `mcp` module works in embed mode. It needs no web page. It needs a Caddy rule and a dev proxy line.
- The embed shell (layout, root load, user menu) links to the new pages with the same links as node mode.
- The refusals in `internal/gen/newapp/embed.go`, `internal/modules/select.go`, `internal/gen/resource/audit.go`, and `internal/gen/resource/history_pages.go` go away. The old-template guard of `module add` covers the new modules.
- A static check helper (unit M1.0) so that each pack unit can type-check and unit-test its TypeScript and Svelte offline.
- Tests, goldens (named, built by the main loop), testscripts, e2e specs, one app gate, docs, and the bundle budget.

M1 does not do these things. They belong to later milestones or to the owner.

- No change to the package manager, to bun, to the node sidecar, or to Playwright.
- No removal of node mode. No change to any file that only node mode renders.
- No codemod. No migration of existing apps. No change to the `todo` app.
- No page for `mcp`. No new dependency. No change to a kit package.
- No change to `internal/stackversions/stackversions.yaml`, to a lockfile, or to `pack.d/deps.toml`.

Node bytes rule. Each golden tree that exists today stays byte-identical. This includes the embed trees `web-embed` and `web-embed-auth`, because every embed change of M1 is conditional on a module that those trees do not hold. The trees are: `web`, `web-embed`, `web-embed-auth`, `web-variants`, `apikeys`, `billing`, `mcp`, `audit`, `deploy`, `live`, and every `gen-*` tree. The only new trees are in section 11.12. A template edit uses `when = "frontend_mode != 'embed'"` on the old entry and a new `when = "frontend_mode == 'embed'"` entry for the new file. An edit inside a shared template uses a template branch that renders the old bytes when the condition is false.

### 11.2 Mechanics that every pack unit follows

These rules come from sections 10.1 to 10.3 and from the loader.

1. A node entry that stays keeps its literal `path` and its `source`. It gains `when = "frontend_mode != 'embed'"` only when embed mode must not render it. The node entries stay in `pack.toml`.
2. The embed entries of the packs `apikeys` and `billing` live in a new fragment `pack.d/embed.toml` of the same pack, as `packs/auth/pack.d/embed.toml` does. The reason: an old-archive test removes the whole fragment with `-- stale/DELETE --` (section 11.9.2). An embed entry uses a `source` under `embed/` in the same pack. Its `when` is `frontend_mode == 'embed'`.
3. When the embed path equals a node path, the loader rejects a duplicate literal key (`internal/templates/loader.go:202`). Write the embed `path` in the alias form: `path = '[[ "web/src/routes/settings/api-keys/+page.svelte" ]]'`. Section 10.3 of this ADR and `internal/templates/packs/auth/pack.d/embed.toml` show the form.
4. A file that both modes use stays one entry with no `when`. The files that stay shared are `settings/api-keys/schema.ts`, `admin/apikeys/schema.ts`, `lib/apikeys.gen.ts`, `lib/billing.gen.ts`, and `web/src/lib/components/app/history-list.svelte` of the audit pack.
5. A new `lib` file has class `managed`. A page file has class `scaffold`. A unit test of a `lib` file has class `managed`.
6. A browser page never uses `$lib`. It uses the `#lib` alias, as the flags page does.
7. A browser API call uses a relative URL such as `/api/me/keys`. It never uses `__PUBLIC_ORIGIN__` for a call. It calls through `observedFetch(fetch)` from `#lib/session-watch.js`, so that a 401 answer starts the session watch. The page `load` gets `fetch` from the load event and passes it in.
8. A `lib` file and a page never call `console.*`, and never put a request body, a response body, a token, or a header in an error message or a log. (The flags lib logs a transport error. M1 files do not. The render test asserts no `console.` text, except the one fixed warning of `loadBilling` in section 11.4.3.)
9. A page `load` awaits `parent()` and runs the guard (`requireUser` or `requireRole` from `#lib/auth.js`) before the first API call. The guards throw the redirect to `/login?redirectTo=...`.
10. A page that reads data calls `depends(KEY)` with a module key. A write invalidates only that key with `invalidate(KEY)`. A write never calls `invalidateAll`.
11. A write checks `session.generation` (`#lib/session.svelte.js`) after the `await` of the request. If the generation changed (sign-out, another identity), the page drops the result and sets no state. Follow `internal/templates/packs/flags/embed/lib/flags-admin.ts` and `.../routes/admin/flags/+page.svelte` for the pattern, including `pendingKey`.
12. A form uses plain `zod` `safeParse` with the shared `schema.ts`. It does not use `superforms`. The page builds the input object from component state first (section 11.3.4 rule C). The Go API answers a field error as a problem document. The `lib` maps it to `errors.fields[field]`.
13. No page uses `{@html}`, `innerHTML`, or `outerHTML`. `TestNoRawHTML` (ADR 0036) scans the packs.
14. Port rule. An embed page ports the node page of the same route. It keeps every visible text, every `data-testid`, every class, every aria label, and the order of the cards. Only the data flow changes: a form action becomes a click or submit handler, and `form` becomes component state. A node text that this contract does not list as changed stays word for word. A unit reads the node page before it writes the embed page.
15. A new `_test.go` helper in package `templates_test` has a unit prefix in its name (`apikeysEmbed...`, `billingEmbed...`, `shellEmbed...`). A unit may call the existing helpers `embedAuthAnswers`, `checkEmbedRender`, `embedAuthPacks`, and `testutil.RenderPack`. This keeps parallel units from declaring the same name.
16. Each pack that changes adds a line to `internal/templates/packs.digest`. The main loop does it after each merge (section 11.17). The codemod id is `none` for each pack. Until then `TestPacksDigest` fails for the changed pack. This is expected. A unit check skips it with `-skip 'PacksDigest'` and never edits the digest.
17. A new golden test skips when its tree is absent and `SPINUP_GOLDEN_UPDATE` is not `1`. Use `os.Stat` on `testdata/golden/<name>`, then `t.Skipf("golden tree %s is created by the main loop", name)`. Then the check of a lane stays green until the main loop adds the tree.

### 11.3 Module `apikeys`

#### 11.3.1 API routes and the proof of Go-side checks

The browser pages call the routes of `kit/x/apikeys/routes.go:33-42`. The pages do not check anything that the Go side does not check.

| Route | Go-side check | Use in the page |
|---|---|---|
| `GET /api/me/keys` | `a.RequireUser` | answer `{ plan, max_keys, today, keys, usage }` |
| `POST /api/me/keys` | `a.RequireUser` | create a key, answer `{ key, token }`, the token shows once |
| `DELETE /api/me/keys/{id}` | `a.RequireUser` (owner scope in the store) | revoke |
| `GET /api/admin/apikeys` | `a.RequireRole(a.Roles().Admin)` | admin page list |
| `PUT /api/admin/apikeys/users/{email}/plan` | `a.RequireRole(a.Roles().Admin)` | set a plan |
| `DELETE /api/admin/apikeys/keys/{id}` | `a.RequireRole(a.Roles().Admin)` | revoke any key |

Each answer sets `Cache-Control: no-store`. A request with a Bearer key cannot manage keys: `auth.WithBearer` plus the session-only rule of the manage routes gives 403. The page guard is a convenience for the redirect. The Go API is the authority. The create route decodes strictly (ADR 0027): a body with an unknown field, `null`, or `""` for `expires_in_days` is rejected.

#### 11.3.2 Files

All paths are in `internal/templates/packs/apikeys/`.

| Rendered path | Source | Class | File and condition |
|---|---|---|---|
| `web/src/lib/server/apikeys.ts` | `files/web/src/lib/server/apikeys.ts` | managed | `pack.toml`, add `frontend_mode != 'embed'` |
| `web/src/routes/settings/api-keys/+page.server.ts` | existing | scaffold | `pack.toml`, add `frontend_mode != 'embed'` |
| `web/src/routes/settings/api-keys/+page.svelte` | existing `.tmpl` | scaffold | `pack.toml`, add `frontend_mode != 'embed'` |
| `web/src/routes/admin/apikeys/+page.server.ts` | existing | scaffold | `pack.toml`, add `frontend_mode != 'embed'` |
| `web/src/routes/admin/apikeys/+page.svelte` | existing | scaffold | `pack.toml`, add `frontend_mode != 'embed'` |
| `web/src/lib/apikeys.ts` | `embed/lib/apikeys.ts` | managed | `pack.d/embed.toml`, `frontend_mode == 'embed'` |
| `web/src/lib/apikeys.test.ts` | `embed/lib/apikeys.test.ts` | managed | `pack.d/embed.toml`, embed |
| `web/src/routes/settings/api-keys/+page.ts` | `embed/routes/settings/api-keys/+page.ts` | scaffold | `pack.d/embed.toml`, embed |
| `[[ "web/src/routes/settings/api-keys/+page.svelte" ]]` | `embed/routes/settings/api-keys/+page.svelte.tmpl` | scaffold | `pack.d/embed.toml`, embed |
| `web/src/routes/admin/apikeys/+page.ts` | `embed/routes/admin/apikeys/+page.ts` | scaffold | `pack.d/embed.toml`, embed |
| `[[ "web/src/routes/admin/apikeys/+page.svelte" ]]` | `embed/routes/admin/apikeys/+page.svelte` | scaffold | `pack.d/embed.toml`, embed |

The two `schema.ts` files and `apikeys.gen.ts` keep one shared entry in `pack.toml`. The embed `+page.svelte.tmpl` has a `[[ if has "mcp" .modules ]]` block for the "Connect an AI client" card, as the node page has. The marker file for the old-template guard is `embed/routes/settings/api-keys/+page.ts` (section 11.9).

#### 11.3.3 The `lib` file `web/src/lib/apikeys.ts`

Copy the types and the response handling of `files/web/src/lib/server/apikeys.ts` (read it first), with these changes: no `__PUBLIC_ORIGIN__`, every request goes through `observedFetch(fetch)`, no `console.*`, and a body that is not JSON gives a result, not a throw.

Exports (the function names equal the node names):

- `APIKEYS_DEP = 'app:apikeys'` and `ADMIN_APIKEYS_DEP = 'app:admin-apikeys'`.
- The types `KeyScope`, `ApiKey`, `Plan`, `UsageDay`, `KeysOverview`, `NewKey`, `CreateKeyInput`, `Account`, `AccountsAdmin`, `ApiKeyErrors`, and `ApiKeyResult<T>` (the shape of `ApiKeyResult` equals the node shape: `{ ok: true, data } | { ok: false, status, errors: { fields, form? } }`).
- `listKeys(fetch)`: `GET /api/me/keys`. It normalizes `keys` and `usage` to arrays as the node lib does.
- `createKey(fetch, input)`: `POST /api/me/keys`. The JSON body is exactly the `CreateKeyInput` object. A key with value `undefined` is not in the body.
- `revokeKey(fetch, id)`: `DELETE /api/me/keys/${id}`.
- `listAccounts(fetch)`: `GET /api/admin/apikeys`, with the normalization of the node lib.
- `setPlan(fetch, email, plan)`: `PUT /api/admin/apikeys/users/${encodeURIComponent(email)}/plan` with body `{ plan }`.
- `adminRevokeKey(fetch, id)`: `DELETE /api/admin/apikeys/keys/${id}`.
- `rawCreateInput(name: string, scope: string, days: string)`: builds the object that `createSchema.safeParse` checks: `{ name: name.trim(), scope, expires_in_days?: Number(days) }`. When `days.trim()` is empty, the key `expires_in_days` is left out. Any other text goes through `Number(...)`, so `abc` gives `NaN` and the schema answers 'Use a whole number from 1 to 365.'.
- `pendingKey(form, id)`: the pending key of one form, as `pendingKey` of `flags-admin.ts`. The forms are `create`, `revoke`, `plan`, and `adminRevoke`.

A transport failure gives `{ ok: false, status: 503, errors: { fields: {}, form: 'The server is not available. Try again later.' } }` (the node text). A 5xx other than 503 gives the node text 'Something went wrong on the server. Try again later.'. A non-JSON answer gives the same shape with status 502. The functions never throw on a network error.

#### 11.3.4 Pages and rulings

Page `/settings/api-keys`. The `load` guards with `requireUser(user, url)` after `await parent()`, calls `listKeys(fetch)`, and returns `{ overview }` (the type `KeysOverview`). A failed read throws `error(status, text)` with the text of the node load. The page ports the node page card by card: the token card, the plan card (name, per-minute and per-day limits, "Used today (UTC)" with the progress bar), the keys card ("N of max_keys keys", the key table, the empty text "You have no keys. Create one below."), the 30-day usage table with the name 'revoked key' for a key that is gone, the create form, the revoke dialog, and the mcp card. The test ids `new-key-token`, `plan-name`, and `used-today` stay.

Rule C (input conversion). The create handler reads `name`, `scope`, and `days` from component state, calls `createSchema.safeParse(rawCreateInput(name, scope, days))`, and sends `parsed.data` to `createKey`. A schema issue shows at its input, with the first message for each field. The handler leaves the expiry out of the body when the field is empty. The same rule holds for the admin plan form: `planSchema.safeParse({ email, plan })`.

Token ruling. The one-time token (`data.token` of the create answer) lives only in component state. These rules hold.

1. The `load` never returns the token. The token never enters `page.data`, `page.state`, a URL, `localStorage`, `sessionStorage`, a cookie, a log line, an error message, or a toast text.
2. The token state is one `$state` variable in the page component (the name and the token). A new create replaces it. A successful create sets the state, then calls `invalidate(APIKEYS_DEP)`.
3. The component clears the token (sets it to `null`) in four cases: `onDestroy`, the `pagehide` event, a change of `session.generation`, and the start of a new create.
4. The token card has the node texts: the title `Key “{name}” is ready`, the description "Copy this key now. You cannot see it again.", the read-only input with `data-testid="new-key-token"`, and the Copy button. The copy button calls `navigator.clipboard.writeText`. A success shows the toast "Key copied." A failure shows the toast "The browser blocked the copy. Select the key and copy it by hand." and keeps the token visible.
5. A successful create shows no toast (the node page has none). The token card is the feedback.

Revoke. The revoke button opens the same confirm dialog as node mode. A confirmed revoke calls `revokeKey`, then `invalidate(APIKEYS_DEP)`, then shows the toast "Key revoked.". A failed revoke shows the text inline with `role="alert"` above the key table (node `revokeError`).

The mcp card. With the `mcp` module, the page shows the "Connect an AI client" card with the endpoint `${location.origin}/api/mcp` and the Cursor config of the node page (same text, same structure). The embed page uses `location.origin`, not `__PUBLIC_ORIGIN__`. The Go Origin check uses `PUBLIC_ORIGIN` of the deploy, so a mismatch is a deploy error that `spinup doctor` already reports.

Page `/admin/apikeys`. The `load` guards with `requireRole(user, url, adminRole)` where `adminRole` comes from `#lib/apikeys.gen.js`. It reads `listAccounts` and returns `{ admin }`. It calls `depends(ADMIN_APIKEYS_DEP)`. The page ports the node page: the plan select with a `datalist` of users, the plan write (toast "Plan saved."), the key table, and the admin revoke (toast "Key revoked."). The plan write uses `pendingKey` so that two quick writes for one user do not race.

#### 11.3.5 Edge cases

- A signed-out visit goes to `/login?redirectTo=%2Fsettings%2Fapi-keys`.
- A 403 on the admin page (a non-admin who opens the URL) goes through `requireRole`, which throws `error(403, ...)` as the other admin pages do.
- A 401 during a write starts the session watch through `observedFetch`. The page shows no token afterwards.
- The scope of a new key is `read` or `write`. The Go API gives the field errors.

### 11.4 Module `billing`

#### 11.4.1 API routes and the proof of Go-side checks

The browser pages call the routes of `kit/x/billing/routes.go:32-45`. `session()` wraps `a.RequireUser(sessionOnly(h))`, so an API key cannot call them.

| Route | Go-side check | Use in the page |
|---|---|---|
| `GET /api/billing/plans` | public, 503 when Stripe is not configured | the pricing page |
| `GET /api/me/billing` | session user, no Stripe check | the billing page and the root load. Without Stripe it answers the default plan. |
| `POST /api/me/billing/checkout` | session user, body `{ "price": "<lookup key>" }` (strict), 503 when not configured | start Checkout, answer `{ url }` |
| `POST /api/me/billing/portal` | session user, 503 when not configured, 409 "You have no billing account yet" without a customer | open the Customer Portal, answer `{ url }` |
| `POST /api/me/billing/sync` | session user, body `{ "session_id" }`, prefix `cs_`, owner check (`routes.go:340-390`), 503 when not configured, 502 or 503 on a Stripe failure | sync a Checkout session |

The Checkout success URL is `origin + /settings/billing?session_id={CHECKOUT_SESSION_ID}` (`routes.go:291`). The cancel URL is `/pricing`. The portal returns to `/settings/billing`. M1 changes no kit file.

#### 11.4.2 Files

All paths are in `internal/templates/packs/billing/`.

| Rendered path | Source | Class | File and condition |
|---|---|---|---|
| `web/src/lib/server/billing.ts` | existing | managed | `pack.toml`, add `frontend_mode != 'embed'` |
| `web/src/lib/server/billing.test.ts` | existing | managed | `pack.toml`, add `frontend_mode != 'embed'` |
| `web/src/routes/pricing/+page.server.ts` | existing | scaffold | `pack.toml`, add `frontend_mode != 'embed'` |
| `web/src/routes/pricing/+page.svelte` | existing | scaffold | `pack.toml`, add `frontend_mode != 'embed'` |
| `web/src/routes/settings/billing/+page.server.ts` | existing | scaffold | `pack.toml`, add `frontend_mode != 'embed'` |
| `web/src/routes/settings/billing/+page.svelte` | existing | scaffold | `pack.toml`, add `frontend_mode != 'embed'` |
| `web/src/lib/billing.ts` | `embed/lib/billing.ts` | managed | `pack.d/embed.toml`, `frontend_mode == 'embed'` |
| `web/src/lib/billing.test.ts` | `embed/lib/billing.test.ts` | managed | `pack.d/embed.toml`, embed |
| `web/src/routes/pricing/+page.ts` | `embed/routes/pricing/+page.ts` | scaffold | `pack.d/embed.toml`, embed |
| `[[ "web/src/routes/pricing/+page.svelte" ]]` | `embed/routes/pricing/+page.svelte` | scaffold | `pack.d/embed.toml`, embed |
| `web/src/routes/settings/billing/+page.ts` | `embed/routes/settings/billing/+page.ts` | scaffold | `pack.d/embed.toml`, embed |
| `[[ "web/src/routes/settings/billing/+page.svelte" ]]` | `embed/routes/settings/billing/+page.svelte` | scaffold | `pack.d/embed.toml`, embed |

`billing.gen.ts` keeps one shared entry. The marker file for the guard is `embed/routes/settings/billing/+page.ts`.

#### 11.4.3 The `lib` file `web/src/lib/billing.ts`

Copy the types of `files/web/src/lib/server/billing.ts` (read it first): `BillingSummary`, `BillingPrice`, `BillingPlan`, `BillingErrors`, and `BillingResult<T>`. The call helper has the same changes as in section 11.3.3. Exports (the function names equal the node names, plus three):

- `BILLING_DEP = 'app:billing'`.
- `getBilling(fetch)`: `GET /api/me/billing`.
- `listPlans(fetch)`: `GET /api/billing/plans`, answer `{ plans }`.
- `checkout(fetch, price: string)`: `POST /api/me/billing/checkout`. The body is exactly `{ "price": price }`, where `price` is the `lookup_key` of a plan price. It is never a plan name.
- `portal(fetch)`: `POST /api/me/billing/portal` with no body.
- `syncBilling(fetch, sessionID)`: `POST /api/me/billing/sync` with body `{ "session_id": sessionID }`.
- `loadBilling(fetch)`: for the root load. It never throws. On a failure (any status, or a transport failure) it calls `console.warn('billing: the account cannot be read')` with no other argument, and returns `null`. This is the only `console` call of the pack. The render test allows exactly this text.
- `redirectTo(url: string): boolean`: it parses the URL with `new URL(url)`. It accepts only the schemes `https:` and `http:`, calls `window.location.assign(parsed.href)`, and returns `true`. A bad URL or another scheme returns `false` and throws nothing. The helper exists so that page tests can replace it.
- `hasFeature` is not new. `billing.gen.ts` already exports it. The root `billing` value has the same type as the node `data.billing`.

#### 11.4.4 Pages and rulings

Stripe redirects. The pages start Checkout and the Customer Portal with a button that calls `checkout` or `portal`, then `redirectTo(result.data.url)`. When `redirectTo` returns `false`, the page shows "The payment page address is not valid." with `role="alert"`. The pages never submit a native `<form>` to a Stripe address. The kit CSP (`kit/app/spa_index.go:107-113`) sets `form-action 'self'` and `connect-src 'self'`. A same-origin `fetch` and a `window.location.assign` to Stripe are not blocked by this CSP. A form post to Stripe would be blocked. No kit change is needed. A button with `onclick` has `type="button"`. A button that started a redirect stays disabled (`submitting`), and a `<svelte:window onpageshow>` handler sets `submitting = false` when `event.persisted` is true (the Back button from Stripe), as the node pages do.

Page `/pricing`. The `load` is public. It calls `listPlans` and returns `{ plans }`. A failed read throws `error(status, text)`. The page ports the node page: for each price of each plan it shows the product name, the amount, and the metered note. The button rules, for each entry of `plan.prices`:

1. A metered price when the plan also has a licensed (not metered) price: the note "This charge is included when you subscribe to the plan." and no button.
2. Otherwise, when `data.user` is set (the root layout data): the button "Subscribe to {plan.name}". Its click handler calls `checkout(fetch, price.lookup_key)`, then `redirectTo`.
3. Otherwise: the link "Sign in to subscribe" to `/login?redirectTo=%2Fpricing`.

A plan with no prices shows "No paid price is available for this plan." A signed-in user also sees the link "Manage billing" to `/settings/billing` at the bottom. A checkout failure shows the problem text, and a field error for `price` shows with `role="alert"`.

Page `/settings/billing`. The `load` guards with `requireUser`, calls `getBilling`, and returns `{ billing }`. It calls `depends(BILLING_DEP)`. The page ports the node page: the plan, the status badge, the period end ("The current period ends on YYYY-MM-DD (UTC)."), the cancel notice, the features, the "Upgrade" link to `/pricing`, and the "Manage billing" button only when `billing.has_customer` is true. A portal failure shows the problem text with `role="alert"`.

Sync ruling. The `?session_id` sync runs in the component, not in the universal `load`, because a `load` can run again and the sync is a write. A module-level `Set<string>` named `processed` holds the ids that were posted. The component follows these steps.

1. An `$effect` reads `page.url.searchParams.get('session_id')` and runs the sync body inside `untrack`. A missing parameter does nothing.
2. If the value is empty, the component removes the parameter (step 5) and sends no request.
3. If `processed` holds the value, the component does nothing. This stops a second POST on a rerender.
4. The component adds the id to `processed`, sets `syncing`, and calls `syncBilling(fetch, id)`. If `session.generation` changed meanwhile, the component drops the result.
5. On success, the component calls `invalidate(BILLING_DEP)` (the billing page and the root `billing` update), then removes the parameter. On a 4xx answer (a forged or foreign id, status 404 or 400), the component shows the text of the answer with `role="alert"` and removes the parameter. The id stays in `processed`.
6. On a 5xx answer or a transport failure (status 502 or 503 or more), the component keeps the URL with the parameter. It shows the text of the answer with `role="alert"` and a "Try again" button. A click on "Try again" removes the id from `processed` and runs the sync body again. A reload of the kept URL starts a new module and posts once more.
7. Removing the parameter uses `goto(url, { replace: true, shallow: true, state: page.state })` from `$app/navigation`, where `url` is a copy of `page.url` without `session_id`. This is the pattern of the node pages for their query flags. The page never calls `history.replaceState` (SvelteKit 3 warns in development, and `page.url` would keep the parameter). The reset-token precedent runs before the router starts and does not apply here.

The sync endpoint checks the id prefix and the owner (section 11.4.1). A signed-out return from Stripe (the session expired) goes through the `requireUser` guard to `/login?redirectTo=...`. The `redirectTo` keeps the `session_id` query, so the sync runs after sign-in.

#### 11.4.5 Origin and dev assumptions

- The Stripe success URL is built on the Go side from `PUBLIC_ORIGIN`. In deploy, `PUBLIC_ORIGIN` is the public address, so the return lands on the one Go binary.
- In dev, `PUBLIC_ORIGIN` defaults to `http://localhost:5173` (`web/embed/vite.config.js.tmpl`). Vite proxies `/api` to the Go API, and the SPA runs at port 5173. The return from Stripe and the webhook forward work through the proxy.
- Webhooks reach the Go API directly at `/api/billing/webhook`. The embed shell does not touch them.

#### 11.4.6 Edge cases

- A billing module that is on, with no Stripe key: `GET /api/billing/plans` answers 503 "Billing is not configured on this server. Try: ...". `/pricing` shows this text on the error page. `/settings/billing` shows the default plan, because `GET /api/me/billing` has no Stripe check. A click on "Manage billing" cannot happen (no customer). The root load gives the default entitlement, so `billing` is not `null` in this case.
- A user with no subscription: `/settings/billing` shows the free plan, the "Upgrade" link, and no "Manage billing" button.
- A repeat `?session_id` in the same page life: the `processed` set stops a second POST.

### 11.5 Module `audit` (generators)

The audit pack has no browser file. The pack's `history-list.svelte` is shared. The work is in the generators of `internal/gen/resource`. The audit pack `requires = ["auth"]`, so an audited resource always has the auth pack.

#### 11.5.1 Go-side checks (proof)

The generated Go handler `internal/gen/resource/history.go:114-160` answers 401 without a user, 403 for the wrong role, and filters the list by `owner_id` for an owned resource. A second user who asks for the history of a record of the first user gets 200 with an empty list, not a 404. It sets `no-store` in the response helper. So the history page in embed mode needs no server header or server check.

#### 11.5.2 Rendered files

`planHistoryPages` (`internal/gen/resource/history_pages.go`) writes, for an embed lock:

| Rendered path | Class | Content |
|---|---|---|
| `web/src/routes/<res>/[id]/history/+page.ts` | scaffold | the browser load |
| `web/src/routes/<res>/[id]/history/+page.svelte` | scaffold | the same source as node mode (`historySvelte`, unchanged) |

For a node lock it writes the same files as today (`+page.server.ts` and `+page.svelte`). The `+page.ts` source (a Go string `historyEmbedTS`, delimiters `[[ ]]`) is exactly this, with the node texts word for word. The history load always guards, as the node load does. It has no `.Auth` branch, because the audit pack requires auth.

```ts
import { error } from '@sveltejs/kit';
import { api } from '#lib/api/client.js';
[[ if .Roles -]]
import { requireRole } from '#lib/auth.js';
[[ else -]]
import { requireUser } from '#lib/auth.js';
[[ end -]]
import { observedFetch } from '#lib/session-watch.js';
import { RESOURCE_DEP, unreachable } from '../../form';
import type { PageLoad } from './$types';

export const load: PageLoad = async ({ fetch, parent, url, params, depends }) => {
	depends(RESOURCE_DEP);
	const { user } = await parent();
[[- if .Roles ]]
	requireRole(user, url, [[ .RoleLiterals ]]);
[[- else ]]
	requireUser(user, url);
[[- end ]]
	const id = Number(params.id);
	if (!Number.isSafeInteger(id) || id < 1) error(400, 'Invalid record ID. Try: use a positive whole number.');
	const cursor = url.searchParams.get('before_id');
	const before = cursor === null ? undefined : Number(cursor);
	if (before !== undefined && (!Number.isSafeInteger(before) || before < 1)) {
		error(422, 'Invalid history cursor. Try: open the newest events.');
	}
	const { data, response } = await api
		.GET('[[ .APIPath ]]/{id}/history', {
			fetch: observedFetch(fetch),
			params: { path: { id }, query: { limit: 50, before_id: before } }
		})
		.catch((err: unknown): never => {
			console.error('[[ .Feed ]]: the history read failed:', err);
			error(503, unreachable);
		});
	if (!data) error(response.status, 'Cannot read history. Try: retry the request.');
	const events = data.items;
	return { id, events, nextBeforeID: events.length === 50 ? events[events.length - 1].id : null };
};
```

The data shape `{ id, events, nextBeforeID }` is the shape that the shared `+page.svelte` reads (`data.id`, `data.events`, `data.nextBeforeID`). The `Older events` link works through `?before_id=`. (The generated resource loads use `console.error` for a transport failure, as `embedItemTS` does. Rule 8 of section 11.2 covers the pack `lib` files and pages, not generator output.)

The embed item page (`embedItemSvelte` in `pages_embed_svelte.go`) gets the `[[- if .Audit ]]` block with the "History" button inside the `actions` snippet, before the Edit button, as `pages_svelte.go:347` has for node. The link target is `[[ .Route ]]/{item.id}/history`. With `Audit` off, the output stays byte-identical.

#### 11.5.3 Code changes

- `history_pages.go`: remove `errEmbedHistory` use and the embed branch that returns it. `planHistoryPages` selects the file pair from the lock.
- `pages.go` (`planPages`): remove the embed-only block that calls `planHistoryPages` to get the error (lines near 142-149). The call near line 167 stays and runs for both families when `spec.Audit.On`.
- `pageDestroyPaths` (`pages.go`): add `pagesDir(name) + "/[id]/history/+page.ts"`, so `destroy` removes the embed history load.
- `audit.go`: delete `errEmbedHistory` (line 111), `checkEmbedAudit` (lines 113-127), and its two calls (lines 59 and 248), and the `newapp` import. `spinup g audit` and `g resource --audit` do not refuse embed. When the audit pack is not in the lock, the existing error "cannot audit the resource because the audit module is missing" (resource) or "cannot audit the table because the audit module is missing" (table) with its `Try: spinup module add audit` line applies in both modes.
- `newapp.EmbedModuleError("audit")` has no caller after this change. The function goes in M1.6.

#### 11.5.4 Edge cases

- A resource with `--history-role` or `--role`: the load uses `requireRole` with `RoleLiterals`. Otherwise it uses `requireUser`.
- A `--live` resource with `--audit`: the history load has no live patch. The item page keeps its own live handling.
- `spinup destroy resource` removes the history files of either family.
- A second user who opens the history of a record of the first user sees the page with the text "No history yet." (the API answers an empty list).

### 11.6 Module `mcp`

The `mcp` module needs no web page. These facts hold in embed mode today.

- `POST /api/mcp` is a route of the Go mux. `app.WithSPA` reserves the prefix `api` (`kit/app/spa.go:60-65`), so the SPA catch-all never answers it.
- The metadata handler for `/.well-known/oauth-protected-resource/api/mcp` is registered on the mux (`kit/x/mcp/server.go:16-20`) with an exact pattern. An exact pattern beats the `/` catch-all of `WithSPA`, so the SPA does not answer it.
- The `WWW-Authenticate` header of a 401 names the metadata URL (`kit/x/mcp/checks.go:28-72`). The Origin check compares with `PUBLIC_ORIGIN`.
- The module requires `apikeys`, which requires `auth`. So with `mcp`, the apikeys pages (section 11.3) are the only browser surface. The "Connect an AI client" card is in the embed `+page.svelte.tmpl` of apikeys.
- The only web file of the `mcp` pack is `web/src/routes/.well-known/oauth-protected-resource/[...path]/+server.ts`. It is `frontend_mode != 'embed'` already and stays so.

What M1 changes for `mcp`:

1. Caddy flush rule (unit M1.4). In `internal/templates/packs/deploy/files/deploy/Caddyfile.tmpl`, the node `$web` branch has the `/api/mcp` rule. Add the same block to the embed branch (the `[[- else ]]` branch), only when the app is in embed mode and has `mcp`, before the catch-all and before the `/api/live/*` block (the order of the `$web` branch). Use the one-line import form that the live block uses:

```
	handle /api/mcp {
		import upstream.caddy api 8080 { flush_interval -1 }
	}
```

   The tool answers of the stateless server are short JSON, so the rule is a safety measure that keeps the same behavior as node mode.
2. Dev proxy (unit M1.3). `web/embed/vite.config.js` proxies only `/api`. For an app with `mcp`, the dev server also proxies `/.well-known` to `apiURL` with `xfwd: true`, so that an MCP client in dev reads the metadata from the Vite origin. The proxy is conditional (section 11.7.3), so the golden trees `web-embed` and `web-embed-auth` keep their bytes.
3. Docs (unit M1.4). `docs/build/mcp.md` gets a short embed section. The table row of line 58 stays as it is (it describes a node-only file).

### 11.7 The embed shell

All edits are in `internal/templates/packs/web/` and are conditional on a module that the existing embed goldens do not hold.

#### 11.7.1 `embed/layout.ts.tmpl`

With auth and `[[ if has "billing" .modules ]]`, the load adds the billing read after `readSession`:

```ts
import { BILLING_DEP, loadBilling } from '#lib/billing.js';
...
depends(SESSION_DEP, FLAGS_DEP, BILLING_DEP);
try {
	const base = await readSession(fetch);
	return { ...base, billing: base.user ? await loadBilling(fetch) : null, sessionError: null };
} catch (err) {
	...
	return { ...session.data, billing: null, sessionError: message };
}
```

`loadBilling` never throws, so a billing failure never sets `sessionError`. A render with no `billing` module keeps the current bytes. The node layout gives `data.billing` the same shape (`getBilling` or `null`). The documented use `hasFeature(data.billing, ...)` of `docs/build/billing.md` works in both modes. The billing page invalidates `BILLING_DEP` after a sync so that the root value updates.

#### 11.7.2 `embed/layout.svelte.tmpl`

The user menu builds `menuLinks` when `apikeys` or `billing` is on. Otherwise the file keeps its bytes (the `flags` branch stays as it is). The order matches node mode, where `user-menu.svelte.tmpl` renders the `links` and then the `Billing` item (lines 52-67):

1. `API keys` at `/settings/api-keys` (apikeys, all users).
2. `Feature flags` at `/admin/flags` (flags, only for `adminRole` of `#lib/flags.gen.js`).
3. `API plans` at `/admin/apikeys` (apikeys, only for `adminRole` of `#lib/apikeys.gen.js`, imported with the alias name `apikeysAdminRole`).
4. `Billing` at `/settings/billing` (billing, all users).

The embed `user-menu.svelte` takes a `links` prop and needs no change. The embed layout adds `Billing` as the last link, because the embed menu has no module branch. The sidebar and top bar read `nav.gen.ts`, which the generators own. No `Pricing` entry exists in the nav of either mode. The module advice tells the owner to link `/pricing` by hand (section 11.9.3).

#### 11.7.3 `embed/vite.config.js` becomes `embed/vite.config.js.tmpl`

The unit renames the source to `embed/vite.config.js.tmpl` (`git mv`) and edits the entry in `internal/templates/packs/web/pack.d/embed.toml` (the `source` value only). The file has no `[[` text today, so the rename changes no byte of the output. The `server.proxy` block becomes:

```js
		server: {
			proxy: {
				'/api': { target: apiURL, xfwd: true }[[- if has "mcp" .modules ]],
				'/.well-known': { target: apiURL, xfwd: true }[[- end ]]
			}
		}
```

A render with no `mcp` is byte-identical to today (the goldens `web-embed` and `web-embed-auth` prove it). A render with `mcp` holds the second proxy line.

### 11.8 Caddy and WithSPA: no other change

- `kit/app/spa.go` needs no change (sections 11.6 and 11.3.4).
- The `deploy` pack change is only the Caddy block of section 11.6. `internal/templates/embed_caddy_test.go` gets the cases of unit M1.4: an embed render with `mcp` holds the block before the live block and before the catch-all, an embed render without `mcp` holds no `/api/mcp` text, and the node `$web` rule is unchanged.

### 11.9 Refusals and the old-template guard

#### 11.9.1 What goes away

- `internal/gen/newapp/embed.go`: the whole file goes. It holds only `embedRefusals`, `EmbedModuleError`, and `CheckEmbedModules`. The "live needs auth" error does not live there. It comes from pack selection (`pack "live" requires missing pack "auth"`), and it stays.
- `internal/gen/newapp/newapp.go`: the two call sites (the block near line 148-156 that checks the requested modules, and the call near line 166 that checks the resolved names) go. The `api-only` refusal of embed mode (`cannot embed a frontend with --api-only`) stays.
- `internal/modules/select.go`: the two calls to `newapp.CheckEmbedModules` (lines 65 and 75) go. `hasEmbedAuth` and the auth-only check become the generic guard of section 11.9.2. The import of `newapp` goes if no other use is left (`SelectOptions.Prompter` still uses `newapp.Prompter`, so the import may stay).
- `internal/gen/resource/audit.go` and `history_pages.go`: done in M1.5 (section 11.5).

#### 11.9.2 The generic guard

`module add` in embed mode must not render a node page into an embed app from an old locked template. The old guard checks the marker file of the auth pack. M1 generalizes it with a table of marker sources in `internal/modules/select.go`:

| Module | Marker (source path in the locked pack) |
|---|---|
| `auth` | `embed/routes/login/+page.ts` (the existing check) |
| `apikeys` | `embed/routes/settings/api-keys/+page.ts` |
| `billing` | `embed/routes/settings/billing/+page.ts` |

`audit` has no marker: its generator is in the CLI. `mcp` is guarded through `apikeys`, which it requires, and `deploy` ships in the same template version as `apikeys`.

The guard runs inside `add(name)` for each requested module and for each module that selection adds through `requires`. It runs only when the locked `frontend_mode` is `embed` and the lock does not hold the pack yet (`!slices.Contains(o.Lock.Packs, name)`). A pack passes when one of its `Files` has `Source` equal to the marker. Error text (one format for all three modules, and for `auth` it equals today's text word for word):

```
cannot add <name> in embed mode: the locked templates lack the browser <name> pages
Try: run spinup upgrade, then repeat the module addition
```

A pack that the locked archive lacks does not fail the guard: the existing "unknown module" error applies.

#### 11.9.3 Module advice

`internal/modules/billing.go` gets `BillingNextStepsFor(frontendMode any) string`, in the pattern of `FlagsNextStepsFor`. For any mode other than `"embed"` it returns exactly the bytes of `BillingNextSteps()`. For `"embed"` it returns the same text with two lines replaced:

- `Next: link the user menu to /settings/billing and the public navigation to /pricing.` becomes `Next: link the public navigation to /pricing. The user menu of the root layout has the Billing link.`
- `Next: load GET /api/me/billing in the root layout for signed-in users.` becomes `Next: in web/src/routes/+layout.ts, check that the load calls loadBilling from #lib/billing.js for a signed-in user and returns it as billing.`

`APIKeysNextSteps()` has no node-only text (its user menu lines are valid for both modes), so it stays. `internal/upgrade/module.go` (the `billing` call site near line 142) calls `BillingNextStepsFor(mode)`.

#### 11.9.4 Tests to invert or rename

- `internal/gen/newapp/newapp_test.go`: `TestEmbedModules` (line 539). The rows `apikeys`, `billing`, `audit`, and `mcp before apikeys` become success rows with the files `web/src/routes/settings/api-keys/+page.ts`, `web/src/routes/pricing/+page.ts`, `web/src/routes/settings/billing/+page.ts`, and `api/internal/mcp`-side files that the plan holds (the unit reads the plan). The row `live alone` stays. `TestCheckEmbedModules` (line 587) goes with its function.
- `internal/modules/select_test.go`: the rows at lines 94-99 become success rows (the names `embed apikeys allowed`, `embed billing allowed`, `embed audit allowed`, `embed mcp adds apikeys`). `TestSelectEmbedOldArchive` (line 190) gets the packs `apikeys` and `billing` in the `old` and `current` fixtures, and rows for `apikeys`, `billing`, and `mcp` (transitive through `apikeys`) with both archives.
- `internal/gen/resource/audit_test.go:198` (`TestAuditEmbed`) and `internal/gen/audit/audit_test.go:227` (`TestAuditEmbed`): the refusal tests become success tests. The row "missing module" and "missing module api-only" expect the existing missing-module error with its `Try: spinup module add audit` line (resource text for `g resource`, table text for `g audit`). The row "legacy lock with pages" expects the plan to hold the embed history files and no `+page.server.ts`. The row "legacy lock api-only" expects the history handler and no history page.
- `testdata/script/embed_auth_modules.txtar`, `testdata/script/module_add.txtar` (lines 74-82), `testdata/script/embed.txtar` (lines 40-43): the refusal checks become success checks (section 11.11).

#### 11.9.5 Docs to fix

`docs/embed.md` (lines 33, 37, 72-84), `docs/commands/module.md` (84-87), `docs/build/flags.md:422`, `docs/build/mcp.md`, `docs/build/api-keys.md`, `docs/build/billing.md`, `docs/audit.md`, `docs/commands/generate-audit.md`, and the `CHANGELOG.md` line 57 under Unreleased "Added" that names the four refusals. Each page that states a refusal states instead that embed mode supports the module. The `CHANGELOG.md` entry says: "Embed mode now supports the modules apikeys, billing, audit, and mcp. The four refusals are gone."

### 11.10 The generated apps and tests: template tests

Each feature unit adds its own render test in a new `_test.go` file of `internal/templates` (the file name is in the unit). A render test uses `testutil.RenderPack` with the pack list and `embedAuthAnswers(...)` from `golden_web_embed_auth_test.go`. These assertions are the minimum.

- apikeys: an embed render holds the `+page.ts`, the `+page.svelte`, the `lib/apikeys.ts`, and the admin pair. It holds none of `+page.server.ts` and `lib/server/apikeys.ts`. The page and `lib` sources contain no `localStorage`, no `sessionStorage`, no `console.`, no `__PUBLIC_ORIGIN__`, and no `{@html`. The settings page holds `onDestroy` and `pagehide`. A render with `mcp` holds the text "Connect an AI client". A render without `mcp` does not.
- billing: an embed render holds the six embed files. It holds no `lib/server/billing.ts`. The pages hold no `<form` and no `history.replaceState`. The billing page holds `goto(` and `processed`. The lib holds `window.location.assign` and exactly one `console.warn('billing: the account cannot be read')`.
- shell: a render with `apikeys` and `billing` holds the link labels `API keys`, `API plans`, and `Billing` in this order in `+layout.svelte`. A render of the existing `web-embed-auth` pack list is byte-identical to the golden files. A render with no billing holds no `loadBilling`. A render with `mcp` holds the `/.well-known` proxy. A render without `mcp` holds none.
- caddy: section 11.8.
- audit: unit tests of `internal/gen/resource` render the embed history family for a plain resource and a role resource. They assert the paths, the guard text, the `observedFetch` text, the `before_id` text, the 503 text, and `nextBeforeID`.
- A node render of each pack that changes is byte-identical to the render before the change. The unit proves it with the existing golden tests (`make golden PACK=apikeys`, `billing`, `mcp`, `audit`, `deploy`, `web`).
- Static web check (unit M1.0): `TestEmbedWebCheck` renders an embed app, installs offline, and runs `pnpm run check` and `pnpm run test`. A pack unit runs it with its own module list.

### 11.11 Testscripts

`make script RUN=<name>` runs these. A testscript that needs Postgres or a socket has a dagger mark and a static part.

- `embed_auth_modules.txtar`: the file name stays. It creates an embed app with `--modules ci,auth,jobs,apikeys,billing,audit,mcp` and asserts the exit code 0, the embed files of sections 11.3.2 and 11.4.2, and the absence of the node files. It asserts `spinup g resource ... --audit` writes `[id]/history/+page.ts` and no `+page.server.ts`, and `spinup g audit` of an existing resource writes the same. It asserts `spinup destroy resource` removes the history load. The refusal blocks (lines 9-50 and 80-91) are replaced.
- `module_add.txtar` lines 74-82: the refusal of `module add apikeys` in embed mode becomes a success check. A second case uses a stale archive and asserts the guard text of section 11.9.2 and the `Try:` line.
- `embed.txtar` lines 40-43: the refusal check for `apikeys` becomes a success check. (The file holds no `live` failure. Do not add one.)
- Between the merge of M1.5 and the merge of M1.7, these three scripts are expected to fail. The main loop does not run `make script` before M1.7 merges.

Stale archive recipe (M1.7). The old archive is the current packs with the embed fragment of the pack removed: `mkversion 0.0.1 stale` with an overlay `-- stale/DELETE --` that lists `packs/apikeys/pack.d/embed.toml` (and `packs/billing/pack.d/embed.toml` for the billing case), as `embed_auth_modules.txtar` does for `packs/auth/pack.d/embed.toml`. The lock of the app is then rewritten to `0.0.1` as `stale-lock.sh` does there.

### 11.12 Goldens (built by the main loop)

Units never edit `testdata/golden/**`. The main loop adds these trees with `SPINUP_GOLDEN_UPDATE=1`. The unit that creates the test file names it and its pack list. The new test skips when its tree is absent (rule 17 of section 11.2).

| Tree | Test | Pack list | Files |
|---|---|---|---|
| `web-embed-modules` (new) | `TestGoldenWebEmbedModules` in `internal/templates/golden_web_embed_modules_test.go` (M1.3) | `base, api, web, ci, auth, flags, live, jobs, apikeys, billing, audit, mcp, deploy` | `AGENTS.md`, `web/vite.config.js`, `web/src/routes/+layout.ts`, `web/src/routes/+layout.svelte`, `web/src/lib/apikeys.ts`, `web/src/lib/billing.ts`, `web/src/routes/settings/api-keys/+page.ts`, `web/src/routes/settings/api-keys/+page.svelte`, `web/src/routes/admin/apikeys/+page.ts`, `web/src/routes/admin/apikeys/+page.svelte`, `web/src/routes/pricing/+page.ts`, `web/src/routes/pricing/+page.svelte`, `web/src/routes/settings/billing/+page.ts`, `web/src/routes/settings/billing/+page.svelte`, `deploy/Caddyfile` |
| `gen-audit-embed` (new) | `TestGoldenGenAuditEmbed` in `internal/gen/audit/golden_embed_test.go` (M1.5) | an embed lock with the packs `base, api, web, auth, audit`, `spinup g audit` of an existing resource | the plan files |
| `gen-resource-audit-embed` (new) | `TestGoldenGenResourceAuditEmbed` in `internal/gen/resource/history_embed_test.go` (M1.5) | an embed lock, a resource with `--audit` | the plan files |

These trees must not change: `web-embed-auth`, `web-embed`, `web`, `web-variants`, `apikeys`, `billing`, `mcp`, `audit`, `deploy`, `live`, `gen-audit`, `gen-resource-audit`, and the other `gen-*` trees. If one changes, the unit has broken the node bytes rule and must fix the template.

### 11.13 End-to-end tests and the app gate

#### 11.13.1 Fixture

Node e2e is untouched. The main embed fixture (`ci,auth,flags,live,mail`) stays. A new embed fixture runs the module specs. `testdata/e2e/web/run.sh` gets `E2E_FIXTURE=modules` (valid only with `E2E_FRONTEND_MODE=embed`). The fixture differs from the main embed fixture in these ways, and in no other:

- Modules: `--modules ci,auth,jobs,apikeys,billing,audit,mcp --frontend-mode embed`.
- The `todo` resource gets `--audit` and no `--live`.
- No `flags` block: no `[flags.beta_banner]` table, no `spinup g flags`, no `flag-probe` page.
- No `mail`: no SMTP port, no `SMTP_URL`, and `E2E_SMTP_PORT` stays empty.
- The admin role comes from `web/src/lib/apikeys.gen.ts` (the same `sed` pattern, on that file). An empty role fails with a `Try:` line. The `user create` command stays.
- The budget file is `perf/budgets-embed-modules.json`.
- `E2E_FIXTURE` is exported to Playwright. The Playwright config picks `tests/modules` only for this fixture (unit M1.8).

The check of `E2E_FIXTURE` runs right after the `E2E_FRONTEND_MODE` check, before the `DATABASE_URL` check. A value other than empty or `modules`, or `modules` with node mode, fails with what failed and a `Try:` line.

#### 11.13.2 Specs and assertions

The specs live in `testdata/e2e/web/tests/modules/`. They import the helpers by `../helpers` (`register`, `signIn`, `adminEmail`, `uniqueEmail`, `watchCSP`, `createTodo`, `password`, `apiURL`, `baseURL`). They do not edit `helpers.ts`.

`apikeys.spec.ts`:

1. A signed-out visit to `/settings/api-keys` redirects to `/login?redirectTo=%2Fsettings%2Fapi-keys`.
2. A signed-in user creates a read key. The token card (`data-testid="new-key-token"`) shows a token that starts with `gate` (the `prefix` of the fixture declaration), has no whitespace, and has at least 20 characters. The spec assumes no other format. The page URL has no token. `localStorage` and `sessionStorage` hold no token (the spec reads both and asserts the token text is absent). After a reload the token card is gone. The key list shows the new key row and "1 of N keys".
3. The created token works: `request.get('/api/session', { headers: { Authorization: 'Bearer <token>' } })` answers 200 with the user email. (No `/api/me` route exists.)
4. The token card clears on navigation: go to `/` with a client navigation and back, the card is gone.
5. An empty expiry creates a key (no 400). A value of `30` creates a key with an expiry date. A value of `abc` shows 'Use a whole number from 1 to 365.' at the input and sends no request.
6. Revoke: the dialog opens, confirm, the row goes, the toast "Key revoked." shows. A call to `/api/session` with the revoked token answers 401.
7. A non-admin visit to `/admin/apikeys` shows the 403 error page. The admin (`adminEmail`) visit shows the page. The admin sets a plan for a user (toast "Plan saved."). The list shows the plan.

`billing.spec.ts` (Stripe is mocked with `page.route`; the Stripe fake flow stays in the app gate):

1. `/pricing` signed out, with `GET /api/billing/plans` mocked (one plan with one licensed price, lookup key `pro_monthly`), shows the plan and the "Sign in to subscribe" link.
2. Signed in, click "Subscribe to pro". The spec asserts that the request `POST /api/me/billing/checkout` has the body `{"price":"pro_monthly"}` and mocks the answer with `{ "url": "https://checkout.stripe.test/c/pay" }`. The spec intercepts the navigation to that URL with `page.route` and asserts it happens.
3. `/settings/billing?session_id=cs_test_1` with a mocked `POST /api/me/billing/sync` answering 200 with a billing summary: the spec counts one POST, asserts the URL becomes `/settings/billing` after it, and asserts a reload of the clean URL sends no second POST.
4. The same page with `session_id=` (empty) sends no POST and strips the parameter.
5. The mocked sync answers 503 the first time: the URL keeps `session_id`, the error text shows with "Try again". A click on "Try again" posts again (now 200), and the URL becomes clean. A second run: the first sync answers 503, a reload of the kept URL posts once more.
6. With no Stripe key, `/pricing` (no mock) shows the text "Billing is not configured". `/settings/billing` shows the plan name `free` and no "Manage billing" button.
7. With a mocked `GET /api/me/billing` that has `has_customer: true`, the "Manage billing" button calls the mocked portal route and navigates to the mocked URL.

`audit.spec.ts`:

1. Create a record, edit it, open the item page, click "History". The page lists the events with the actor email and the two actions.
2. A second user opens the history URL of the first user's record. The page shows "No history yet." and no event of the first user. (The API answers 200 with an empty list.)
3. The History link is on the item page.

`mcp.spec.ts` (API-level, no page):

1. `GET /.well-known/oauth-protected-resource/api/mcp` answers 200 with the `application/json` content type and a body with the key `resource`. It is not `index.html`.
2. `POST /api/mcp` with no key answers 401 and a `WWW-Authenticate` header that names the metadata URL.
3. `POST /api/mcp` with a key from the apikeys API and the JSON-RPC body `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}` answers 200. The headers are `Content-Type: application/json`, `Accept: application/json, text/event-stream`, `MCP-Protocol-Version: 2025-11-25`, and `Authorization: Bearer <key>`. The spec sends no `Origin`.

`shell.spec.ts` (in `tests/modules/`): the user menu shows `API keys` and `Billing` for a normal user and no `API plans`. It shows `API plans` for the admin, in the order `API keys`, `API plans`, `Billing`. Each link opens the right page (a heading `API keys`, `API plans` page, or `Billing`). `watchCSP` records no violation on any of the pages. The XSS case: a key named `<img src=x onerror="window.__xss=1">` shows as text in the key list, `img[src="x"]` has count 0, `window.__xss` is undefined, and no dialog opens.

#### 11.13.3 Bundle budget

Today `perf/budgets-embed.json` holds 707,000 bytes raw and 198,000 bytes Brotli. The measured size is 672,925 raw and 188,370 Brotli. The headroom is about 34,000 raw and 9,600 Brotli. The estimate for the four modules is +30 to +45 KB raw and +9 to +14 KB Brotli. The Brotli figure can pass the budget. So the modules use their own fixture and budget file `perf/budgets-embed-modules.json`. The unit creates it with the starting limits 760,000 raw and 215,000 Brotli. The main loop sets the final limits from the measurement: measured value plus 5 percent, rounded up to 1,000. The main fixture budget does not change.

#### 11.13.4 App gate

A new script `testdata/script/app_gate_embed_modules.txtar` (the node gates are not edited) runs only with `SPINUP_APP_GATE=1`. Every part needs Docker, Postgres, pnpm, and the network or the offline store. The script starts with the guards of `app_gate_billing.txtar` (`DATABASE_URL`, `curl`, `psql`, `pnpm`, `node`). The lane can prove only that the file is found and that it skips. The main loop runs it. Steps:

1. `spinup new gateembed --frontend-mode embed --modules ci,auth,jobs,apikeys,billing,audit,mcp,deploy --module example.com/gateembed --no-git --non-interactive` with `SPINUP_KIT_REPLACE`. Assert the embed files exist and the node files do not. Assert that `deploy/Caddyfile` holds `handle /api/mcp {` and `flush_interval -1`. Assert that no `[[ .` text stays in the tree.
2. Declare the roles, the apikeys plans, and the billing plans as `app_gate_billing.txtar` does, then `spinup g roles`, `g apikeys`, `g billing`, and `g resource note body:text --audit`.
3. In `web/`: `pnpm install --frozen-lockfile --offline`, `pnpm run check` (assert `0 errors`), `pnpm run test`, `pnpm run build`. Assert `api/internal/webdist/dist/index.html` exists. Then in `api/`: `go build -tags embedweb -o $WORK/gate-api ./cmd/api`. (The embed needs the built `dist`, so this is not an offline-free step.)
4. Start the Stripe fake as `app_gate_billing.txtar` does, migrate, create a user through `POST /api/auth/register`, start `gate-api`. `curl` checks: `GET /settings/api-keys`, `/pricing`, `/settings/billing`, and `/admin/apikeys` answer 200 with `text/html` (the SPA shell). `GET /.well-known/oauth-protected-resource/api/mcp` answers JSON with `resource`. `GET /api/me/keys` without a session answers 401.
5. Billing flow with the fake: `POST /api/me/billing/checkout` with `{"price":"pro_monthly"}` answers the fake URL for `cs_test_1`. `stripefake complete cs_test_1`. `POST /api/me/billing/sync` with `{"session_id":"cs_test_1"}` answers 200 with `"plan":"pro"`. `GET /api/me/billing` shows `"plan":"pro"`. The sync route calls `Sync` inline (`routes.go:340-390`), so this step starts no worker.
6. `spinup doctor --quick --json` (exit 0 or 1) shows `apikeys-wired`, `billing-wired`, and `audit-wired` as `ok`.

### 11.14 Docs

- `docs/embed.md`: the module table (apikeys, billing, audit, mcp supported), the removal of the refusal text, a short section for each module with its pages and the token and sync rules in one sentence each. (Unit M1.7.)
- `docs/build/api-keys.md` (M1.1), `docs/build/billing.md` (M1.2), `docs/build/mcp.md` (M1.4), `docs/audit.md` and `docs/commands/generate-audit.md` (M1.5), `docs/commands/module.md`, `docs/build/flags.md`, and `CHANGELOG.md` (M1.7): each states that embed mode works. Each keeps its runnable code blocks (`make doctest`). A new code block must run in the doctest format of ADR 0005.
- Each page follows the writing guide of `docs/` (short sentences, active voice).

### 11.15 Rulings of this section

1. The one-time API key token lives only in component state (section 11.3.4).
2. The billing sync runs in the component, keeps the URL after a 5xx or a transport failure, and strips it with `goto` otherwise (section 11.4.4).
3. Stripe redirects use `window.location.assign`, never a native form post (section 11.4.4).
4. Embed mode reads `billing` in the root load and never throws for it (section 11.7.1).
5. `mcp` has no page. It has a Caddy rule and a conditional dev proxy line (section 11.6).
6. The guard of `module add` uses marker files in the locked archive (section 11.9.2). `audit` has none.
7. The module e2e runs in its own fixture with its own bundle budget (section 11.13).
8. Node mode keeps its bytes in M1. Each change is `when`-gated or a template branch.
9. An embed page ports the node page word for word. Only the data flow differs (section 11.2 rule 14).
10. The embed entries of a pack with node pages live in `pack.d/embed.toml` (section 11.2 rule 2).

### 11.16 What stays out of M1

- The removal of node mode, `frontend_mode = node`, and the web server files (M2 and M3).
- bun everywhere, the removal of pnpm and corepack, and the Playwright runner without Node.
- The node sidecar port to bun and `--lang bun`.
- A codemod for existing apps and the migration of `todo`.
- The `web-bundle` doctor change.
- A browser page for `mcp`, and a client-side MCP console.
- A change to the vendored Scalar bundle, to `kit/` packages, or to any lockfile.
- A change to the shared files of the CLAUDE.md list, except the main loop edits of section 11.17.

### 11.17 Main loop changes (shared files and generated files)

The main loop does these. No unit does them.

1. Refresh `internal/templates/packs.digest` after each merge of M1.1, M1.2, M1.3, and M1.4 (not only at the end), so that the next lane starts with a green `TestPacksDigest`: `SPINUP_GOLDEN_UPDATE=1 go test ./internal/templates -run PacksDigest`. Replace each `REVIEW` with `none` for the packs `apikeys`, `billing`, `deploy`, and `web`. Reason: new files and conditional templates. M1.5 to M1.8 change no pack.
2. After M1.1 to M1.5 have merged (the tree `web-embed-modules` holds the Caddyfile of M1.4), add the goldens of section 11.12 with `SPINUP_GOLDEN_UPDATE=1` for the three new names only, and refresh nothing else. Check that `git status --short testdata/golden` shows only new trees (`web-embed-modules`, `gen-audit-embed`, `gen-resource-audit-embed`).
3. Set the final limits of `perf/budgets-embed-modules.json` (section 11.13.3).
4. Edit `CLAUDE.md`: the stage 4 line that names the refusals. Say that embed mode supports the four modules. Add the pointer to ADR 0039 section 11. (CLAUDE.md is a shared file.)
5. Copy this section into `docs/adr/0039-embed-auth-spa.md` as section 11.
6. No change to `go.mod`, `go.sum`, `go.work`, `stackversions.yaml`, `pack.d/deps.toml`, any lockfile, or `wire_gen.go`. Zod and svelte-sonner are in the web pack already. (`sveltekit-superforms` stays for the resource pages.) The units edit `web/pack.d/embed.toml` (the source of the vite config). That file is not on the shared list.
7. Merge order and gate: M1.0, M1.4, M1.5 (any order), then M1.1 and M1.2, then M1.3 and M1.6, then M1.7, then M1.8. After M1.6 and before M1.7, run the static web check for the full list: `SPINUP_WEB_CHECK=1 SPINUP_WEB_CHECK_MODULES=ci,auth,flags,live,jobs,apikeys,billing,audit,mcp go test -race ./internal/templates -run TestEmbedWebCheck` with the Makefile `PATH`. Then run the milestone gate: `make build lint test golden script doctest`, `make e2e` with `E2E_FRONTEND_MODE=embed E2E_FIXTURE=modules`, the node e2e, the main embed e2e, and `make app-gate`. These need Docker, Postgres, and a browser. The history page type check (needs a generated resource client) runs in the e2e launcher (`pnpm run check`) and in the app gate.

### 11.18 Open decisions

Each has a recommendation. The units follow the recommendation until the owner answers.

1. `Pricing` navigation. No nav entry exists in either mode. Recommendation: keep it as it is (the advice tells the owner to link it). A later change can add a generated nav entry for both modes.
2. The bundle budget limits. Recommendation: the starting numbers of section 11.13.3, then the main loop sets them from the measurement.

### 11.19 Owners of the sections

| Section | Owner unit |
|---|---|
| 11.2 rule 15 and the static check helper | M1.0 |
| 11.3 (apikeys) | M1.1 |
| 11.4 (billing) | M1.2 |
| 11.5 (audit generators) | M1.5 |
| 11.6 item 1 and 3, 11.8 (Caddy, mcp docs) | M1.4 |
| 11.6 item 2, 11.7 (shell, vite config), 11.12 row `web-embed-modules` | M1.3 |
| 11.9.1 to 11.9.4 (refusals, guard, advice) | M1.6 |
| 11.9.5, 11.11 (scripts), 11.14 (embed docs, changelog) | M1.7 |
| 11.13 (fixture, specs, budget, gate script) | M1.8 |
| 11.10 (render tests) | each feature unit, in its own test file |
| 11.15, 11.16, 11.18, 11.20 | reference only, no unit owns them |
| 11.17 | main loop |

### 11.20 Rejected review findings

- "The node layout has no Billing link" (the finding on 11.7.2): wrong. Node mode renders the `Billing` item in `internal/templates/packs/web/files/web/src/lib/components/app/user-menu.svelte.tmpl` (lines 63-66), after the `links`. The embed layout adds it as the last link, so the visible order is the same. The part about the false `Pricing` nav claim and the advice text is accepted (sections 11.7.2 and 11.9.3).
- "Add a Billing link only as a deliberate embed addition": not needed, see above.
- "Option B for the vite proxy (keep it unconditional and refresh two trees)": rejected for option A (a conditional template), because option A keeps every existing golden tree byte-identical and needs no refresh.
- "Move the embed render and svelte-check into one main-loop step": rejected for unit M1.0, which gives each pack lane a runnable offline check. The main loop still runs the full list once (section 11.17 item 7).

## 12. Bun without Node, step 1: the toolchain and the sidecar (M2 contract)

This section is the contract of milestone M2. It follows section 11 (M1). M2 starts after M1 has merged.
Every unit reads sections 12.1, 12.2, and 12.14 first. Then it reads the sections that its row names in section 12.18.

### 12.1 Scope and non-goals

Owner decisions (decisions.md):
- Bun everywhere. Embed is the only mode in the end.
- The Node sidecar becomes a bun sidecar. `--lang node` fails with a Try line that names `--lang bun`.
- Existing apps get a codemod and a manual guide. These belong to M3.
- The project is pre-v1. A hard cut is fine. There is no compat ceremony.

M2 does these things:
1. It makes every `spinup` call of a JavaScript tool run under the bun runtime and never under Node, for an app with `package_manager = bun`.
2. It lets a bun embed app install, check, test, build, and run with no `node`, `npm`, `npx`, `corepack`, or `pnpm` on `PATH`.
3. It replaces the Node sidecar template with a bun sidecar template.
4. It moves the generated app files (`Dockerfile.api`, workflows) of a bun embed app to bun.
5. It adds the test harness that proves "no Node": a `PATH` with bun and no node, and a spy `node` that fails.
6. It moves the CI tooling of this repository to a pinned bun.

The word "bun embed app" means an app with `package_manager = bun` and `frontend_mode = embed`. This is the only app that runs with no Node. A node-mode app with bun still needs Node for the adapter-node server (ruling 12.14.8).

M2 does not do the things of section 12.17.
- In M2, node mode, pnpm, and `frontend_mode = node` still exist.
- Where a golden tree covers a node-mode or pnpm app, the bytes stay the same. Section 12.15 step 7 lists the only exceptions.

### 12.2 The runtime rule

#### 12.2.1 The leak and the rule

Bun runs a package script under the Node that it finds on `PATH`, unless the script says `bun --bun`.
These facts were measured with bun 1.4.2 and a Node 24 on `PATH`:

| Case | Runs under bun? |
|---|---|
| `bun run <script>` where the script calls `vite` | No. It uses Node. |
| `bun --bun run <script>` | Yes. |
| `bunx <pkg>` | No. It uses Node. |
| `bunx --bun <pkg>` | Yes. |
| `BUN_OPTIONS=--bun` and `bun run` or `bunx` | Yes. |
| `BUN_OPTIONS=--bun` and the `prepare` script of `bun install` | No. It uses Node. |
| `bunfig.toml` with `[run] bun = true` and `bun install` or `bunx` | No. |
| A script that says `bun --bun <bin>` and runs as the install `prepare` script | Yes. |
| A script that says `bun --bun <bin>` when `bun` is not on `PATH` | Yes. Bun adds itself to the script `PATH`. |

The rule has two parts:
1. Every `spinup` call of a bun tool carries `--bun` in its argv (section 12.2.2). This holds for every app with `package_manager = bun`, in both frontend modes.
2. Every script of a generated bun embed `package.json` that starts a binary of `node_modules/.bin` says `bun --bun <binary>` (section 12.6.1).

Part 2 is the stronger part. It also covers `bun install` (the `prepare` script), a developer who types `bun run check`, and CI.

Vite under bun binds `localhost` (`::1` only). A probe of the dev server uses the host name `localhost`, never `127.0.0.1`. `internal/devloop` already uses `localhost`. The e2e launcher serves the embed build through the Go binary, so it does not probe Vite.

#### 12.2.2 The argv of `internal/webtool`

`Tool` keeps its methods. `internal/webtool` is the only place that builds a bun argv. For the manager `pnpm`, every method keeps its argv.

| Method | pnpm argv (unchanged) | bun argv after M2 |
|---|---|---|
| `Install(frozen, offline)` | `pnpm install [--frozen-lockfile] [--offline]` | `bun install [--frozen-lockfile] [--offline]` |
| `RefreshLock()` | `pnpm install --lockfile-only --prefer-offline --ignore-scripts` | `bun install --lockfile-only` (unchanged method, online) |
| `RefreshLockWith(offline bool)` (new) | the same as `RefreshLock()` | `bun install --lockfile-only [--offline]` |
| `Run(script, args...)` | `pnpm <script> <args>` | `bun --bun run <script> <args>` |
| `Exec(binary, args...)` | `pnpm exec <binary> <args>` | `bunx --bun --no-install <binary> <args>` |
| `Dlx(pkg, args...)` | `pnpm dlx <pkg> <args>` | `bunx --bun <pkg> <args>` |
| `Client(output)` | by `Exec` | `bunx --bun --no-install openapi-ts --input ../api/openapi/bundle.gen.yaml --output <output>` for heyapi, else `Schema` |
| `Schema(output)` | by `Exec` | `bunx --bun --no-install openapi-typescript ../api/openapi/bundle.gen.yaml -o <output>` |

Rulings:
- `Install` never adds `--ignore-scripts`. The lifecycle scripts of third-party packages are outside the rule. The no-node gate (section 12.13) proves that they work.
- `Install` for bun adds `--offline` when `offline` is true. Bun 1.4.2 has this flag. The old comment "Bun has no --offline flag" is wrong. Replace it.
- `RefreshLock()` stays so that no caller breaks in the same merge as the argv change. `RefreshLockWith` is new. M2.2 moves the one caller (`internal/upgrade/deps.go`) to it.
- The `InWeb` comment names corepack. Replace the comment with the true reason: the argv runs in `web/`, where the lockfile is.
- `webtool_test.go` pins every argv in a table for both managers.
- The `--bun` argv applies to a node-mode app with bun too. Bun is the runtime of the tool. The node-mode server still needs Node.

#### 12.2.3 The argv of each call site

All call sites use `webtool`. No call site builds a bun argv by hand.

| Call site | Call | Bun argv |
|---|---|---|
| `internal/devloop/run.go` (install, near line 131) | `Install(true, false)` | `bun install --frozen-lockfile` |
| `internal/devloop/run.go` (dev server, near line 204) | `Run("dev", "--port", N, "--strictPort")` | `bun --bun run dev --port N --strictPort` |
| `internal/build/local.go` (near line 97) | `Install(true, false)`, `Run("build")` | `bun install --frozen-lockfile`, `bun --bun run build` |
| `internal/build/embed_test.go` (near lines 113 to 116) | the test pins the old argv `run build` | the test pins `--bun run build` |
| `internal/gen/client/client.go` | `Install`, `Client`, `Schema`, the `Run("check")` next step | as the table of 12.2.2 |
| `internal/gen/page/page.go` (near line 145) | the next step `Run("check")` | `bun --bun run check` |
| `internal/gen/newapp/apply.go` (near line 76) | the next step `Install(true, false)` | `bun install --frozen-lockfile` |
| `internal/gen/component/component.go` (`plan`) | `Dlx("shadcn-svelte@<pin>", ...)` | `bunx --bun shadcn-svelte@<pin> ...` |
| `internal/doctor/clientdrift/clientdrift.go` (near line 64) | `Client(<abs output>)` | `bunx --bun --no-install openapi-ts ...` or `openapi-typescript ...` |
| `internal/migrate/0001_web_svmigrate.go` | `Dlx("sv@<pin>", "migrate", ...)` | `bunx --bun sv@<pin> migrate sveltekit-<major> --tasks all --confirm --no-git-check --no-install` |
| `internal/upgrade/deps.go` (near line 44) | `RefreshLockWith(s.Options.Offline)` | `bun install --lockfile-only [--offline]` |
| `internal/doctor/quick/quick.go` (near line 137) | `Name()` and `bun --version` | no `webtool` argv change (section 12.8) |
| `internal/doctor/webbundle/webbundle.go` | `BuildDir`, `ClientDir` | no argv, no change |

Facts that the review checked:
- `component.go` already reads the lock in `plan` (`webtool.FromLock(in.Lock)`, near line 70). Only the exported `Command()` (near line 41) calls `webtool.For(nil)`, and nothing calls `Command()`. M2.2 deletes `Command()` and keeps `componentCommand`. This is a cleanup. It does not change the real path.
- Codemod 0001 runs with no TTY and does nothing without the four flags `--tasks all --confirm --no-git-check --no-install`. Add them. The code comment that says a second run does the work is false. Fix it. The codemod stays dormant until SvelteKit 4.

### 12.3 The bunfig decision

There is no `web/bunfig.toml`. Reasons:
- `[run] bun = true` covers neither `bun install` nor `bunx` (section 12.2.1).
- The script-level `bun --bun` is stronger and covers every entry point.
- A new generated file would need a file class, a codemod, and a golden for no gain.

A test of M2.3 asserts that no `bunfig.toml` is rendered.

### 12.4 Offline installs and the version floor

#### 12.4.1 Offline installs

Bun 1.4.2 has `bun install --offline`. The host bun 1.3.9 has not. The tests need 1.4.2.

- `bun install --frozen-lockfile --offline` works from a warm cache (`BUN_INSTALL_CACHE_DIR`).
- `bun install --lockfile-only --offline` needs the `*.npm` manifest files in the cache. A cache that holds only tarballs is not enough.
- The tests copy the cache and never write to the shared cache. They block the network with `HTTPS_PROXY` and `HTTP_PROXY` set to `http://127.0.0.1:9`. A bogus registry URL makes the warm cache miss, so do not use one.
- The default backend (clonefile on macOS, hardlink on Linux) is fine for a private cache. `--backend=copyfile` is needed only for the shared cache.
- The callers of `Install` in `spinup` pass `offline=false` in M2. The proxy block in the harness proves that the install uses only the cache. A test (not the CLI) may pass `--offline` because it runs bun by itself.
- The harness reads the source cache from the environment of the test process: `os.Getenv("BUN_INSTALL_CACHE_DIR")`, else `os.UserHomeDir()/.bun/install/cache`. A script environment has `HOME=$WORK`, so the harness never reads the script environment for this. The harness finds bun once in the test process and passes the absolute path.

#### 12.4.2 The floor

The floor of the bun version equals the `npm.bun` pin of `stackversions.yaml` (1.4.2 in M2).
- The harness `FindBun` accepts only a bun at or above the floor (section 12.11.1). The tests need `--offline`.
- The doctor check `pnpm` for a bun app fails when `bun --version` is below the floor or when bun is missing. Ruling of the build: with bun 1.3.9, `bun --bun vite build` ends with exit code 0 after "Analysing routes" and writes no `build/index.html` (measured in `testdata/script/web_variants.txtar` during the merge of M2.1). A silent empty build is worse than a stopped `spinup dev`, so the floor is a failure.
- The Try line of the failure is `bun upgrade` or `curl -fsSL https://bun.sh/install | bash -s "bun-v1.4.2"`. The text uses the pin, not a literal.
- `scripts/tools-check.sh` gets the line `need bun 1.4.2 "bun --version"` (main loop, section 12.15).

#### 12.4.3 The bun binary on the host

The host bun is 1.3.9 at `~/.bun/bin`. The main loop puts bun 1.4.2 in `$HOME/.spinup-ci/bin` with `scripts/ci/install-tools.sh bun` (M2.9 rewrites `install_bun`). The harness finds it there.

### 12.5 What bun does not match (carried from the spike)

- A bun build is not byte-equal to a Node build (898216 bytes against 897417 bytes). Brotli output matches. Gzip output differs. Bun builds are stable between bun runs.
- `bun test` is not a drop-in for `vitest`. The generated apps keep `vitest` and run it as `bun --bun vitest run`.
- Bun reports 0-based columns. Do not parse columns from bun or Playwright output.
- `bun install` does not change `bun.lock` when only `scripts` or `engines` change. The main loop checks this with `bun install --frozen-lockfile` after the `package.json.tmpl` change.

### 12.6 The generated app files

#### 12.6.1 `web/package.json.tmpl` (main loop only)

The template is a shared file. The main loop makes the change of section 12.15 step 4. The change applies only to a bun embed app. The condition is the variable `$bunEmbed`:

```
[[- $bunEmbed := and (eq (index . "package_manager") "bun") (eq (index . "frontend_mode") "embed") -]]
```

This line is the first line of the file. The pnpm render and the node-mode render (with bun too) keep their bytes.

The new `engines` block:

```
  "engines": {
[[- if $bunEmbed ]]
    "bun": ">=[[ npm "bun" ]]"
[[- else ]]
    "node": ">=24"
[[- end ]]
  },
```

The new `scripts` block (the `else` branch holds the old lines, byte for byte, including the `gen:client` condition on `api_client`):

```
  "scripts": {
[[- if $bunEmbed ]]
    "dev": "bun --bun vite dev",
    "build": "bun --bun vite build",
    "preview": "bun --bun vite preview",
    "prepare": "bun --bun svelte-kit sync",
    "check": "bun --bun svelte-kit sync && bun --bun svelte-check --tsconfig ./tsconfig.json",
    "test": "bun --bun vitest run",
    "test:e2e": "bun --bun playwright test",
[[- if eq .api_client "heyapi" ]]
    "gen:client": "bun --bun openapi-ts --input ../api/openapi/bundle.gen.yaml --output src/lib/api/client"
[[- else ]]
    "gen:client": "bun --bun openapi-typescript ../api/openapi/bundle.gen.yaml -o src/lib/api/schema.d.ts"
[[- end ]]
[[- else ]]
    "dev": "vite dev",
    "build": "vite build",
    "preview": "vite preview",
    "prepare": "svelte-kit sync",
    "check": "svelte-kit sync && svelte-check --tsconfig ./tsconfig.json",
    "test": "vitest run",
    "test:e2e": "playwright test",
[[- if eq .api_client "heyapi" ]]
    "gen:client": "openapi-ts --input ../api/openapi/bundle.gen.yaml --output src/lib/api/client"
[[- else ]]
    "gen:client": "openapi-typescript ../api/openapi/bundle.gen.yaml -o src/lib/api/schema.d.ts"
[[- end ]]
[[- end ]]
  },
```

`packageManager` stays `bun@<pin>`. The `overrides` block stays.

#### 12.6.2 Files that M2.3 owns

Every change below applies only to a bun embed app. The `Dockerfile.api` web stage exists only in embed mode already.

| File | Change for a bun embed app |
|---|---|
| `api/files/deploy/Dockerfile.api.tmpl` | The web stage uses the `oven-bun` image with its digest (`[[ image "oven-bun" ]]`). Then `RUN rm -f /usr/local/bun-node-fallback-bin/node`, the reset of `PATH`, `bun install --frozen-lockfile --ignore-scripts`, and `bunx --bun --no-install svelte-kit sync && bun --bun run build`. The pnpm branch keeps the node image. The node-mode bun app has no web stage here. |
| `ci/files/.github/workflows/ci.yml.tmpl` | The web job and the spinup job: `uses "oven-sh/setup-bun"` with `bun-version: [[ npm "bun" ]]` replaces `setup-node` and `npm install --global bun@`. The commands carry `--bun`. |
| `ci/files/.github/workflows/upgrade-check.yml.tmpl` | The same replacement. `bun x --no-install openapi-typescript` becomes `bunx --bun --no-install openapi-typescript`. |
| `web/files/.github/workflows/e2e.yml.tmpl` | The same replacement. `bunx --bun --no-install playwright install --with-deps chromium` and `bun --bun run test:e2e`. |

The condition of the three workflows is `and (eq (index . "package_manager") "bun") (eq (index . "frontend_mode") "embed")`. A node-mode bun app keeps `setup-node` and `npm install --global bun@`, because its e2e job runs `node build` and its web image runs on Node.

The agent rows need no change. The text `[[ .package_manager ]] run check` already gives `bun run check`, and the script of a bun embed app is `bun --bun ...`.

Rules:
- A bun embed render has no `setup-node`, no `npm install`, no `corepack`, no `pnpm` word, and no command word `node`. The exception is the line `rm -f /usr/local/bun-node-fallback-bin/node` of the Dockerfile. Comment lines and dependency names (`@sveltejs/adapter-node`, `@opentelemetry/sdk-node`) are outside the rule.
- The pnpm render and the node-mode render keep their bytes.
- `TestCIWorkflowRegressions` renders with the default answers (pnpm). It does not change. A new test of M2.3 requires `setup-bun` for the bun embed render.
- `internal/templates/golden_web_variants_test.go` (near lines 60 to 63) asserts `npm install --global bun@` for every bun variant today. After M2.3 it asserts `oven-sh/setup-bun` for the embed variants and keeps the old assertion for the node variants.
- `uses` pins in templates are checked at render time by the template function `uses` (`internal/render/functions.go`). `TestWorkflowActionPins` (package `internal/stackversions`) checks the pins of the workflows of this repository. It skips every line that holds `[[`.
- The golden tree `bun-embed` (new, test `TestGoldenBunEmbed`) covers `Dockerfile.api`, `ci.yml`, `e2e.yml`, and `upgrade-check.yml` of a bun embed app. The existing `web-variants` trees hold only `ci.yml`, `e2e.yml`, and `package.json`.

### 12.7 New pins (main loop only)

`internal/stackversions/stackversions.yaml` is the only source of versions.

| Key | Value |
|---|---|
| `images.oven-bun` | `{ image: oven/bun, tag: "1.4.2", digest: "sha256:9114c058aeae42162ee16dd5084b95fe9473970bb6bcb5b232ab1630f0546895" }` (the index digest) |
| `images.oven-bun-slim` | `{ image: oven/bun, tag: "1.4.2-slim", digest: "sha256:cb3bbbb08e13a4a2ff400f24c7a2a1d5efa83f6ef8544d52d95a519631e2fc61" }` |
| `actions.oven-sh/setup-bun` | `{ tag: v2.2.0, sha: 0c5077e51419868618aeaa5fe8019c62421857d6 }` (a lightweight tag that points to a commit) |
| `bun_packages` | `hono: "4.13.18"`, `"@types/bun": "1.4.2"` (new top-level key) |

Rules:
- Do not name an image key `bun`. `scripts/ci/install-tools.sh` reads the first line that starts with `bun:`.
- The file loads with `KnownFields(true)`. A new top-level key needs the Go field `BunPackages map[string]string` with the tag `yaml:"bun_packages"` and a `validateVersions("bun_packages", ...)` call in `internal/stackversions/stackversions.go`.
- `node_packages` stays until M3. `scripts/bump-services.sh` still reports it (M2.10 keeps the report rows).
- `npm.bun` is already `1.4.2`. Do not change it.

### 12.8 Doctor

Only `node-version` fails with no Node (`internal/doctor/quick/quick.go`, near lines 26 and 113 to 124).

- `node-version`: the check skips for a bun embed app and for any bun app (the lock answers `package_manager == "bun"`, or `web/bun.lock` exists). The skip text says "bun app: Node is not needed". A pnpm app keeps the check. (A node-mode bun app that runs the adapter-node server needs Node. It gets the skip too, because the check cannot tell the reason. M3 removes node mode.)
- `pnpm`: the ID stays `pnpm` in M2. For a bun app, the check runs `bun --version`. It fails when bun is missing (the old message). It fails when the version is below the floor (section 12.4.2), with a message that says what is old and why it matters, and the Try line. For a pnpm app, the check keeps its behavior. M3 renames the ID.
- `client-drift`: it already uses `Tool.Client`. After M2.1 it runs `bunx --bun --no-install ...`. The check needs no Node.
- The doctor tests prove "no Node" with a `PATH` that has no `node` and a fake runner. The quick check for a bun app returns no failure for `node-version`.

### 12.9 The spike fixes

| Fix | File | Rule |
|---|---|---|
| auth test | `internal/templates/packs/web/embed/lib/auth.test.ts` (near line 233) | Assert the `credentials` of the fetch init (`seenInit?.credentials`). The bun `Request` ignores the credentials init. The file renders in the golden tree `web-embed-auth` (pnpm). This one change of a pnpm tree is allowed (section 12.15 step 7). |
| page schema round trip | `internal/gen/resource/pages_test.go` (`TestPageSchemaRoundTrip`, near lines 504 to 605) | Remove `node`, `corepack`, and `scripts/bin/pnpm`. Write a minimal `bun.lock` that holds the `zod` entry of the web pack `bun.lock` (zod 4.6.6). Run `bun install --frozen-lockfile --offline` with a private cache copy. Run `bun --no-install test.ts`. Do not rely on auto-install. Skip when no bun at or above the floor exists. |
| hooks security test | `internal/templates/hooks_security_test.go` (near lines 45 and 107) | Skip when `node` is missing. The test calls `t.Fatal` today. M3 deletes the test. |
| embed web check | `internal/templates/embed_webcheck_test.go` and a new bun file | Add a bun variant: install with `bun install --frozen-lockfile --offline`, then `bun --bun run check` and `bun --bun run test`. Use the no-node environment. Keep the pnpm variant. |
| shadcn component | `internal/gen/component/component.go` | See section 12.2.3 and the open decision 12.16.1. |
| sv migrate | `internal/migrate/0001_web_svmigrate.go` | See section 12.2.3. |

The doctest harness (`internal/doctest/doctest_test.go`, near lines 147 to 154) passes `COREPACK_HOME`. It stays in M2. M3 removes it.

### 12.10 The bun sidecar template

#### 12.10.1 Template files

The new tree is `internal/gen/service/templates/bun/`. It comes from the spike port at `spike/edges/e1/bun` in the run directory. The old tree `templates/node/` is deleted. M2.5 deletes every file except `package.json` and `pnpm-lock.yaml`. The main loop deletes those two shared files in the merge commit of M2.5 (section 12.15 step 8).

| File | Rule |
|---|---|
| `package.json` and `bun.lock` | Shared. The main loop creates both (section 12.15 step 5). `package.json`: `packageManager` `bun@1.4.2`, scripts `start` = `bun src/main.ts`, `test` = `bun test`, `typecheck` = `bun --bun tsc --noEmit`, dependencies `hono` 4.13.18, dev dependencies `@types/bun` 1.4.2 and `typescript` 6.0.3. |
| `tsconfig.json` | `module` `Preserve`, `moduleResolution` `bundler`, `types` `["bun"]`, `erasableSyntaxOnly`. |
| `src/main.ts.tmpl` | `Bun.serve`. On `SIGTERM` and `SIGINT`: `await server.stop()`, then exit. |
| `src/app.ts` | The routes of the node template. The fix: `context.text("ok", 200)`. |
| `src/healthcheck.ts` | The type of the fetch parameter is `(input: string, init: RequestInit) => Promise<Response>`. |
| `tests/app.test.ts`, `openapi.yaml`, `.dockerignore` | Byte-equal to the node template. |
| `README.md.tmpl` | The node text with bun commands. |
| `Dockerfile.tmpl` | The `deps` stage: `FROM` the `oven-bun-slim` image, then `bun install --frozen-lockfile --production --ignore-scripts`. The final stage: `rm -f /usr/local/bun-node-fallback-bin/node`, the reset of `PATH`, `ENV BUN_RUNTIME_TRANSPILER_CACHE_PATH=0`, `USER bun` (uid 1000), `CMD ["bun","src/main.ts"]`. The reference is `spike/edges/e1/bun/Dockerfile`. The container run was never verified. The M2 gate runs it. |

#### 12.10.2 The registry

In `internal/gen/service/service.go`:
- The valid languages are `rust`, `python`, `bun`, and the plugin form `<plugin>/<template>`.
- The error of a missing or unknown language is `cannot generate service: --lang is required and must be rust, python, or bun, got "<value>"` with the Try line `spinup g service <name> --lang rust`.
- `--lang node` fails with: `cannot generate service: --lang node is no longer supported\nTry: spinup g service <name> --lang bun`.
- The healthcheck of `bun` is `["/usr/local/bin/bun", "/app/src/healthcheck.ts"]`.
- The template data names the `oven-bun-slim` image (`BunImage`). The data of the node image is removed. (The key `node` of `images` stays in `stackversions.yaml` until M3, because the app Dockerfile and the CI jobs still use it.)
- `--kind pdf` still needs `--lang python`. The test table of `pdf_test.go` uses `bun` where it used `node`.
- Plugin service templates are unchanged.
- The usage string, the `Example`, and the page `docs/site/commands/generate-service.md` (generated by `spinup docs reference`) name `rust|python|bun|<plugin>/<template>`. `internal/cli/docs_test.go` fails when the page is stale, so M2.5 regenerates it.
- The row of `internal/templates/packs/api/fragments/agents-rows.md.tmpl` says "Add a sidecar service in Rust, Python, or Bun". M2.5 owns the file.

#### 12.10.3 `spinup ci test-service` and `spinup ci services`

In `internal/ci/services.go`:
- `serviceLanguages` (near line 36) gets the entry `{"bun", []string{"package.json", "bun.lock"}}` before the `node` entry. `DetectLang` then returns `bun`, and the matrix holds `"lang":"bun"`. The `node` entry stays as the legacy language of existing apps (ruling 12.14.4).
- `TestDockerfileFor(lang, variant, stack)` gets `case "bun": images = []string{"oven-bun-slim"}` and a `case "bun"` arm in the text switch. The default error says `use rust, python, bun, or node`. For a bun service, it writes: `FROM` the `oven-bun-slim` image, `bun install --frozen-lockfile`, `bun test`, and the type check (read the `typecheck` script with `bun -e`, then run `bun --bun run typecheck`).
- The `node` arm (corepack, pnpm, `node -e`) stays unchanged.
- A service with both `bun.lock` and `pnpm-lock.yaml` is an error. This is checked in `DetectLang`'s caller (`Matrix`).
- Existing apps with a Node service keep working in M2. M3 adds the codemod.

#### 12.10.4 The bump scripts (M2.10)

`scripts/bump-services.sh` and `testdata/script/bump_services.txtar` copy `templates/node/package.json` and `pnpm-lock.yaml`. After M2.5 these files are gone, so M2.10 changes both:
- The lock step refreshes `templates/bun/bun.lock` with `bun install --lockfile-only` in the `oven-bun-slim` container (the way the rust and python lock steps use their images). With `BUMP_SERVICES_FRESH=1` it removes the old `bun.lock` first.
- The report reads `bun_packages` too. The rows of `node_packages` and of the `node` image stay (M3 removes them).
- The final message says `refreshed Cargo.lock, uv.lock (python and python-pdf), and bun.lock`.
- `docs/contributing/stack-bumps.md` names `bun/bun.lock` and `make golden PACK=service-bun`.

### 12.11 Test harnesses

#### 12.11.1 The shared helper `internal/testutil/bun.go` (M2.0)

| Function | Rule |
|---|---|
| `FindBun(t) (path string, ok bool)` | Order: the env `SPINUP_BUN` (a file or a directory), then every `bun` on `PATH` with a version at or above the floor, then `$HOME/.spinup-ci/bin/bun`. The floor is read from `stackversions` (`npm.bun`). |
| `RequireBun(t) string` | Calls `FindBun`. If bun is missing, it skips the test. When `CI` is set, it fails instead. On Windows it always skips. |
| `WarmCache(t, lockfile, dst) string` | Copies the packages that `lockfile` names from the source cache (section 12.4.1) to `dst`. It returns `dst`. It fails with a Try line if a package is missing (the source cache is cold). |
| `NoNodeEnv(t, bun, base []string) NoNode` | Builds the environment of a no-node run (below). |

`NoNodeEnv` returns a `NoNode` value. It holds the env list and the path of the spy log.
- It builds a new directory `bin/` with a spy `node` that appends its argv to the log and exits 127.
- It builds a shadow directory. For each `PATH` directory that holds `node`, `nodejs`, `npm`, `npx`, `corepack`, `pnpm`, `pnpx`, `yarn`, or `yarnpkg`, the shadow gets a symlink to every other executable of that directory (so `go`, `gofmt`, `git`, `psql`, `python3`, `docker`, `make`, and every other tool stay). The `PATH` directories that hold none of these names stay in `PATH` as they are. The shadow replaces the stripped directories at the same place in the order.
- It links `bun` and `bunx` from the chosen bun. It puts `bin/` first on `PATH`.
- It sets `BUN_INSTALL_CACHE_DIR`, `HTTPS_PROXY`, `HTTP_PROXY`, and `NO_PROXY=` as section 12.4.1 says.
- The log is empty at the end of a passing test. `NoNode.AssertNoNodeCalls(t)` checks it.
- A test runs `sh -c 'command -v go gofmt git'` under the env and finds each tool that the original `PATH` has. This catches a missing link (the CLI runs `gofmt` by name in the post-steps of `spinup g resource` and `spinup g page`).

Windows: `internal/testutil` is not in `scripts/ci/windows-excluded.txt`, so the `windows` job compiles and tests it. The file `bun.go` compiles for Windows (use `filepath` and `os.PathListSeparator`). `bun_test.go` has the build tag `//go:build !windows` because it uses shell spies and symlinks.

#### 12.11.2 The scripttest commands (M2.0)

`internal/testutil/scripttest/scripttest_test.go` gets four additions. The pnpm seed (`SPINUP_PNPM_HOME`, `SPINUP_PNPM_STORE`, `COREPACK_HOME`, near lines 123 to 132 and 213 to 254) stays.
- `[bun]`: a condition. It is true when `FindBun` finds a bun at or above the floor.
- `bunwarm <lockfile>`: copies the cache of `lockfile` to `$WORK/bun-cache`, sets `BUN_INSTALL_CACHE_DIR` in the script environment, and blocks the network by proxy. It is the Go form of the `cache.ts` logic of `web_variants.txtar`. It reads the source cache as section 12.4.1 says.
- `nonode`: installs the spy and the shadow `PATH` of `NoNodeEnv` for the rest of the script.
- `nonode-check`: fails when the spy log is not empty.

#### 12.11.3 The scripts (M2.7)

A script that runs a bun embed app follows this order: `[!bun] skip`, `bunwarm`, `nonode`, the commands, `nonode-check`. The new script `testdata/script/embed_bun_nonode.txtar` is the one fast proof of "no Node" for the CLI path: `spinup new`, `g resource`, `g page`, `g client`, `build --dry-run`, and the doctor, then the bun check and test of the app. The script `testdata/script/app_gate_bun.txtar` (new, `SPINUP_APP_GATE=1`) runs a real `spinup build` of a bun embed app under the same harness.

The existing scripts `web_variants.txtar` and `embed.txtar` stay in the fast checks. Their assertions follow the argv changes:
- `web_variants.txtar` line 24 (`stdout 'bun run check'`) becomes `stdout 'bun --bun run check'` (M2.1). Line 22 (`stdout 'bunx shadcn-svelte@'`) becomes `stdout 'bunx --bun shadcn-svelte@'` (M2.2). The script has node-mode bun apps, so it cannot use `nonode`.
- `embed.txtar` (near lines 5 to 14) follows the M2.3 render: the app `embeddedbun` (embed with bun) asserts `oven-sh/setup-bun` and the new Dockerfile lines. The app `nodebun` keeps the old assertions.

#### 12.11.4 The e2e launcher (M2.8)

`testdata/e2e/web/run.sh` gets a bun branch. M1.8 also edits this file, so M2 starts after M1 has merged.
- `E2E_PACKAGE_MANAGER=bun` selects it. The default stays `pnpm` in M2.
- The bun branch needs `E2E_FRONTEND_MODE=embed`. With `node` it fails with a Try line.
- `nonode_enter` runs before `spinup new`, so the CLI calls are covered. `spinup new` gets `--package-manager bun --frontend-mode embed`. The bun branch does not put `node@24` or `scripts/bin` (pnpm) on `PATH` (line 36 of `run.sh`).
- It mirrors `scripts/p3-e2e.sh` of the spike: `bun install --frozen-lockfile --offline`, `bun --bun run check`, `bun --bun run test`, `bun --bun run build`, then `bunx --bun --no-install playwright test`.
- `--list` also sets `E2E_FRONTEND_MODE=embed`. Without it the list shows 16 tests. With it the list shows 45.
- The script filters `node`, `npm`, `npx`, `corepack`, and `pnpm` out of `PATH` with the shadow-directory method of section 12.11.1 and puts a spy `node` first. It fails at the end when the spy log has content. The filter code is in a new file `testdata/e2e/web/nonode.sh` that `run.sh` sources.
- It sets `PLAYWRIGHT_BROWSERS_PATH` (default `$HOME/.cache/ms-playwright`, or the macOS default of Playwright).
- The nightly workflow gets a bun job (M2.8 owns `nightly.yml`).

### 12.12 CI of this repository

The six required job names of `ci.yml` stay: `lint`, `actionlint`, `test`, `windows`, `upgrade`, `test-macos` (ADR 0040). No unit edits `ci.yml`.

The action `prepare-tests` already installs bun (the input `tools` defaults to `actionlint shellcheck bun`) and caches `~/.bun/install/cache`. `scripts/ci/warm-cache.sh` already has `warm_bun`, and `warm_node` calls it. M2.9 changes only these things:

| File | Change |
|---|---|
| `scripts/ci/install-tools.sh` | Rewrite `install_bun` (near lines 107 to 114). It downloads `bun-<os>-<arch>.zip` from the GitHub release `bun-v<pin>`, verifies it against `SHASUMS256.txt` of the same release (as `install_actionlint` does), and creates a `bunx` symlink. It no longer uses `npm`. |
| `scripts/ci/warm-cache.sh` | Remove the call `warm_bun` from `warm_node`. Add the target `bun` (it runs `warm_bun`). `warm_bun` warms from `testdata/golden/**/bun.lock` and from `internal/gen/service/templates/bun/bun.lock`. The default targets are `go node bun`. The usage text and the error text name `bun`. |
| `.github/actions/prepare-tests/action.yml` | The input `warm` defaults to `go node bun`, and its description names `bun`. The cache key hashes `internal/gen/service/templates/bun/bun.lock` too. Keep `setup-node` and the pnpm and corepack caches (the pnpm scripts still run in M2). |
| `.github/workflows/nightly.yml` | M2.8 owns it: a job `e2e-bun` with `E2E_PACKAGE_MANAGER=bun` and `E2E_FRONTEND_MODE=embed`, `oven-sh/setup-bun`, and no setup-node. |

`canary-sveltekit.yml`, `canary-pins.yml`, `bump.yml`, `Dockerfile.ci` (`FROM node:24` with corepack, a published image), and the perf suites `scripts/perf/suite_web.py` and `suite_dev.py` stay unchanged in M2. M3 handles them.

### 12.13 The M2 gate (main loop)

The gate runs after the last unit has merged, in this order. It needs Docker, Postgres, a browser, and the network.

1. `make build lint test golden script doctest` with the host `PATH` and bun 1.4.2. Then `git status --short testdata/golden` shows no change (the goldens were refreshed after each merge).
2. The bun scripts with the no-node harness: `make script RUN='embed_bun_nonode'` ends with an empty spy log (the script calls `nonode-check`). Also run `make script RUN='web_variants'` and `RUN='embed'` (they keep Node on `PATH` by design, because of the node-mode apps). The scripts `gen_page`, `gen_audit`, `new_web`, and `embed_resource` use pnpm. They are not part of the no-node claim.
3. The e2e on bun with Node removed from `PATH`: `E2E_PACKAGE_MANAGER=bun E2E_FRONTEND_MODE=embed make e2e`. The run lists 45 tests.
4. The spike gate scripts that did not run in the spike. The scripts are in the run directory (`spike/playwright/scripts/`):
   - `p3-compare.sh`: 45 specs against Node and `--repeat-each=3`.
   - `p5-container.sh`: the Linux container run.
   - The Linux run of the full suite in a container.
5. `make e2e` with `E2E_FRONTEND_MODE=embed` and pnpm (the old path), and `make e2e` with `E2E_FRONTEND_MODE=node`. Both stay green.
6. The bun embed app gate: `make app-gate` (it runs `app_gate_bun.txtar`, which generates an embed app with bun, builds it, and tests it, with the spy).
7. A Linux build of the new `Dockerfile.api` for a bun embed app: `docker build` with the generated file. The run proves that the image holds no `node` (`docker run --rm --entrypoint sh <image> -c 'command -v node'` fails).
8. The bun sidecar image: `spinup g service probe --lang bun`, `docker build`, run, request `/healthz`, stop with `SIGTERM`, and check a clean exit. Then `spinup ci test-service probe`.
9. `make vuln` and `make tools-check`.

If a step fails, the main loop fixes the owner unit or opens a follow-up. The gate does not pass with a skipped step.

### 12.14 Rulings

1. `webtool` is the only builder of a bun argv. A call site never builds one (section 12.2.3).
2. `--bun` goes in the argv and in the scripts. `BUN_OPTIONS` and `bunfig.toml` are not used (section 12.3).
3. `Install` adds no `--ignore-scripts` (section 12.2.2).
4. The legacy node arm of `spinup ci test-service` stays in M2. M3 removes it.
5. The doctor check ID `pnpm` stays in M2 (section 12.8).
6. `compat.json` and the `Compatibility.Node` field of `internal/docsite` do not change in M2. M3 swaps `node` for `bun` in one release-asset change.
7. The Go tests that pin node mode (`embed_session_test`, `embed_caddy_test`, the deploy fixtures, and so on) stay unchanged in M2. M3 handles them.
8. Node mode and pnpm keep their golden bytes. A unit that changes a node-mode or pnpm golden tree has a bug. The exceptions are listed in section 12.15 step 7 (the `auth.test.ts` fix and the agent row).
9. A test that needs bun skips when no bun at or above the floor exists. With `CI` set, it fails instead (not on Windows).
10. No unit adds a dependency. If a module or package is missing, the unit reports `blocked: <name>`.
11. Every change of a template file for a bun app is keyed on bun AND embed. A node-mode bun app keeps its bytes.
12. A new helper function in a package that other M2 units also edit has a unit prefix in its name (`bunNoNode...` for M2.3, `bunWebCheck...` for M2.4, `installTools...` for M2.9). This avoids name clashes in a merge.
13. A docs page that a unit edits keeps its front matter `title` and `description`. Only M2.0 adds a page, and it also regenerates `docs/llms.txt`.

### 12.15 Main loop changes (shared files and generated files)

The main loop does these. No unit does them. The order matters.

Before the first unit starts (the pre-seed commit):
1. `internal/stackversions/stackversions.yaml`: add the two image lines of section 12.7 after the `uv:` line (key names `oven-bun` and `oven-bun-slim`, in the sidecar block of `images`). Add the action line `oven-sh/setup-bun` after the line `actions/setup-node`. Add the top-level block after the `node_packages` block:
   ```
   bun_packages:   # the bun service template (ADR 0039 section 12); templates/bun/package.json pins these exactly
     hono: "4.13.18"
     "@types/bun": "1.4.2"
   ```
   In `internal/stackversions/stackversions.go` add the field `BunPackages map[string]string \`yaml:"bun_packages"\`` after `NodePackages` and the line `problems = append(problems, validateVersions("bun_packages", s.BunPackages)...)` after the line of `node_packages`. Keep every other key.
2. Put bun 1.4.2 on the host: `SPINUP_CI_PREFIX=$HOME/.spinup-ci scripts/ci/install-tools.sh bun`. (This works with the old `install_bun` too, because it installs the `npm.bun` pin. M2.9 replaces the method.) Check `~/.spinup-ci/bin/bun --version` prints `1.4.2`.
3. `scripts/tools-check.sh`: after the line `need node 24.0.0  "node --version"` add `need bun 1.4.2 "bun --version"`. After the line `set -euo pipefail` add `export PATH="$HOME/.spinup-ci/bin:$PATH"`.
4. `internal/templates/packs/web/files/web/package.json.tmpl`: the change of section 12.6.1. Then:
   - Render a bun embed app and run `bun install --frozen-lockfile` in `web/` to prove that `bun.lock` does not change.
   - Refresh the digest: `SPINUP_GOLDEN_UPDATE=1 go test ./internal/templates -run PacksDigest`, and set the new `REVIEW` to `none`.
   - Refresh the goldens: `make golden PACK=web-variants UPDATE=1`. Only `testdata/golden/web-variants/embed-bun-heyapi/web/package.json` and `.../embed-bun-openapi-fetch/web/package.json` may change. Commit all in the pre-seed commit.
5. Create `internal/gen/service/templates/bun/package.json` (section 12.10.1) and `bun.lock` (copy `package.json` to a scratch directory, run `~/.spinup-ci/bin/bun install --lockfile-only` with the network, then copy `bun.lock` back). Both are shared files. Create them before M2.5 starts.

After each merge:
6. Refresh `internal/templates/packs.digest` with `SPINUP_GOLDEN_UPDATE=1 go test ./internal/templates -run PacksDigest`. Replace each `REVIEW` with `none`. Reason: the changes are in conditional files of a bun embed app, in a test file, or in a text row that the 3-way merge handles. M3 adds the codemod. Also run `SPINUP_GOLDEN_UPDATE=1 go test ./internal/cli -run LLMS` and commit `docs/llms.txt` if it changed.
7. Refresh the goldens with `make golden UPDATE=1` and check `git status --short testdata/golden`. Only these changes are allowed, each after the merge that causes it:
   - After M2.3: `web-variants/embed-bun-heyapi` and `web-variants/embed-bun-openapi-fetch` (files `.github/workflows/ci.yml` and `.github/workflows/e2e.yml`), and the new tree `bun-embed` (test `TestGoldenBunEmbed`).
   - After M2.4: `web-embed-auth/web/src/lib/auth.test.ts` only. This is a pnpm tree. The change is the credentials fix and applies to both managers.
   - After M2.5: the six files `AGENTS.md` of the trees `agents`, `api`, `live`, `mcp`, `web-embed-auth`, and `web-embed-modules` (the text "Rust, Python, or Bun"), the new tree `service-bun`, and the deleted tree `service-node` (step 8).
   Any other change, and any change of a `node-*` or `embed-pnpm-*` or `node-bun-*` tree, is a bug. Stop and report it.
8. In the merge commit of M2.5: `git rm internal/gen/service/templates/node/package.json internal/gen/service/templates/node/pnpm-lock.yaml` (the unit deleted the other files of that directory). Then `git rm -r testdata/golden/service-node` and run `SPINUP_GOLDEN_UPDATE=1 SPINUP_GOLDEN_PACK=service-bun go test ./internal/gen/service -run TestGoldenService`. The trees `service-python` and `service-rust` must not change. Merge M2.6 and M2.10 right after M2.5, because `testdata/script/*` and `scripts/bump-services.sh` still name the Node template until then.
9. `CLAUDE.md`: add a line that points to ADR 0039 section 12 (bun without Node) after the line of the embed ADR. Add the line `bun_packages` to the list of the stack pins if the file has one.
10. Copy this section into `docs/adr/0039-embed-auth-spa.md` as section 12.
11. After M3 (not M2): remove `node_packages`, `images.node`, and the Node service files.

### 12.16 Open decisions

Each has a recommendation. The units follow the recommendation until the owner answers.

1. `spinup g component` and an existing component. `shadcn-svelte` prompts when a file exists. With no TTY it exits 0 and adds nothing (the command already passes `--yes`). The generator returns `gen.Command{Dir, Argv}` only, and the command runs later in `internal/gen/run`. A check after the command needs a new field in the shared contract file `internal/gen/contract.go` and an edit of `internal/gen/run`. Recommendation: do nothing in M2 and keep the behavior. Track it as a follow-up: add `Creates []string` to `gen.Command` and check it in the runner.
2. The legacy node arm of `spinup ci test-service`. Recommendation: keep it in M2 and remove it in M3 with the codemod.
3. The default frontend mode of `spinup new --package-manager bun` stays `node` in M2 (`internal/gen/newapp/newapp.go`, near line 129). M3 makes embed the only mode.
4. Do Playwright columns matter? Bun reports 0-based columns. Recommendation: no. No test parses columns.

### 12.17 What stays out of M2

These belong to M3:
- The removal of node mode, pnpm, and the web container (`frontend_mode`, `package_manager`, the questions and flags), and the default of `spinup new`.
- The codemod for existing apps, the manual guide, and the migration of the dogfood app `todo`.
- The rewrite of the docs that name Node, pnpm, or corepack, except the pages that the units of this section name (`docs/index.md` still says "You need Go, Node, and Docker").
- The rename of the doctor check ID `pnpm`.
- The `compat.json` swap of `node` for `bun`.
- The removal of the legacy node arm of `ci test-service`, of `node_packages`, and of `images.node`.
- The removal of Node and corepack from `Dockerfile.ci`.
- The new perf baseline and the perf suites.
- The removal of the trace e2e suite, the dind web path, and the deploy web container.
- A change to `kit/`, to the vendored Scalar bundle, or to a lockfile of a pack.
- The `existence check` of `spinup g component` (open decision 12.16.1).

### 12.18 Owners of the sections

| Section | Owner unit |
|---|---|
| 12.2.2 (the `webtool` argv) and the rows of 12.2.3 for devloop, build, `embed_test.go`, client, page, newapp | M2.1 |
| 12.2.3 rows for component, clientdrift, sv migrate, upgrade deps | M2.2 |
| 12.8 (doctor) | M2.2 |
| 12.3 (bunfig) | M2.3 (the test that no `bunfig.toml` renders) |
| 12.6.2 (generated files) | M2.3 |
| 12.6.1 (`package.json.tmpl`) | main loop |
| 12.9 (spike fixes) | M2.4 |
| 12.10.1 and 12.10.2 (template, registry, agent row, site page) | M2.5 |
| 12.10.3 (ci services) and the service scripts and docs | M2.6 |
| 12.10.4 (bump scripts) | M2.10 |
| 12.11.1 and 12.11.2 (helper, scripttest commands) | M2.0 |
| 12.11.3 (scripts) | M2.1 and M2.2 (the two assertion lines), M2.3 (`embed.txtar`), M2.7 (the new scripts) |
| 12.11.4 (the e2e launcher) and `nightly.yml` | M2.8 |
| 12.12 (CI of this repository) and 12.4.3 | M2.9 |
| 12.4.1, 12.4.2 | M2.0 (helper), M2.2 (doctor), M2.9 (install script) |
| 12.7, 12.13, 12.15 | main loop |
| 12.1, 12.5, 12.14, 12.16, 12.17 | reference only, no unit owns them |

### 12.19 Unit graph and lanes

At most two lanes run at once (the machine is shared). The waves:

| Wave | Units | Needs the main loop steps |
|---|---|---|
| 1 | M2.0, M2.1 | 1 to 4 |
| 2 | M2.2, M2.5 | 1, 5 |
| 3 | M2.3, M2.4 | 1, 4 |
| 4 | M2.6, M2.10 | 8 (right after M2.5) |
| 5 | M2.7, M2.9 | 1 to 3 |
| 6 | M2.8 | 1 to 4, 7 |

Dependencies:
- M2.2 after M2.1.
- M2.4 after M2.0.
- M2.6 after M2.5. M2.10 after M2.5.
- M2.7 after M2.0, M2.1, M2.2, M2.3, and M2.4 (M2.4 and M2.7 both append to `docs/contributing/testing-bun.md`).
- M2.8 after M2.1 and M2.2 (the launcher runs `spinup new`, `g resource`, and `g flags`).
- M2.3 and M2.5 need the pins of step 1. M2.3 needs step 4.
- M2.9 has no unit dependency.

File-set disjointness (parallel pairs): M2.0 and M2.1, M2.2 and M2.5, M2.3 and M2.4, M2.6 and M2.10, M2.7 and M2.9, and M2.9 with anything share no file. Files that two units both edit are always ordered by a dependency edge: `testdata/script/web_variants.txtar` (M2.1, then M2.2) and `docs/contributing/testing-bun.md` (M2.0, then M2.4, then M2.7).

### Rejected review findings

- "Add `internal/build/local.go` to M2.1": `local.go` builds no argv by hand (it calls `webtool`). Only `embed_test.go` pins the argv, and M2.1 now owns it.
- "Windows: add `testutil` to `windows-excluded.txt`": that file is not in a unit file set, and the exclusion would hide the Windows compile check. The build tag on `bun_test.go` is the smaller change.
- "Let the lane write the golden tree `service-bun` or add `gen.Command.Creates`": a unit may not write `testdata/golden/**` or `internal/gen/contract.go`. The `service-bun` tree is a main loop step, and the lane check skips that one subtest.
- "Fail the doctor check below bun 1.4.2": first rejected in favor of a warning, then accepted by the ruling of the build in section 12.4.2 (bun 1.3.9 gives a silent empty build with `--bun`).
- "Run the Vite dev server probes on `127.0.0.1`": no test probes Vite. The e2e launcher serves the Go binary. Section 12.2.1 only states the `localhost` rule.
- "Edit the agent rows (`AGENTS.md.tmpl`, the web `agents-rows`) in M2.3": the rows already render `bun run check`. M2.3 does not edit them.
