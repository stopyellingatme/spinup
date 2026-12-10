// Managed by spinup: `spinup upgrade` keeps this file current.
// The billing pages of embed mode call the billing endpoints of the Go API from the browser with
// these helpers (ADR 0032, ADR 0039 section 11.4). The Go API checks the session on every call.
import { observedFetch } from '#lib/session-watch.js';

/** BILLING_DEP is the dependency key of the billing reads. A sync invalidates it. */
export const BILLING_DEP = 'app:billing';

/**
 * BillingSummary describes the entitlement of the active tenant. can_manage is true when the
 * signed-in user holds the admin role in that tenant. Only that user can subscribe, open the
 * portal, or sync. The Go API checks the role again on each of these calls.
 */
export interface BillingSummary {
	plan: string;
	features: string[];
	status: string;
	current_period_end: string | null;
	cancel_at_period_end: boolean;
	has_customer: boolean;
	can_manage: boolean;
}

/** BillingPrice describes a Stripe price with a declared lookup key. */
export interface BillingPrice {
	lookup_key: string;
	currency: string;
	unit_amount: number;
	interval: string;
	interval_count: number;
	usage_type: string;
	product_name: string;
}

/** BillingPlan describes a plan and its available prices. */
export interface BillingPlan {
	name: string;
	features: string[];
	prices: BillingPrice[];
}

/** BillingErrors holds the field messages and the message for the form. */
export interface BillingErrors {
	fields: Record<string, string>;
	form?: string;
}

/** BillingResult holds the API answer or its status and messages. */
export type BillingResult<T> = { ok: true; data: T } | { ok: false; status: number; errors: BillingErrors };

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
): Promise<BillingResult<T>> {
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
		// Each answer of the billing endpoints is a JSON object. Anything else is a broken answer.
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
	const errors: BillingErrors = { fields: {} };
	for (const e of Array.isArray(problem?.errors) ? problem.errors : []) {
		if (e?.field && e.message && !errors.fields[e.field]) errors.fields[e.field] = e.message;
	}
	if (Object.keys(errors.fields).length === 0) {
		errors.form = (typeof problem?.detail === 'string' && problem.detail) || `The request failed (${status}).`;
	}
	return { ok: false, status, errors };
}

// The API can answer null for an empty list. The pages loop over these lists. A missing can_manage
// shows no billing action.
function withFeatures(summary: BillingSummary): BillingSummary {
	return { ...summary, features: summary.features ?? [], can_manage: summary.can_manage === true };
}

/** getBilling reads the entitlement of the active tenant. Pass the fetch of the load. */
export async function getBilling(fetch: typeof globalThis.fetch): Promise<BillingResult<BillingSummary>> {
	const result = await call<BillingSummary>(fetch, 'GET', '/api/me/billing');
	return result.ok ? { ok: true, data: withFeatures(result.data) } : result;
}

/** listPlans reads the public catalog and normalizes empty lists. */
export async function listPlans(fetch: typeof globalThis.fetch): Promise<BillingResult<{ plans: BillingPlan[] }>> {
	const result = await call<{ plans: BillingPlan[] }>(fetch, 'GET', '/api/billing/plans');
	if (!result.ok) return result;
	return {
		ok: true,
		data: {
			plans: (result.data.plans ?? []).map((plan) => ({
				...plan,
				features: plan.features ?? [],
				prices: plan.prices ?? []
			}))
		}
	};
}

/**
 * checkout creates a hosted Checkout session. The price is the lookup key of a plan price, never a
 * plan name. The body holds only this field: the API rejects an unknown field.
 */
export function checkout(fetch: typeof globalThis.fetch, price: string): Promise<BillingResult<{ url: string }>> {
	return call<{ url: string }>(fetch, 'POST', '/api/me/billing/checkout', { price });
}

/** portal creates a hosted Customer Portal session. A tenant with no billing account gets a 409. */
export function portal(fetch: typeof globalThis.fetch): Promise<BillingResult<{ url: string }>> {
	return call<{ url: string }>(fetch, 'POST', '/api/me/billing/portal');
}

/** syncBilling refreshes the entitlement after Checkout returns with a session id. */
export async function syncBilling(fetch: typeof globalThis.fetch, sessionID: string): Promise<BillingResult<BillingSummary>> {
	const result = await call<BillingSummary>(fetch, 'POST', '/api/me/billing/sync', { session_id: sessionID });
	return result.ok ? { ok: true, data: withFeatures(result.data) } : result;
}

/**
 * loadBilling reads the entitlement for the root load. It never throws. On any failure it warns
 * once and gives null, so the pages show no paid feature.
 */
export async function loadBilling(fetch: typeof globalThis.fetch): Promise<BillingSummary | null> {
	const result = await getBilling(fetch);
	if (result.ok) return result.data;
	console.warn('billing: the account cannot be read');
	return null;
}

/**
 * redirectTo opens a hosted Stripe page. It accepts only an https: or http: address. A bad address
 * or another scheme gives false, and the page shows an error. It never throws.
 */
export function redirectTo(url: string): boolean {
	let parsed: URL;
	try {
		parsed = new URL(url);
	} catch {
		return false;
	}
	if (parsed.protocol !== 'https:' && parsed.protocol !== 'http:') return false;
	window.location.assign(parsed.href);
	return true;
}
