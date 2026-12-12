// Managed by spinup: `spinup upgrade` keeps this file current.
// The team pages call the member and invitation routes of the Go API with these helpers (ADR 0043
// section 13). Each route under /api/tenant acts on the active tenant of the session. The Go API
// checks the session and the role again on every call. The page reads the controls from the answer
// of GET /api/tenant/members, never from a generated file.
//
// This module also holds the token of an invitation link. The mail holds the link /invite#<token>.
// A browser never sends the fragment to a server, so no access log, trace, proxy, or Referer header
// receives the token. The token stays in memory only. It never goes into a query or into storage.
import { invalidate } from '$app/navigation';
import { observedFetch } from '#lib/session-watch.js';

/** TEAM_DEP is the dependency key of the team page load. Each change invalidates it. */
export const TEAM_DEP = 'app:team';

/** INVITE_TOKEN_DEP is the dependency key of the invitation page load. A new token invalidates it. */
export const INVITE_TOKEN_DEP = 'app:invite-token';

/** Member is one member of the active tenant. created_at is an RFC 3339 string. */
export interface Member {
	user_id: number;
	email: string;
	role: string;
	created_at: string;
}

/**
 * MemberList is the answer of GET /api/tenant/members. roles are the declared roles in their order.
 * can_manage is true for a member with the admin role. can_invite is true when that member can also
 * send an invitation mail.
 */
export interface MemberList {
	members: Member[];
	roles: string[];
	can_manage: boolean;
	can_invite: boolean;
}

/** Invitation is one open invitation of the active tenant. Dates are RFC 3339 strings. */
export interface Invitation {
	id: number;
	email: string;
	role: string;
	created_at: string;
	expires_at: string;
}

/** InvitationInfo is the answer of the lookup of an invitation token. */
export interface InvitationInfo {
	email: string;
	tenant_name: string;
	role: string;
	account_exists: boolean;
}

/** TeamErrors holds the messages for the fields of a form, and for the form as a whole. */
export interface TeamErrors {
	fields: Record<string, string>;
	form?: string;
}

/** TeamResult is ok with the data, or an HTTP status and the messages to show. */
export type TeamResult<T> = { ok: true; data: T } | { ok: false; status: number; errors: TeamErrors };

/** The line of the team page for an admin when the app sends no invitation mail. */
export const NO_INVITATION_MAIL =
	'Invitations are off because this app sends no invitation mail. An operator of this app adds a member.';

/** The message for an invitation token that is unknown, used, or expired. */
export const INVITE_INVALID =
	'The invitation link is not valid, is used, or is expired. Try: ask an admin of the tenant for a new invitation.';

/** The message for an invitation of another email address than the signed-in user. */
export const INVITE_OTHER_EMAIL = 'This invitation is for another email address. Try: sign out, then open the link again.';

/** The message for an invitation of an account that exists, with no session. */
export const INVITE_SIGN_IN = 'Sign in to accept this invitation. Try: sign in, then open the link again.';

/** teamMessage returns one message for a failed call: the form message, or the field messages. */
export function teamMessage(errors: TeamErrors): string {
	return errors.form ?? Object.values(errors.fields).join(' ');
}

/** TeamView names the parts of the team page that the caller can use. */
export interface TeamView {
	/** The rename form, the role change, and the remove button. */
	manage: boolean;
	/** The list of the open invitations. */
	invitations: boolean;
	/** The invite form. */
	inviteForm: boolean;
	/** The line that says that this app sends no invitation mail. */
	noMail: boolean;
}

/**
 * teamView decides the parts of the team page from the answer of GET /api/tenant/members. Each
 * member sees the members. An admin sees the controls and the invitations. An admin of an app that
 * sends invitation mail sees the invite form. Otherwise an admin sees the line NO_INVITATION_MAIL.
 */
export function teamView(list: Pick<MemberList, 'can_manage' | 'can_invite'>): TeamView {
	const manage = list.can_manage === true;
	const inviteForm = manage && list.can_invite === true;
	return { manage, invitations: manage, inviteForm, noMail: manage && !inviteForm };
}

interface Problem {
	detail?: string;
	errors?: { field?: string; message?: string }[];
}

const unavailable = 'The server is not available. Try again later.';
const serverError = 'Something went wrong on the server. Try again later.';

// call sends one request and never throws. A transport failure is a 503 result, and a body that is
// not JSON is a 502 result. The detail of a 501 or a 503 answer shows: it tells the user what to do.
// The detail of each other 5xx answer stays hidden. No message holds a body, a token, or a header.
async function call<T>(
	fetch: typeof globalThis.fetch,
	method: string,
	path: `/api/${string}`,
	body?: unknown
): Promise<TeamResult<T>> {
	let res: Response;
	try {
		res = await fetch(path, {
			method,
			credentials: 'same-origin',
			headers:
				body === undefined
					? { accept: 'application/json' }
					: { accept: 'application/json', 'content-type': 'application/json' },
			body: body === undefined ? undefined : JSON.stringify(body)
		});
	} catch {
		return { ok: false, status: 503, errors: { fields: {}, form: unavailable } };
	}
	if (res.ok) {
		if (res.status === 204) return { ok: true, data: undefined as T };
		let data: unknown;
		try {
			data = await res.json();
		} catch {
			data = undefined;
		}
		if (typeof data !== 'object' || data === null) {
			return { ok: false, status: 502, errors: { fields: {}, form: serverError } };
		}
		return { ok: true, data: data as T };
	}
	const status = res.status >= 400 && res.status <= 599 ? res.status : 502;
	if (status >= 500 && status !== 501 && status !== 503) {
		return { ok: false, status, errors: { fields: {}, form: serverError } };
	}
	let problem: Problem | null = null;
	try {
		problem = (await res.json()) as Problem | null;
	} catch {
		// Not problem details: use the status text below.
	}
	const errors: TeamErrors = { fields: {} };
	for (const e of Array.isArray(problem?.errors) ? problem.errors : []) {
		if (e?.field && e.message && !errors.fields[e.field]) errors.fields[e.field] = e.message;
	}
	if (Object.keys(errors.fields).length === 0) {
		errors.form = (typeof problem?.detail === 'string' && problem.detail) || `The request failed (${status}).`;
	}
	return { ok: false, status, errors };
}

// member sends a call of a member route through observedFetch, so a 401 asks the session watch for
// a new read.
function member<T>(fetch: typeof globalThis.fetch, method: string, path: `/api/${string}`, body?: unknown) {
	return call<T>(observedFetch(fetch), method, path, body);
}

/** listMembers reads the members of the active tenant, the declared roles, and the rights of the caller. */
export async function listMembers(fetch: typeof globalThis.fetch): Promise<TeamResult<MemberList>> {
	const result = await member<MemberList>(fetch, 'GET', '/api/tenant/members');
	if (!result.ok) return result;
	return {
		ok: true,
		data: {
			members: result.data.members ?? [],
			roles: result.data.roles ?? [],
			can_manage: result.data.can_manage === true,
			can_invite: result.data.can_invite === true
		}
	};
}

/** setMemberRole changes the role of a member. A change that leaves the tenant with no admin is a 409. */
export async function setMemberRole(
	fetch: typeof globalThis.fetch,
	userID: number,
	role: string
): Promise<TeamResult<Member>> {
	const result = await member<{ member: Member }>(fetch, 'PUT', `/api/tenant/members/${userID}`, { role });
	return result.ok ? { ok: true, data: result.data.member } : result;
}

/**
 * removeMember removes a member from the active tenant. Each member can remove the own row to
 * leave. A change that leaves the tenant with no admin, and the own personal tenant, are a 409.
 */
export function removeMember(fetch: typeof globalThis.fetch, userID: number): Promise<TeamResult<void>> {
	return member<void>(fetch, 'DELETE', `/api/tenant/members/${userID}`);
}

/** renameTenant changes the name of the active tenant. */
export async function renameTenant(fetch: typeof globalThis.fetch, name: string): Promise<TeamResult<App.Tenant>> {
	const result = await member<{ tenant: App.Tenant }>(fetch, 'PUT', '/api/tenant', { name });
	return result.ok ? { ok: true, data: result.data.tenant } : result;
}

/** listInvitations reads the open invitations of the active tenant. */
export async function listInvitations(fetch: typeof globalThis.fetch): Promise<TeamResult<Invitation[]>> {
	const result = await member<{ invitations: Invitation[] | null }>(fetch, 'GET', '/api/tenant/invitations');
	return result.ok ? { ok: true, data: result.data.invitations ?? [] } : result;
}

/**
 * invite sends an invitation mail. An empty role gives the default role of the app. An app that
 * sends no invitation mail answers 501, and the result holds its detail.
 */
export async function invite(
	fetch: typeof globalThis.fetch,
	email: string,
	role = ''
): Promise<TeamResult<Invitation>> {
	const body: { email: string; role?: string } = { email: email.trim() };
	if (role.trim() !== '') body.role = role.trim();
	const result = await member<{ invitation: Invitation }>(fetch, 'POST', '/api/tenant/invitations', body);
	return result.ok ? { ok: true, data: result.data.invitation } : result;
}

/** deleteInvitation deletes an open invitation. Its link stops working. */
export function deleteInvitation(fetch: typeof globalThis.fetch, id: number): Promise<TeamResult<void>> {
	return member<void>(fetch, 'DELETE', `/api/tenant/invitations/${id}`);
}

/**
 * lookupInvitation reads the invitation of a token. It needs no session. A token that is unknown,
 * used, or expired is a 404. The token goes only in the JSON body.
 */
export function lookupInvitation(fetch: typeof globalThis.fetch, token: string): Promise<TeamResult<InvitationInfo>> {
	return call<InvitationInfo>(fetch, 'POST', '/api/auth/invitations/lookup', { token });
}

/** AcceptFailure names the state of the invitation page after a failed accept. */
export type AcceptFailure = 'other-email' | 'sign-in' | 'password' | 'invalid' | 'error';

/** AcceptResult is ok after an accept, or the state to show with its messages. */
export type AcceptResult = { ok: true } | { ok: false; state: AcceptFailure; status: number; errors: TeamErrors };

/**
 * acceptInvitation accepts an invitation (ADR 0043 section 13.6). With a session of the email of the
 * invitation, the API adds the membership and switches the session to the tenant (200). With no
 * session and no account, the API makes the account with password and starts a session (201). A
 * session of another email is the state other-email (409). No session and an account that exists
 * is the state sign-in (401). A password that breaks the rule is the state password (422). The
 * token goes only in the JSON body. It never throws.
 */
export async function acceptInvitation(
	fetch: typeof globalThis.fetch,
	token: string,
	password?: string
): Promise<AcceptResult> {
	const body: { token: string; password?: string } = { token };
	if (password !== undefined) body.password = password;
	const result = await call<object>(fetch, 'POST', '/api/auth/invitations/accept', body);
	if (result.ok) return { ok: true };
	const { status, errors } = result;
	switch (status) {
		case 409:
			return { ok: false, state: 'other-email', status, errors };
		case 401:
			return { ok: false, state: 'sign-in', status, errors };
		case 422:
			return { ok: false, state: 'password', status, errors };
		case 404:
			return { ok: false, state: 'invalid', status, errors };
		default:
			return { ok: false, state: 'error', status, errors };
	}
}

/** InviteState names what the invitation page shows. */
export type InviteState = 'accept' | AcceptFailure;

/**
 * inviteState decides what the invitation page shows: accept with one button for a session of the
 * email of the invitation, other-email for a session of another email, sign-in for an account that
 * exists with no session, password for a new account, invalid for a missing or unknown token, and
 * error for each other failed lookup.
 */
export function inviteState(
	token: string | null,
	lookup: TeamResult<InvitationInfo> | null,
	user: Pick<App.User, 'email'> | null
): InviteState {
	if (token === null || lookup === null) return 'invalid';
	if (!lookup.ok) return lookup.status === 404 ? 'invalid' : 'error';
	if (user) return user.email.toLowerCase() === lookup.data.email.toLowerCase() ? 'accept' : 'other-email';
	return lookup.data.account_exists ? 'sign-in' : 'password';
}

/** The parts of window.location that takeInviteToken reads. */
export type TokenLocation = { hash: string; pathname: string; search: string };

/** The part of window.history that takeInviteToken uses. */
export type TokenHistory = { state: unknown; replaceState(data: unknown, unused: string, url?: string | null): void };

// A token is the base64url text of 32 random bytes. The Go API checks the exact value.
const TOKEN = /^[A-Za-z0-9_-]+$/;

// The path of the invitation page. The mail link opens it.
const INVITE = '/invite';

// The token that the last fragment held. It stays in memory only, for one visit of the invitation page.
let held: string | null = null;

/**
 * takeInviteToken reads the token from the fragment and removes the fragment from the address bar
 * at once, with the same path and query. It holds the token in memory and returns it again when the
 * fragment is already gone, so a load that runs again gets the same token. A new fragment replaces
 * the held token. It returns null when no fragment came, or when the fragment does not look like a
 * token. A reload or a copied address has no token.
 */
export function takeInviteToken(
	location: TokenLocation = window.location,
	history: TokenHistory = window.history
): string | null {
	if (location.hash === '') return held;
	const fragment = location.hash.startsWith('#') ? location.hash.slice(1) : location.hash;
	// Keep the state of the router: only the address changes.
	history.replaceState(history.state, '', location.pathname + location.search);
	held = TOKEN.test(fragment) ? fragment : null;
	return held;
}

/**
 * followInviteVisit ends the visit of the invitation page. The root layout calls it after each
 * client navigation. When the address is not the invitation page, it drops the held token. A client
 * navigation to the invitation page with a fragment brings a new token: this function takes it.
 */
export function followInviteVisit(
	location: TokenLocation = window.location,
	history: TokenHistory = window.history
): void {
	if (location.pathname !== INVITE) {
		held = null;
		return;
	}
	takeNewToken(location, history);
}

// takeNewToken takes a fragment that arrived while the document is at the invitation page. The page
// load then runs again and gets the new token.
function takeNewToken(location: TokenLocation, history: TokenHistory): void {
	if (location.hash === '') return;
	takeInviteToken(location, history);
	void invalidate(INVITE_TOKEN_DEP);
}

// The root layout load imports this module, so this code runs before the router reads the address
// of the first document. The router then never sees the token, and the history entry that the
// router writes after the loads does not put it back in the address bar. A second link pasted into
// the address bar changes only the fragment. The popstate listener uses the capture phase, so it
// runs before the listener of the router.
if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
	if (window.location?.pathname === INVITE) takeInviteToken();
	const onAddress = () => {
		if (window.location.pathname === INVITE) takeNewToken(window.location, window.history);
	};
	window.addEventListener('popstate', onAddress, { capture: true });
	window.addEventListener('hashchange', onAddress);
}

/** refreshTeam reads the team page again. */
export function refreshTeam(): Promise<void> {
	return invalidate(TEAM_DEP);
}
