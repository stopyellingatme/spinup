// Managed by spinup: `spinup upgrade` keeps this file current.
// The browser calls the connect endpoints of the Go API with these helpers (ADR 0049 section 6).
// The Go API checks the admin role of the active tenant on every call. No answer holds a token.
// Each fixed text of the page is here, so the page shows no text of a provider (section 6.7).
import { observedFetch } from '#lib/session-watch.js';

/** CONNECT_DEP is the dependency key of the connection list. A removal invalidates it. */
export const CONNECT_DEP = 'app:connect';

/** ConnectionStatus is the state of one connection (ADR 0049 section 2). */
export type ConnectionStatus = 'active' | 'needs_reconnect' | 'revoked';

/** Connection is one connection of GET /api/connect/connections. It holds no token. */
export interface Connection {
	id: number;
	provider: string;
	/** account_label is a text for a person, for example an email address. It can be empty. */
	account_label: string;
	status: ConnectionStatus;
	/** reason is a fixed code when the status is needs_reconnect, or an empty text. */
	reason: string;
	created_at: string;
	updated_at: string;
}

/** ConnectionList is the answer of GET /api/connect/connections. */
export interface ConnectionList {
	/** providers holds the name of each configured provider, sorted. */
	providers: string[];
	connections: Connection[];
}

/** RemoveResult is the answer of DELETE /api/connect/connections/{id} (section 9.5). */
export interface RemoveResult {
	deleted: boolean;
	revoke: 'done' | 'not_confirmed';
}

/** ConnectResult is ok with the data, or an HTTP status and the message to show. */
export type ConnectResult<T> = { ok: true; data: T } | { ok: false; status: number; message: string };

/** ERROR_TEXTS maps each error code of the callback to a fixed text with a Try: line (section 6.5). */
export const ERROR_TEXTS: Record<string, string> = {
	session:
		'The connection did not finish, because the session changed or your role cannot connect accounts. Try: sign in as an admin of the team, then connect again.',
	state: 'The connection did not finish, because the link of the flow is old or used. Try: connect again from this page.',
	denied: 'The provider did not give access. Try: connect again, and accept the access that the app asks for.',
	exchange:
		'The provider did not give a token. Try: connect again. If it fails again, remove the access of the app in the account settings of the provider.',
	scope:
		'The provider gave less access than the app needs. Try: connect again, and accept each access. Or remove the access of the app in the account settings of the provider.',
	identity:
		'The provider did not name the account. Try: connect again. If it fails again, remove the access of the app in the account settings of the provider.',
	no_refresh:
		'The provider gave no long-lived access. Try: remove the access of the app in the account settings of the provider, then connect again.',
	store:
		'The app could not save the connection. Try: connect again. If it fails again, remove the access of the app in the account settings of the provider.'
};

/** UNKNOWN_ERROR is the text of a code that this page does not know. */
export const UNKNOWN_ERROR = 'The connection did not finish. Try: connect again from this page.';

/** REASON_TEXTS maps each reason of a needs_reconnect connection to a fixed text (section 7). */
export const REASON_TEXTS: Record<string, string> = {
	invalid_grant: 'The provider ended the access of the app. Try: connect again.',
	no_refresh_token: 'The access ended, and the provider gave no way to renew it. Try: connect again.'
};

/** UNKNOWN_REASON is the text of a reason that this page does not know. */
export const UNKNOWN_REASON = 'The access does not work now. Try: connect again.';

/** REVOKE_TEXTS maps each revoke value of a removal to a fixed text (section 9.5). */
export const REVOKE_TEXTS: Record<RemoveResult['revoke'], string> = {
	done: 'The provider confirmed that the access of the app ended.',
	not_confirmed:
		'The app holds no token of this connection now, but the provider did not confirm that the access ended. Try: check the access of the app in the account settings of the provider, and remove it there.'
};

/** KEPT_TEXT tells the admin that a row of the app still references a removed connection (section 9.4). */
export const KEPT_TEXT =
	'The app holds no token of this connection now. The row stays, because data of the app still references it. Try: remove that data, then remove the connection again.';

/** errorText returns the fixed text of an error code. It never returns the code itself. */
export function errorText(code: string): string {
	return Object.hasOwn(ERROR_TEXTS, code) ? ERROR_TEXTS[code] : UNKNOWN_ERROR;
}

/** reasonText returns the fixed text of a reason. An empty reason gives an empty text. */
export function reasonText(reason: string): string {
	if (reason === '') return '';
	return Object.hasOwn(REASON_TEXTS, reason) ? REASON_TEXTS[reason] : UNKNOWN_REASON;
}

/** removeText returns the fixed text of the result of a removal. */
export function removeText(result: RemoveResult): string {
	const revoke = REVOKE_TEXTS[result.revoke] ?? REVOKE_TEXTS.not_confirmed;
	return result.deleted ? revoke : `${KEPT_TEXT} ${revoke}`;
}

/** ReturnNotice is the message of the return from a provider, or null when the URL has none. */
export type ReturnNotice = { kind: 'success' | 'error'; text: string } | null;

/**
 * readReturn reads the parameters connected and connect_error of the page URL (section 6.7).
 * providers is the list of the API. A provider name that is not in the list shows no name.
 */
export function readReturn(params: Pick<URLSearchParams, 'get'>, providers: readonly string[]): ReturnNotice {
	const code = params.get('connect_error');
	if (code !== null) return { kind: 'error', text: errorText(code) };
	const provider = params.get('connected');
	if (provider === null) return null;
	const name = providers.includes(provider) ? `${providerLabel(provider)} is` : 'The account is';
	return { kind: 'success', text: `${name} connected.` };
}

/** returnParams are the query parameters that readReturn reads. The page removes them. */
export const returnParams = ['connected', 'connect_error'] as const;

/** providerLabel returns the name of a provider for the page: the first letter in upper case. */
export function providerLabel(provider: string): string {
	return provider === '' ? provider : provider[0].toUpperCase() + provider.slice(1).replaceAll('_', ' ');
}

/**
 * authorizeURL checks the URL of the start answer. It accepts only an https: or http: address, and
 * it returns null for each other value. The page then sets location.href to the result.
 */
export function authorizeURL(url: string): string | null {
	let parsed: URL;
	try {
		parsed = new URL(url);
	} catch {
		return null;
	}
	if (parsed.protocol !== 'https:' && parsed.protocol !== 'http:') return null;
	return parsed.href;
}

interface Problem {
	detail?: string;
}

const unavailable = 'The server is not available. Try again later.';
const serverError = 'Something went wrong on the server. Try again later.';

// call sends one request through observedFetch, so a 401 asks the session watch for a new read.
// It never throws: a transport failure is a 503 result.
async function call<T>(
	fetch: typeof globalThis.fetch,
	method: string,
	path: `/api/${string}`
): Promise<ConnectResult<T>> {
	let res: Response;
	try {
		res = await observedFetch(fetch)(path, { method, headers: { accept: 'application/json' } });
	} catch (err) {
		console.error(`connect: cannot reach the API for ${method} ${path}:`, err);
		return { ok: false, status: 503, message: unavailable };
	}
	if (res.ok) {
		try {
			return { ok: true, data: (await res.json()) as T };
		} catch (err) {
			console.error(`connect: ${method} ${path} returned a body that is not JSON:`, err);
			return { ok: false, status: 502, message: serverError };
		}
	}
	const status = res.status >= 400 && res.status <= 599 ? res.status : 502;
	if (status >= 500 && status !== 503) {
		console.error(`connect: ${method} ${path} returned ${status}`);
		return { ok: false, status, message: serverError };
	}
	let problem: Problem = {};
	try {
		problem = (await res.json()) as Problem;
	} catch {
		// Not problem details: use the status text below.
	}
	return { ok: false, status, message: problem.detail ?? `The request failed (${status}).` };
}

/** listConnections reads the providers and the connections of the active tenant. Pass the fetch of the load. */
export function listConnections(fetch: typeof globalThis.fetch): Promise<ConnectResult<ConnectionList>> {
	return call<ConnectionList>(fetch, 'GET', '/api/connect/connections');
}

/** startConnection asks the API for the authorize URL of one provider. */
export function startConnection(fetch: typeof globalThis.fetch, provider: string): Promise<ConnectResult<{ url: string }>> {
	return call<{ url: string }>(fetch, 'POST', `/api/connect/${encodeURIComponent(provider)}/start`);
}

/** removeConnection removes one connection. The API revokes the grant at the provider when it can. */
export function removeConnection(fetch: typeof globalThis.fetch, id: number): Promise<ConnectResult<RemoveResult>> {
	return call<RemoveResult>(fetch, 'DELETE', `/api/connect/connections/${id}`);
}
