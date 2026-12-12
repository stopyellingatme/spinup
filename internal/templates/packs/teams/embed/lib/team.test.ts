// Managed by spinup: `spinup upgrade` keeps this file current.
// The tests of lib/team.ts: the parts of the team page, the calls of the member and invitation
// routes, the states of the invitation page, and the token of an invitation link. Each test gets a
// new module, so no token stays from another test.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { InvitationInfo, TeamResult, TokenHistory } from './team.js';

const mocks = vi.hoisted(() => ({
	invalidate: vi.fn(),
	observed: vi.fn((fetch: typeof globalThis.fetch) => fetch)
}));
vi.mock('$app/navigation', () => ({ invalidate: mocks.invalidate }));
vi.mock('#lib/session-watch.js', () => ({ observedFetch: mocks.observed }));

type Fetch = typeof globalThis.fetch;
const token = 'Zm9vYmFyYmF6cXV4MTIzNDU2Nzg5MGFiY2RlZmdoaWo';
const other = 'b3RoZXJ0b2tlbmZvcmFub3RoZXJsaW5rMDEyMzQ1Njc';

let team: typeof import('./team.js');

beforeEach(async () => {
	vi.resetModules();
	mocks.invalidate.mockReset();
	mocks.invalidate.mockResolvedValue(undefined);
	mocks.observed.mockClear();
	team = await import('./team.js');
});

afterEach(() => {
	vi.unstubAllGlobals();
});

function problem(status: number, body?: unknown): Response {
	const headers = new Headers();
	if (body !== undefined) headers.set('content-type', 'application/problem+json');
	return new Response(body === undefined ? null : JSON.stringify(body), { status, headers });
}

/** recorder answers each request with res and records the method, the path, and the body. */
function recorder(res: () => Response) {
	const seen: { method: string; path: string; body: unknown }[] = [];
	const fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
		seen.push({
			method: init?.method ?? 'GET',
			path: String(input),
			body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined
		});
		return res();
	}) as unknown as Fetch;
	return { fetch, seen };
}

const down = (async () => {
	throw new TypeError('fetch failed');
}) as unknown as Fetch;

describe('teamView', () => {
	it('shows only the members to a member that cannot manage', () => {
		expect(team.teamView({ can_manage: false, can_invite: false })).toEqual({
			manage: false,
			invitations: false,
			inviteForm: false,
			noMail: false
		});
		// can_invite alone gives nothing: only an admin invites.
		expect(team.teamView({ can_manage: false, can_invite: true }).inviteForm).toBe(false);
	});

	it('shows the controls, the invitations, and the invite form to an admin of an app with mail', () => {
		expect(team.teamView({ can_manage: true, can_invite: true })).toEqual({
			manage: true,
			invitations: true,
			inviteForm: true,
			noMail: false
		});
	});

	it('shows the line about the missing mail instead of the invite form', () => {
		expect(team.teamView({ can_manage: true, can_invite: false })).toEqual({
			manage: true,
			invitations: true,
			inviteForm: false,
			noMail: true
		});
		expect(team.NO_INVITATION_MAIL).toMatch(/sends no invitation mail/);
		expect(team.NO_INVITATION_MAIL).toMatch(/An operator of this app adds a member/);
	});
});

describe('the member routes', () => {
	it('lists the members, the roles, and the rights, through the session watch', async () => {
		const body = {
			members: [{ user_id: 7, email: 'a@example.com', role: 'staff', created_at: '2026-12-01T00:00:00Z' }],
			roles: ['manager', 'staff'],
			can_manage: true,
			can_invite: false
		};
		const { fetch, seen } = recorder(() => Response.json(body));
		expect(await team.listMembers(fetch)).toEqual({ ok: true, data: body });
		expect(seen).toEqual([{ method: 'GET', path: '/api/tenant/members', body: undefined }]);
		expect(mocks.observed).toHaveBeenCalledWith(fetch);
	});

	it('gives empty lists for a null list', async () => {
		const { fetch } = recorder(() => Response.json({ members: null, roles: null }));
		expect(await team.listMembers(fetch)).toEqual({
			ok: true,
			data: { members: [], roles: [], can_manage: false, can_invite: false }
		});
		const invitations = recorder(() => Response.json({ invitations: null }));
		expect(await team.listInvitations(invitations.fetch)).toEqual({ ok: true, data: [] });
	});

	it('sends each write to its route with its body', async () => {
		const member = { user_id: 7, email: 'a@example.com', role: 'manager', created_at: '2026-12-01T00:00:00Z' };
		const tenant = { id: 12, name: 'Acme', personal: false };
		const invitation = { id: 4, email: 'b@example.com', role: 'staff', created_at: 'x', expires_at: 'y' };
		const { fetch, seen } = recorder(() => Response.json({ member, tenant, invitation }));
		expect(await team.setMemberRole(fetch, 7, 'manager')).toEqual({ ok: true, data: member });
		expect(await team.renameTenant(fetch, 'Acme')).toEqual({ ok: true, data: tenant });
		expect(await team.invite(fetch, ' b@example.com ', 'staff')).toEqual({ ok: true, data: invitation });
		expect(await team.invite(fetch, 'c@example.com')).toEqual({ ok: true, data: invitation });
		expect(seen).toEqual([
			{ method: 'PUT', path: '/api/tenant/members/7', body: { role: 'manager' } },
			{ method: 'PUT', path: '/api/tenant', body: { name: 'Acme' } },
			{ method: 'POST', path: '/api/tenant/invitations', body: { email: 'b@example.com', role: 'staff' } },
			// An empty role gives the default role of the app.
			{ method: 'POST', path: '/api/tenant/invitations', body: { email: 'c@example.com' } }
		]);
	});

	it('sends each delete to its route', async () => {
		const { fetch, seen } = recorder(() => new Response(null, { status: 204 }));
		expect(await team.removeMember(fetch, 7)).toEqual({ ok: true, data: undefined });
		expect(await team.deleteInvitation(fetch, 4)).toEqual({ ok: true, data: undefined });
		expect(seen).toEqual([
			{ method: 'DELETE', path: '/api/tenant/members/7', body: undefined },
			{ method: 'DELETE', path: '/api/tenant/invitations/4', body: undefined }
		]);
	});

	it('returns the detail of a 409', async () => {
		const detail = 'The change would leave the tenant with no member with the role manager. Try: give the role manager to another member first.';
		const { fetch } = recorder(() => problem(409, { detail }));
		expect(await team.removeMember(fetch, 7)).toEqual({ ok: false, status: 409, errors: { fields: {}, form: detail } });
		expect(await team.setMemberRole(fetch, 7, 'staff')).toEqual({ ok: false, status: 409, errors: { fields: {}, form: detail } });
	});

	it('returns the detail of the 501 answer of an app with no invitation mail', async () => {
		const detail = 'This app sends no invitation mail. Try: ask an operator of this app to add the member.';
		const { fetch } = recorder(() => problem(501, { detail }));
		expect(await team.invite(fetch, 'b@example.com')).toEqual({ ok: false, status: 501, errors: { fields: {}, form: detail } });
	});

	it('returns the field messages of a 422', async () => {
		const { fetch } = recorder(() =>
			problem(422, { detail: 'The request has invalid fields.', errors: [{ field: 'name', message: 'Use between 1 and 254 characters.' }] })
		);
		const result = await team.renameTenant(fetch, '');
		expect(result).toEqual({ ok: false, status: 422, errors: { fields: { name: 'Use between 1 and 254 characters.' } } });
		if (!result.ok) expect(team.teamMessage(result.errors)).toBe('Use between 1 and 254 characters.');
	});

	it('never throws, and hides the detail of a server error', async () => {
		for (const call of [
			(f: Fetch) => team.listMembers(f),
			(f: Fetch) => team.setMemberRole(f, 7, 'staff'),
			(f: Fetch) => team.removeMember(f, 7),
			(f: Fetch) => team.renameTenant(f, 'Acme'),
			(f: Fetch) => team.listInvitations(f),
			(f: Fetch) => team.invite(f, 'b@example.com'),
			(f: Fetch) => team.deleteInvitation(f, 4),
			(f: Fetch) => team.lookupInvitation(f, token)
		]) {
			expect(await call(down)).toEqual({ ok: false, status: 503, errors: { fields: {}, form: 'The server is not available. Try again later.' } });
			expect(await call(recorder(() => problem(500, { detail: 'internal' })).fetch)).toEqual({
				ok: false,
				status: 500,
				errors: { fields: {}, form: 'Something went wrong on the server. Try again later.' }
			});
			expect(await call(recorder(() => new Response('<html>', { status: 200 })).fetch)).toMatchObject({ ok: false, status: 502 });
		}
		expect(await team.acceptInvitation(down, token)).toMatchObject({ ok: false, state: 'error', status: 503 });
	});
});

describe('the invitation routes', () => {
	const info: InvitationInfo = { email: 'b@example.com', tenant_name: 'Acme', role: 'staff', account_exists: false };

	it('looks up a token with no session check, with the token only in the body', async () => {
		const { fetch, seen } = recorder(() => Response.json(info));
		expect(await team.lookupInvitation(fetch, token)).toEqual({ ok: true, data: info });
		expect(seen).toEqual([{ method: 'POST', path: '/api/auth/invitations/lookup', body: { token } }]);
		// A 401 of a public route is not a lost session.
		expect(mocks.observed).not.toHaveBeenCalled();
	});

	it('maps the four cases of the accept route', async () => {
		const accepted = recorder(() => Response.json({ user: { id: 7 } }));
		expect(await team.acceptInvitation(accepted.fetch, token)).toEqual({ ok: true });
		const created = recorder(() => Response.json({ user: { id: 8 } }, { status: 201 }));
		expect(await team.acceptInvitation(created.fetch, token, 'a long password here')).toEqual({ ok: true });
		expect([...accepted.seen, ...created.seen]).toEqual([
			{ method: 'POST', path: '/api/auth/invitations/accept', body: { token } },
			{ method: 'POST', path: '/api/auth/invitations/accept', body: { token, password: 'a long password here' } }
		]);

		const otherEmail = 'This invitation is for another email address. Try: sign out, then open the link again.';
		expect(await team.acceptInvitation(recorder(() => problem(409, { detail: otherEmail })).fetch, token)).toEqual({
			ok: false,
			state: 'other-email',
			status: 409,
			errors: { fields: {}, form: otherEmail }
		});
		const signIn = 'Sign in to accept this invitation. Try: sign in, then open the link again.';
		expect(await team.acceptInvitation(recorder(() => problem(401, { detail: signIn })).fetch, token)).toEqual({
			ok: false,
			state: 'sign-in',
			status: 401,
			errors: { fields: {}, form: signIn }
		});
		const short = problem(422, { detail: 'The request has invalid fields.', errors: [{ field: 'password', message: 'Use at least 12 characters.' }] });
		expect(await team.acceptInvitation(recorder(() => short).fetch, token, 'short')).toEqual({
			ok: false,
			state: 'password',
			status: 422,
			errors: { fields: { password: 'Use at least 12 characters.' } }
		});
		expect(await team.acceptInvitation(recorder(() => problem(404, { detail: team.INVITE_INVALID })).fetch, token)).toMatchObject({
			ok: false,
			state: 'invalid',
			status: 404
		});
		expect(mocks.observed).not.toHaveBeenCalled();
	});
});

describe('inviteState', () => {
	const found = (account_exists: boolean): TeamResult<InvitationInfo> => ({
		ok: true,
		data: { email: 'b@example.com', tenant_name: 'Acme', role: 'staff', account_exists }
	});

	it('shows one message for a missing, unknown, used, or expired token', () => {
		expect(team.inviteState(null, null, null)).toBe('invalid');
		expect(team.inviteState(token, { ok: false, status: 404, errors: { fields: {}, form: team.INVITE_INVALID } }, null)).toBe('invalid');
		expect(team.INVITE_INVALID).toMatch(/Try: /);
	});

	it('shows another failed lookup as an error', () => {
		expect(team.inviteState(token, { ok: false, status: 429, errors: { fields: {}, form: 'Too many requests.' } }, null)).toBe('error');
	});

	it('offers the accept button to a session with the email of the invitation', () => {
		expect(team.inviteState(token, found(true), { email: 'B@example.com' })).toBe('accept');
	});

	it('asks a session of another email to sign out', () => {
		expect(team.inviteState(token, found(true), { email: 'a@example.com' })).toBe('other-email');
	});

	it('asks a visitor with an account to sign in, and a new visitor for a password', () => {
		expect(team.inviteState(token, found(true), null)).toBe('sign-in');
		expect(team.inviteState(token, found(false), null)).toBe('password');
	});
});

function fixture(hash: string, search = '') {
	const calls: { state: unknown; url: string | null | undefined }[] = [];
	const location = { hash, pathname: '/invite', search };
	const history: TokenHistory = {
		state: { 'sveltekit:history': 3 },
		replaceState: (state, _unused, url) => {
			calls.push({ state, url });
			location.hash = '';
		}
	};
	return { location, history, calls };
}

describe('takeInviteToken', () => {
	it('returns the token, removes the fragment, and keeps the path and the query', () => {
		const { location, history, calls } = fixture('#' + token, '?lang=en');
		expect(team.takeInviteToken(location, history)).toBe(token);
		expect(calls).toEqual([{ state: { 'sveltekit:history': 3 }, url: '/invite?lang=en' }]);
		expect(location.hash).toBe('');
		// The load runs again: the held token comes back from memory.
		expect(team.takeInviteToken(location, history)).toBe(token);
		expect(calls).toHaveLength(1);
	});

	it('replaces the held token with the token of a new fragment', () => {
		const first = fixture('#' + token);
		expect(team.takeInviteToken(first.location, first.history)).toBe(token);
		const second = fixture('#' + other);
		expect(team.takeInviteToken(second.location, second.history)).toBe(other);
	});

	it('returns null and still removes a fragment that is not a token', () => {
		for (const hash of ['#', '#a b', '#a/b', '#token?x=1']) {
			const { location, history, calls } = fixture(hash);
			expect(team.takeInviteToken(location, history), hash).toBeNull();
			expect(calls.length, hash).toBe(1);
		}
	});

	it('returns null and changes nothing without a fragment', () => {
		const { location, history, calls } = fixture('');
		expect(team.takeInviteToken(location, history)).toBeNull();
		expect(calls).toEqual([]);
	});
});

describe('the visit of the invitation page', () => {
	it('drops the token when a navigation leaves the page', () => {
		const first = fixture('#' + token);
		expect(team.takeInviteToken(first.location, first.history)).toBe(token);
		const away = fixture('');
		away.location.pathname = '/login';
		team.followInviteVisit(away.location, away.history);
		const later = fixture('');
		expect(team.takeInviteToken(later.location, later.history)).toBeNull();
	});

	it('keeps the token while the address stays on the page', () => {
		const { location, history } = fixture('#' + token);
		expect(team.takeInviteToken(location, history)).toBe(token);
		team.followInviteVisit(location, history);
		expect(team.takeInviteToken(location, history)).toBe(token);
		expect(mocks.invalidate).not.toHaveBeenCalled();
	});

	it('takes the token of a client navigation to the page', () => {
		const { location, history, calls } = fixture('#' + other);
		team.followInviteVisit(location, history);
		expect(calls.map((call) => call.url)).toEqual(['/invite']);
		expect(mocks.invalidate).toHaveBeenCalledExactlyOnceWith(team.INVITE_TOKEN_DEP);
		expect(team.takeInviteToken(location, history)).toBe(other);
	});
});

// load imports a new module in a fake browser window at pathname with the fragment hash.
async function load(pathname: string, hash: string) {
	const { location, history, calls } = fixture(hash);
	location.pathname = pathname;
	const win = Object.assign(new EventTarget(), { location, history });
	vi.stubGlobal('window', win);
	vi.resetModules();
	const module = await import('./team.js');
	return { module, win, location, history, calls };
}

describe('the take at import', () => {
	it('takes the token of the invitation page before the router reads the address', async () => {
		const { module, location, history, calls } = await load('/invite', '#' + token);
		expect(calls.map((call) => call.url)).toEqual(['/invite']);
		expect(module.takeInviteToken(location, history)).toBe(token);
	});

	it('takes a second link that arrives on the page', async () => {
		const { module, win, location, history } = await load('/invite', '#' + token);
		location.hash = '#' + other;
		win.dispatchEvent(new Event('popstate'));
		expect(location.hash).toBe('');
		expect(mocks.invalidate).toHaveBeenCalledExactlyOnceWith(module.INVITE_TOKEN_DEP);
		expect(module.takeInviteToken(location, history)).toBe(other);
	});

	it('leaves the fragment of another page alone', async () => {
		const { win, location, calls } = await load('/docs', '#install');
		win.dispatchEvent(new Event('hashchange'));
		expect(calls).toEqual([]);
		expect(location.hash).toBe('#install');
	});
});
