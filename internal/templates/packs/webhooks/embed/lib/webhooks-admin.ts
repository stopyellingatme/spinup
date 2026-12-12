// Managed by spinup: `spinup upgrade` keeps this file current.
// The browser calls the webhook admin endpoints of the Go API with these helpers (ADR 0044 section 9).
// The Go API checks the operator mark on every call. No endpoint returns a payload (section 9.2).
import { observedFetch } from '#lib/session-watch.js';

/** WEBHOOKS_ADMIN_DEP is the dependency key of the admin event load. A replay invalidates it. */
export const WEBHOOKS_ADMIN_DEP = 'app:webhooks-admin';

/** STATUSES are the states of a stored event (ADR 0044 section 5.4). */
export const STATUSES = ['pending', 'done', 'failed', 'unresolved', 'ignored'] as const;

/** EventStatus is the state of one stored event. */
export type EventStatus = (typeof STATUSES)[number];

/** WebhookEvent is one event of GET /api/admin/webhooks. It holds no payload. */
export interface WebhookEvent {
	id: number;
	source: string;
	type: string;
	key: string;
	tenant_id: number | null;
	status: EventStatus;
	attempts: number;
	/** last_error_code is the code of the last failed try, or an empty text. */
	last_error_code: string;
	/** last_error is the fixed text of the code, or the text of Fail. It never holds the error of a handler. */
	last_error: string;
	/** has_payload is false after the prune. Then no replay is possible. */
	has_payload: boolean;
	received_at: string;
	processed_at: string | null;
}

/** EventPage is the answer of GET /api/admin/webhooks: the newest events first. */
export interface EventPage {
	events: WebhookEvent[];
	next_before_id: number | null;
}

/** EventFilter selects events of the list. An empty text selects each value. */
export interface EventFilter {
	status: EventStatus | '';
	source: string;
	before_id: number | null;
}

/** WebhookResult is ok with the data, or an HTTP status and the message to show. */
export type WebhookResult<T> = { ok: true; data: T } | { ok: false; status: number; message: string };

const sourcePattern = /^[a-z][a-z0-9_]{0,31}$/;

/**
 * readFilter reads the filter from the query of the page URL. A value that the API would refuse
 * gives a message in problems, and the filter leaves that value out.
 */
export function readFilter(params: URLSearchParams): { filter: EventFilter; problems: string[] } {
	const problems: string[] = [];
	const filter: EventFilter = { status: '', source: '', before_id: null };
	const status = params.get('status') ?? '';
	if ((STATUSES as readonly string[]).includes(status)) {
		filter.status = status as EventStatus;
	} else if (status !== '') {
		problems.push(`The status "${status}" is not known. Try: pick a status from the list.`);
	}
	const source = params.get('source') ?? '';
	if (sourcePattern.test(source)) {
		filter.source = source;
	} else if (source !== '') {
		problems.push(
			'The source name is not valid. Try: use lower-case letters, digits, and "_", and start with a letter.'
		);
	}
	const before = params.get('before_id') ?? '';
	if (/^[1-9][0-9]{0,17}$/.test(before)) {
		filter.before_id = Number(before);
	} else if (before !== '') {
		problems.push('The page position is not valid. Try: open the first page again.');
	}
	return { filter, problems };
}

/** filterQuery returns the query text of a filter, with no empty value. It starts with "?" or is empty. */
export function filterQuery(filter: EventFilter): string {
	const params = new URLSearchParams();
	if (filter.status) params.set('status', filter.status);
	if (filter.source) params.set('source', filter.source);
	if (filter.before_id !== null) params.set('before_id', String(filter.before_id));
	const text = params.toString();
	return text === '' ? '' : `?${text}`;
}

/**
 * replayMode tells how an operator can run an event again (ADR 0044 section 9.4). An event with no
 * payload and a pending event cannot run again. A done event needs force: its handler runs a
 * second time.
 */
export function replayMode(event: WebhookEvent): 'none' | 'replay' | 'force' {
	if (!event.has_payload || event.status === 'pending') return 'none';
	return event.status === 'done' ? 'force' : 'replay';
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
	path: `/api/${string}`,
	body?: unknown
): Promise<WebhookResult<T>> {
	let res: Response;
	try {
		res = await observedFetch(fetch)(path, {
			method,
			headers:
				body === undefined
					? { accept: 'application/json' }
					: { accept: 'application/json', 'content-type': 'application/json' },
			body: body === undefined ? undefined : JSON.stringify(body)
		});
	} catch (err) {
		console.error(`webhooks: cannot reach the API for ${method} ${path}:`, err);
		return { ok: false, status: 503, message: unavailable };
	}
	if (res.ok) {
		if (res.status === 204) return { ok: true, data: undefined as T };
		try {
			return { ok: true, data: (await res.json()) as T };
		} catch (err) {
			console.error(`webhooks: ${method} ${path} returned a body that is not JSON:`, err);
			return { ok: false, status: 502, message: serverError };
		}
	}
	const status = res.status >= 400 && res.status <= 599 ? res.status : 502;
	if (status >= 500 && status !== 503) {
		console.error(`webhooks: ${method} ${path} returned ${status}`);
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

/** listEvents reads one page of events. Pass the fetch of the load. */
export function listEvents(fetch: typeof globalThis.fetch, filter: EventFilter): Promise<WebhookResult<EventPage>> {
	return call<EventPage>(fetch, 'GET', `/api/admin/webhooks${filterQuery(filter)}`);
}

/** replayEvent queues one stored event again. force also runs a done event again. */
export function replayEvent(fetch: typeof globalThis.fetch, id: number, force: boolean): Promise<WebhookResult<void>> {
	return call<void>(fetch, 'POST', `/api/admin/webhooks/${id}/replay`, { force });
}
