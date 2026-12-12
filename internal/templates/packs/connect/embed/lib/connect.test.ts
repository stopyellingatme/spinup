// Managed by spinup: `spinup upgrade` keeps this file current.
// The tests of lib/connect.ts: the fixed texts of the return, of a reason, and of a removal, and the
// check of the authorize URL.
import { describe, expect, it, vi } from 'vitest';
import {
	ERROR_TEXTS,
	KEPT_TEXT,
	REASON_TEXTS,
	REVOKE_TEXTS,
	UNKNOWN_ERROR,
	UNKNOWN_REASON,
	authorizeURL,
	errorText,
	providerLabel,
	readReturn,
	reasonText,
	removeText
} from './connect.js';
import { canManageConnections, connectAdminRole } from './connect-role.js';

vi.mock('#lib/session-watch.js', () => ({ observedFetch: (fetch: typeof globalThis.fetch) => fetch }));

const codes = ['session', 'state', 'denied', 'exchange', 'scope', 'identity', 'no_refresh', 'store'];

describe('errorText', () => {
	it('has a fixed text with a Try: line for each code of the callback', () => {
		expect(Object.keys(ERROR_TEXTS).sort()).toEqual([...codes].sort());
		for (const code of codes) {
			expect(errorText(code)).toContain('Try:');
			expect(errorText(code)).not.toBe(UNKNOWN_ERROR);
		}
	});

	it('never shows a code that it does not know', () => {
		expect(errorText('<b>free text of a provider</b>')).toBe(UNKNOWN_ERROR);
		expect(errorText('toString')).toBe(UNKNOWN_ERROR);
	});
});

describe('reasonText', () => {
	it('has a fixed text for each reason', () => {
		for (const reason of ['invalid_grant', 'no_refresh_token']) {
			expect(reasonText(reason)).toBe(REASON_TEXTS[reason]);
			expect(reasonText(reason)).toContain('Try:');
		}
	});

	it('gives an empty text for no reason, and the fixed text for an unknown reason', () => {
		expect(reasonText('')).toBe('');
		expect(reasonText('other')).toBe(UNKNOWN_REASON);
	});
});

describe('removeText', () => {
	it('tells the admin when the provider did not confirm the revoke', () => {
		expect(removeText({ deleted: true, revoke: 'done' })).toBe(REVOKE_TEXTS.done);
		expect(removeText({ deleted: true, revoke: 'not_confirmed' })).toBe(REVOKE_TEXTS.not_confirmed);
		expect(REVOKE_TEXTS.not_confirmed).toContain('holds no token');
		expect(REVOKE_TEXTS.not_confirmed).toContain('Try:');
	});

	it('tells the admin when the row stays', () => {
		expect(removeText({ deleted: false, revoke: 'not_confirmed' })).toBe(`${KEPT_TEXT} ${REVOKE_TEXTS.not_confirmed}`);
	});
});

describe('readReturn', () => {
	it('reads a success for a known provider', () => {
		expect(readReturn(new URLSearchParams('connected=calendar'), ['calendar'])).toEqual({
			kind: 'success',
			text: 'Calendar is connected.'
		});
	});

	it('shows no name of a provider that the list does not hold', () => {
		expect(readReturn(new URLSearchParams('connected=%3Cb%3E'), ['calendar'])).toEqual({
			kind: 'success',
			text: 'The account is connected.'
		});
	});

	it('reads an error code as a fixed text', () => {
		expect(readReturn(new URLSearchParams('connect_error=denied'), ['calendar'])).toEqual({
			kind: 'error',
			text: ERROR_TEXTS.denied
		});
		expect(readReturn(new URLSearchParams('connect_error=free+text'), [])).toEqual({ kind: 'error', text: UNKNOWN_ERROR });
	});

	it('gives null for a URL with no parameter of the return', () => {
		expect(readReturn(new URLSearchParams('other=1'), ['calendar'])).toBeNull();
	});
});

describe('authorizeURL', () => {
	it('accepts an https: and an http: address', () => {
		expect(authorizeURL('https://auth.example.com/authorize?state=x')).toBe('https://auth.example.com/authorize?state=x');
		expect(authorizeURL('http://127.0.0.1:9000/authorize')).toBe('http://127.0.0.1:9000/authorize');
	});

	it('refuses another scheme and a bad address', () => {
		expect(authorizeURL('javascript:alert(1)')).toBeNull();
		expect(authorizeURL('not a url')).toBeNull();
	});
});

describe('providerLabel', () => {
	it('writes the first letter in upper case', () => {
		expect(providerLabel('calendar')).toBe('Calendar');
		expect(providerLabel('team_mail')).toBe('Team mail');
	});
});

describe('canManageConnections', () => {
	it('is true only for the admin role', () => {
		expect(canManageConnections({ id: 1, email: 'a@example.com', role: connectAdminRole, tenant_id: 1, operator: false })).toBe(true);
		expect(canManageConnections({ id: 1, email: 'a@example.com', role: 'staff', tenant_id: 1, operator: true })).toBe(false);
		expect(canManageConnections(null)).toBe(false);
	});
});
