import { expect, test, type Page } from '@playwright/test';
import { baseURL, register, uniqueEmail } from '../helpers';

// The billing pages of embed mode (ADR 0039 section 11.4). The fixture has no Stripe key, so the
// spec mocks each Stripe-bound route of the Go API with page.route. The app gate
// app_gate_embed_modules.txtar runs the flow against the Stripe fake.

/** The plans answer of the mock: one plan with one licensed price. */
const plans = {
	plans: [
		{
			name: 'pro',
			features: ['basic', 'export'],
			prices: [
				{
					lookup_key: 'pro_monthly',
					currency: 'usd',
					unit_amount: 1500,
					interval: 'month',
					interval_count: 1,
					usage_type: 'licensed',
					product_name: 'Pro subscription'
				}
			]
		}
	]
};

/** A billing summary for an admin of a subscribed tenant. */
const summary = {
	plan: 'pro',
	features: ['basic', 'export'],
	status: 'active',
	current_period_end: null,
	cancel_at_period_end: false,
	has_customer: true,
	can_manage: true
};

/** A problem document of a Stripe failure that a retry can fix. */
const unavailable = {
	type: 'about:blank',
	title: 'Service Unavailable',
	status: 503,
	detail: 'Stripe did not answer. Try: retry the sync.'
};

/** mockPlans answers GET /api/billing/plans with the mock catalog. */
async function mockPlans(page: Page): Promise<void> {
	await page.route(
		(url) => url.pathname === '/api/billing/plans',
		(route) => (route.request().method() === 'GET' ? route.fulfill({ json: plans }) : route.fallback())
	);
}

/** stripePage answers each request to the host with a small page and records its address. */
async function stripePage(page: Page, host: string): Promise<string[]> {
	const visits: string[] = [];
	await page.route(
		(url) => url.hostname === host,
		(route) => {
			visits.push(route.request().url());
			return route.fulfill({ status: 200, contentType: 'text/html', body: '<!doctype html><title>Stripe</title><p>Stripe</p>' });
		}
	);
	return visits;
}

/**
 * mockSync answers POST /api/me/billing/sync with the statuses in order (the last one repeats). It
 * returns the bodies of the requests.
 */
async function mockSync(page: Page, statuses: number[]): Promise<string[]> {
	const bodies: string[] = [];
	await page.route(
		(url) => url.pathname === '/api/me/billing/sync',
		(route) => {
			if (route.request().method() !== 'POST') return route.fallback();
			bodies.push(route.request().postData() ?? '');
			const status = statuses[Math.min(bodies.length, statuses.length) - 1];
			if (status === 200) return route.fulfill({ json: summary });
			return route.fulfill({ status, contentType: 'application/problem+json', body: JSON.stringify(unavailable) });
		}
	);
	return bodies;
}

/** settled ends after a later request of the page, so the page sent each request of its mount. */
async function settled(page: Page): Promise<void> {
	await expect(page.getByRole('heading', { name: 'Billing', level: 1 })).toBeVisible();
	await page.evaluate(() => fetch('/api/session').then((r) => r.status));
}

test('the pricing page shows the plan and a sign-in link to a visitor', async ({ page }) => {
	await mockPlans(page);
	await page.goto('/pricing');
	await expect(page.getByRole('heading', { name: 'Pricing', level: 1 })).toBeVisible();
	await expect(page.getByText('pro', { exact: true })).toBeVisible();
	await expect(page.getByText('Pro subscription')).toBeVisible();
	const signIn = page.getByRole('link', { name: 'Sign in to subscribe' });
	await expect(signIn).toHaveAttribute('href', '/login?redirectTo=%2Fpricing');
	await expect(page.getByRole('button', { name: 'Subscribe to pro' })).toHaveCount(0);
});

test('a subscribe sends the lookup key and opens the Checkout address', async ({ page }) => {
	await register(page, uniqueEmail('billing-checkout'));
	await mockPlans(page);
	const bodies: string[] = [];
	await page.route(
		(url) => url.pathname === '/api/me/billing/checkout',
		(route) => {
			if (route.request().method() !== 'POST') return route.fallback();
			bodies.push(route.request().postData() ?? '');
			return route.fulfill({ json: { url: 'https://checkout.stripe.test/c/pay' } });
		}
	);
	const visits = await stripePage(page, 'checkout.stripe.test');

	await page.goto('/pricing');
	await page.getByRole('button', { name: 'Subscribe to pro' }).click();
	await expect(page).toHaveURL('https://checkout.stripe.test/c/pay');
	expect(bodies).toEqual(['{"price":"pro_monthly"}']);
	expect(visits).toEqual(['https://checkout.stripe.test/c/pay']);
});

test('a Checkout return syncs one time and cleans the address', async ({ page }) => {
	await register(page, uniqueEmail('billing-sync'));
	const bodies = await mockSync(page, [200]);

	await page.goto('/settings/billing?session_id=cs_test_1');
	await expect(page).toHaveURL(`${baseURL}/settings/billing`);
	expect(bodies).toEqual(['{"session_id":"cs_test_1"}']);

	// A reload of the clean address sends no second sync.
	await page.reload();
	await settled(page);
	expect(page.url()).toBe(`${baseURL}/settings/billing`);
	expect(bodies).toHaveLength(1);
});

test('an empty session id sends no sync and leaves the address', async ({ page }) => {
	await register(page, uniqueEmail('billing-empty'));
	const bodies = await mockSync(page, [200]);

	await page.goto('/settings/billing?session_id=');
	await expect(page).toHaveURL(`${baseURL}/settings/billing`);
	await settled(page);
	expect(bodies).toEqual([]);
});

test('a sync that answers 503 keeps the address, and Try again syncs again', async ({ page }) => {
	await register(page, uniqueEmail('billing-retry'));
	const bodies = await mockSync(page, [503, 200]);

	await page.goto('/settings/billing?session_id=cs_test_5');
	await expect(page.getByRole('alert').filter({ hasText: unavailable.detail })).toBeVisible();
	expect(page.url()).toBe(`${baseURL}/settings/billing?session_id=cs_test_5`);
	expect(bodies).toHaveLength(1);

	await page.getByRole('button', { name: 'Try again' }).click();
	await expect(page).toHaveURL(`${baseURL}/settings/billing`);
	expect(bodies).toEqual(['{"session_id":"cs_test_5"}', '{"session_id":"cs_test_5"}']);
	await expect(page.getByText(unavailable.detail)).toHaveCount(0);
});

test('a sync that answers 503 posts once more after a reload of the kept address', async ({ page }) => {
	await register(page, uniqueEmail('billing-reload'));
	const bodies = await mockSync(page, [503, 200]);

	await page.goto('/settings/billing?session_id=cs_test_6');
	await expect(page.getByRole('button', { name: 'Try again' })).toBeVisible();
	expect(page.url()).toBe(`${baseURL}/settings/billing?session_id=cs_test_6`);
	expect(bodies).toHaveLength(1);

	await page.reload();
	await expect(page).toHaveURL(`${baseURL}/settings/billing`);
	await settled(page);
	expect(bodies).toEqual(['{"session_id":"cs_test_6"}', '{"session_id":"cs_test_6"}']);
});

test('without a Stripe key the pricing page shows the reason, and the billing page the default plan', async ({
	page
}) => {
	await register(page, uniqueEmail('billing-off'));
	await page.goto('/pricing');
	await expect(page.getByText(/Billing is not configured/)).toBeVisible();

	await page.goto('/settings/billing');
	await expect(page.getByRole('heading', { name: 'Billing', level: 1 })).toBeVisible();
	await expect(page.getByRole('main').getByText('free', { exact: true })).toBeVisible();
	await expect(page.getByRole('link', { name: 'Upgrade' })).toHaveAttribute('href', '/pricing');
	await expect(page.getByRole('button', { name: 'Manage billing' })).toHaveCount(0);
});

test('an admin of a subscribed tenant opens the Customer Portal', async ({ page }) => {
	await register(page, uniqueEmail('billing-portal'));
	await page.route(
		(url) => url.pathname === '/api/me/billing',
		(route) => (route.request().method() === 'GET' ? route.fulfill({ json: summary }) : route.fallback())
	);
	let portals = 0;
	await page.route(
		(url) => url.pathname === '/api/me/billing/portal',
		(route) => {
			if (route.request().method() !== 'POST') return route.fallback();
			portals += 1;
			return route.fulfill({ json: { url: 'https://billing.stripe.test/p/session/test_1' } });
		}
	);
	const visits = await stripePage(page, 'billing.stripe.test');

	await page.goto('/settings/billing');
	await expect(page.getByRole('main').getByText('pro', { exact: true })).toBeVisible();
	await page.getByRole('button', { name: 'Manage billing' }).click();
	await expect(page).toHaveURL('https://billing.stripe.test/p/session/test_1');
	expect(portals).toBe(1);
	expect(visits).toEqual(['https://billing.stripe.test/p/session/test_1']);
});
