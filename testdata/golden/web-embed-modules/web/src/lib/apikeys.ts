// Managed by spinup: `spinup upgrade` keeps this file current.
// The key pages of embed mode call the key endpoints of the Go API from the browser with these
// helpers (ADR 0030, ADR 0039 section 11.3). A key belongs to the active tenant and has its own
// role (ADR 0043 section 9). The Go API checks the session, the tenant, and the operator mark on
// every call.
import { observedFetch } from '#lib/session-watch.js';

/** APIKEYS_DEP is the dependency key of the keys load. A create or a revoke invalidates it. */
export const APIKEYS_DEP = 'app:apikeys';

/** ADMIN_APIKEYS_DEP is the dependency key of the admin load. A plan change or a revoke invalidates it. */
export const ADMIN_APIKEYS_DEP = 'app:admin-apikeys';

/** The scope of a key: read allows GET and HEAD, write allows all methods. */
export type KeyScope = 'read' | 'write';

/**
 * ApiKey is one key without its secret. Dates are RFC 3339 strings. The role is the role of the key
 * in its tenant. It never changes. maker_email is the account that made the key.
 */
export interface ApiKey {
	id: number;
	name: string;
	scope: KeyScope;
	role: string;
	maker_email?: string;
	display: string;
	created_at: string;
	last_used_at: string | null;
	expires_at: string | null;
}

/** TenantKey is one key of GET /api/me/keys. mine is true for a key that the caller made. */
export interface TenantKey extends ApiKey {
	mine: boolean;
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

/**
 * KeysOverview is the answer of GET /api/me/keys for the active tenant. The plan, today, and
 * max_keys count for the tenant. A member sees the own keys. A member with the admin role sees each
 * key of the tenant. assignable_roles are the roles that the caller can give a new key, the highest
 * first.
 */
export interface KeysOverview {
	plan: Plan;
	max_keys: number;
	today: number;
	keys: TenantKey[];
	usage: UsageDay[];
	assignable_roles: string[];
}

/** NewKey is the answer of POST /api/me/keys. The token is shown once. */
export interface NewKey {
	key: TenantKey;
	token: string;
}

/**
 * CreateKeyInput is the body of a key create. Leave expires_in_days out for a key that does not
 * expire. Leave role out for a key with the role of the caller.
 */
export interface CreateKeyInput {
	name: string;
	scope: KeyScope;
	expires_in_days?: number;
	role?: string;
}

/** Account is one tenant with its plan, its use today, and its keys. */
export interface Account {
	tenant_id: number;
	name: string;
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
 * tenant, so its key has the tenant id: two quick writes for one tenant wait.
 */
export function pendingKey(form: ApiKeyForm, id: string | number = ''): string {
	if (form === 'create') return 'create';
	if (form === 'plan') return `plan:${String(id).trim()}`;
	return `${form}:${id}`;
}

/** RawCreateInput holds the values of the create form before createSchema checks them. */
export interface RawCreateInput {
	name: string;
	scope: string;
	expires_in_days?: number;
	role?: string;
}

/**
 * rawCreateInput builds the values that createSchema checks from the text of the create form. An
 * empty expiry leaves the key out, so the key does not expire. Any other text goes through Number:
 * a text that is not a number gives NaN, and the schema rejects it. An empty role leaves the role
 * out, so the key gets the role of the caller.
 */
export function rawCreateInput(name: string, scope: string, days: string, role = ''): RawCreateInput {
	const input: RawCreateInput = { name: name.trim(), scope };
	if (days.trim() !== '') input.expires_in_days = Number(days);
	if (role.trim() !== '') input.role = role.trim();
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

/**
 * listKeys reads the plan, the keys, and the 30-day usage of the active tenant. Pass the fetch of
 * the load.
 */
export async function listKeys(fetch: typeof globalThis.fetch): Promise<ApiKeyResult<KeysOverview>> {
	const result = await call<KeysOverview>(fetch, 'GET', '/api/me/keys');
	if (!result.ok) return result;
	return {
		ok: true,
		data: {
			...withLists(result.data),
			usage: result.data.usage ?? [],
			assignable_roles: result.data.assignable_roles ?? []
		}
	};
}

/**
 * createKey makes a key in the active tenant. The token in the answer is the only time the secret
 * shows. The body holds only the fields of CreateKeyInput: the API rejects an unknown field.
 */
export function createKey(fetch: typeof globalThis.fetch, input: CreateKeyInput): Promise<ApiKeyResult<NewKey>> {
	const body: CreateKeyInput = { name: input.name, scope: input.scope };
	if (input.expires_in_days !== undefined) body.expires_in_days = input.expires_in_days;
	if (input.role) body.role = input.role;
	return call<NewKey>(fetch, 'POST', '/api/me/keys', body);
}

/**
 * revokeKey revokes a key of the active tenant. The maker revokes an own key. A member with the
 * admin role revokes each key of the tenant. Any other key is a 404.
 */
export function revokeKey(fetch: typeof globalThis.fetch, id: number): Promise<ApiKeyResult<void>> {
	return call<void>(fetch, 'DELETE', `/api/me/keys/${id}`);
}

/** listAccounts reads the plans and the account of each tenant for the admin page. */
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

/** setPlan sets the plan of the tenant with this id. */
export async function setPlan(fetch: typeof globalThis.fetch, tenantId: number, plan: string): Promise<ApiKeyResult<Account>> {
	const result = await call<Account>(fetch, 'PUT', `/api/admin/apikeys/tenants/${tenantId}/plan`, { plan });
	if (!result.ok) return result;
	return { ok: true, data: withLists(result.data) };
}

/** adminRevokeKey revokes a key of any tenant. */
export function adminRevokeKey(fetch: typeof globalThis.fetch, id: number): Promise<ApiKeyResult<void>> {
	return call<void>(fetch, 'DELETE', `/api/admin/apikeys/keys/${id}`);
}
