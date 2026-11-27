// Managed by spinup: `spinup upgrade` keeps this file current.
// The key pages of embed mode call the key endpoints of the Go API from the browser with these
// helpers (ADR 0030, ADR 0039 section 11.3). The Go API checks the session and the admin role on
// every call. Node mode keeps the same helpers in lib/server/apikeys.ts.
import { observedFetch } from '#lib/session-watch.js';

/** APIKEYS_DEP is the dependency key of the keys load. A create or a revoke invalidates it. */
export const APIKEYS_DEP = 'app:apikeys';

/** ADMIN_APIKEYS_DEP is the dependency key of the admin load. A plan change or a revoke invalidates it. */
export const ADMIN_APIKEYS_DEP = 'app:admin-apikeys';

/** The scope of a key: read allows GET and HEAD, write allows all methods. */
export type KeyScope = 'read' | 'write';

/** ApiKey is one key without its secret. Dates are RFC 3339 strings. */
export interface ApiKey {
	id: number;
	name: string;
	scope: KeyScope;
	display: string;
	created_at: string;
	last_used_at: string | null;
	expires_at: string | null;
}

/** Plan is a named plan with its limits. */
export interface Plan {
	name: string;
	per_minute: number;
	per_day: number;
}

/** UsageDay is the request count of one key on one UTC day (YYYY-MM-DD). */
export interface UsageDay {
	key_id: number;
	day: string;
	count: number;
}

/** KeysOverview is the answer of GET /api/me/keys. */
export interface KeysOverview {
	plan: Plan;
	max_keys: number;
	today: number;
	keys: ApiKey[];
	usage: UsageDay[];
}

/** NewKey is the answer of POST /api/me/keys. The token is shown once. */
export interface NewKey {
	key: ApiKey;
	token: string;
}

/** CreateKeyInput is the body of a key create. Leave expires_in_days out for a key that does not expire. */
export interface CreateKeyInput {
	name: string;
	scope: KeyScope;
	expires_in_days?: number;
}

/** Account is one user with a key or a plan row. */
export interface Account {
	user_id: number;
	email: string;
	role: string;
	plan: string;
	today: number;
	keys: ApiKey[];
}

/** AccountsAdmin is the answer of GET /api/admin/apikeys. */
export interface AccountsAdmin {
	default_plan: string;
	plans: Plan[];
	accounts: Account[];
}

/** ApiKeyErrors holds the messages for the fields of a key form, and for the form as a whole. */
export interface ApiKeyErrors {
	fields: Record<string, string>;
	form?: string;
}

/** ApiKeyResult is ok with the data, or an HTTP status and the messages to show. */
export type ApiKeyResult<T> = { ok: true; data: T } | { ok: false; status: number; errors: ApiKeyErrors };

/** ApiKeyForm names one form of the key pages. */
export type ApiKeyForm = 'create' | 'revoke' | 'plan' | 'adminRevoke';

/**
 * pendingKey names the pending state of one form and its button. The create form is one for each
 * page. Each revoke belongs to one key, so its key has the key id. Each plan write belongs to one
 * account, so its key has the email address in lower case: two quick writes for one user wait.
 */
export function pendingKey(form: ApiKeyForm, id: string | number = ''): string {
	if (form === 'create') return 'create';
	if (form === 'plan') return `plan:${String(id).trim().toLowerCase()}`;
	return `${form}:${id}`;
}

/**
 * rawCreateInput builds the values that createSchema checks from the text of the create form. An
 * empty expiry leaves the key out, so the key does not expire. Any other text goes through Number:
 * a text that is not a number gives NaN, and the schema rejects it.
 */
export function rawCreateInput(
	name: string,
	scope: string,
	days: string
): { name: string; scope: string; expires_in_days?: number } {
	const input: { name: string; scope: string; expires_in_days?: number } = { name: name.trim(), scope };
	if (days.trim() !== '') input.expires_in_days = Number(days);
	return input;
}

interface Problem {
	detail?: string;
	errors?: { field?: string; message?: string }[];
}

const unavailable = 'The server is not available. Try again later.';
const serverError = 'Something went wrong on the server. Try again later.';

// call sends one request through observedFetch, so a 401 asks the session watch for a new read.
// It never throws: a transport failure is a 503 result, and a body that is not JSON is a 502
// result. No message holds a body, a token, or a header.
async function call<T>(
	fetch: typeof globalThis.fetch,
	method: string,
	path: `/api/${string}`,
	body?: unknown
): Promise<ApiKeyResult<T>> {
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
	} catch {
		return { ok: false, status: 503, errors: { fields: {}, form: unavailable } };
	}
	if (res.ok) {
		if (res.status === 204) return { ok: true, data: undefined as T };
		// Each answer with a body is a JSON object. Anything else is a broken answer, not data.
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
	if (status >= 500 && status !== 503) {
		return { ok: false, status, errors: { fields: {}, form: serverError } };
	}
	let problem: Problem | null = null;
	try {
		problem = (await res.json()) as Problem | null;
	} catch {
		// Not problem details: use the status text below.
	}
	const errors: ApiKeyErrors = { fields: {} };
	for (const e of Array.isArray(problem?.errors) ? problem.errors : []) {
		if (e?.field && e.message && !errors.fields[e.field]) errors.fields[e.field] = e.message;
	}
	if (Object.keys(errors.fields).length === 0) {
		errors.form = (typeof problem?.detail === 'string' && problem.detail) || `The request failed (${status}).`;
	}
	return { ok: false, status, errors };
}

// The API can answer null for an empty list. The pages loop over these lists.
function withLists<T extends { keys?: ApiKey[] | null }>(value: T): T & { keys: ApiKey[] } {
	return { ...value, keys: value.keys ?? [] };
}

/** listKeys reads the plan, the keys, and the 30-day usage of the signed-in user. Pass the fetch of the load. */
export async function listKeys(fetch: typeof globalThis.fetch): Promise<ApiKeyResult<KeysOverview>> {
	const result = await call<KeysOverview>(fetch, 'GET', '/api/me/keys');
	if (!result.ok) return result;
	return { ok: true, data: { ...withLists(result.data), usage: result.data.usage ?? [] } };
}

/**
 * createKey makes a key for the signed-in user. The token in the answer is the only time the secret
 * shows. The body holds only the fields of CreateKeyInput: the API rejects an unknown field.
 */
export function createKey(fetch: typeof globalThis.fetch, input: CreateKeyInput): Promise<ApiKeyResult<NewKey>> {
	const body: CreateKeyInput = { name: input.name, scope: input.scope };
	if (input.expires_in_days !== undefined) body.expires_in_days = input.expires_in_days;
	return call<NewKey>(fetch, 'POST', '/api/me/keys', body);
}

/** revokeKey revokes a key of the signed-in user. A key of another user is a 404. */
export function revokeKey(fetch: typeof globalThis.fetch, id: number): Promise<ApiKeyResult<void>> {
	return call<void>(fetch, 'DELETE', `/api/me/keys/${id}`);
}

/** listAccounts reads the plans and the accounts for the admin page. */
export async function listAccounts(fetch: typeof globalThis.fetch): Promise<ApiKeyResult<AccountsAdmin>> {
	const result = await call<AccountsAdmin>(fetch, 'GET', '/api/admin/apikeys');
	if (!result.ok) return result;
	return {
		ok: true,
		data: {
			...result.data,
			plans: result.data.plans ?? [],
			accounts: (result.data.accounts ?? []).map(withLists)
		}
	};
}

/** setPlan sets the plan of the account with this email address. */
export async function setPlan(fetch: typeof globalThis.fetch, email: string, plan: string): Promise<ApiKeyResult<Account>> {
	const result = await call<Account>(fetch, 'PUT', `/api/admin/apikeys/users/${encodeURIComponent(email)}/plan`, { plan });
	if (!result.ok) return result;
	return { ok: true, data: withLists(result.data) };
}

/** adminRevokeKey revokes a key of any user. */
export function adminRevokeKey(fetch: typeof globalThis.fetch, id: number): Promise<ApiKeyResult<void>> {
	return call<void>(fetch, 'DELETE', `/api/admin/apikeys/keys/${id}`);
}
