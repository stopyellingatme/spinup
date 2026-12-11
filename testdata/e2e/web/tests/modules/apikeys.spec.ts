import { expect, test, type Page } from '@playwright/test';
import {
	adminEmail,
	apiURL,
	baseURL,
	clientNavigate,
	documentMarked,
	markDocument,
	messages,
	register,
	signIn,
	uniqueEmail
} from '../helpers';

// The key pages of embed mode (ADR 0039 section 11.3). run.sh declares [apikeys] prefix = "gate",
// so each token starts with gate. The spec assumes no other part of the token format.

/** createKey fills in the create form and returns the token of the token card. */
async function createKey(page: Page, name: string, days = ''): Promise<string> {
	const form = page.locator('form').filter({ has: page.getByRole('button', { name: 'Create key' }) });
	await form.getByLabel('Name').fill(name);
	await form.getByLabel('Scope').selectOption('read');
	await form.getByLabel('Expires after (days, optional)').fill(days);
	await form.getByRole('button', { name: 'Create key' }).click();
	await expect(page.getByText(`Key “${name}” is ready`)).toBeVisible();
	return page.getByTestId('new-key-token').inputValue();
}

/** expectToken checks only the parts of the format that the fixture fixes. */
function expectToken(token: string): void {
	expect(token.startsWith('gate'), 'the token starts with the prefix of the fixture').toBe(true);
	expect(token).toMatch(/^\S+$/);
	expect(token.length).toBeGreaterThanOrEqual(20);
}

/** keyRow returns the row of the key table with the name. */
function keyRow(page: Page, name: string) {
	return page.getByRole('row').filter({ has: page.getByRole('cell', { name, exact: true }) });
}

/** isKeyCreate matches the create request of the settings page. */
function isKeyCreate(method: string, url: string): boolean {
	return method === 'POST' && new URL(url).pathname === '/api/me/keys';
}

test('a signed-out visit to the key page goes to sign-in with the return path', async ({ page }) => {
	await page.goto('/settings/api-keys');
	await expect(page).toHaveURL(`${baseURL}/login?redirectTo=%2Fsettings%2Fapi-keys`);
	await expect(page.getByRole('button', { name: 'Sign in' })).toBeVisible();
});

test('a new token shows once, stays out of the address and the storage, and works as a Bearer key', async ({
	page,
	request
}) => {
	const email = uniqueEmail('keys-create');
	await register(page, email);
	await page.goto('/settings/api-keys');
	await expect(page.getByRole('heading', { name: 'API keys', level: 1 })).toBeVisible();
	await expect(page.getByText('You have no keys. Create one below.')).toBeVisible();

	const token = await createKey(page, 'Build server');
	expectToken(token);
	expect(page.url()).not.toContain(token);
	const stored = await page.evaluate(() => {
		const all: string[] = [];
		for (const storage of [localStorage, sessionStorage]) {
			for (let i = 0; i < storage.length; i++) {
				const key = storage.key(i) ?? '';
				all.push(key, storage.getItem(key) ?? '');
			}
		}
		return all.join('\n');
	});
	expect(stored).not.toContain(token);
	await expect(keyRow(page, 'Build server')).toHaveCount(1);
	await expect(page.getByText(/^1 of \d+ keys of this tenant\./)).toBeVisible();

	// The token works. The request context of the test has no session cookie.
	const res = await request.get(`${apiURL}/api/session`, { headers: { Authorization: `Bearer ${token}` } });
	expect(res.status()).toBe(200);
	expect(((await res.json()) as { user: { email: string } }).user.email).toBe('');

	// A reload starts a new component: the token card is gone, the key stays in the list.
	await page.reload();
	await expect(keyRow(page, 'Build server')).toHaveCount(1);
	await expect(page.getByTestId('new-key-token')).toHaveCount(0);
	await expect(page.getByText(token)).toHaveCount(0);
});

test('the token card clears on a client navigation away and back', async ({ page }) => {
	await register(page, uniqueEmail('keys-nav'));
	await page.goto('/settings/api-keys');
	await createKey(page, 'Short lived card');
	await markDocument(page);

	await clientNavigate(page, '/');
	await expect(page).not.toHaveURL(/\/settings\/api-keys/);
	await clientNavigate(page, '/settings/api-keys');
	await expect(page).toHaveURL(`${baseURL}/settings/api-keys`);
	await expect(keyRow(page, 'Short lived card')).toHaveCount(1);
	await expect(page.getByTestId('new-key-token')).toHaveCount(0);
	// Both navigations ran in the router: the document is the same.
	expect(await documentMarked(page)).toBe(true);
});

test('the expiry is optional, a number of days sets a date, and a bad value sends no request', async ({ page }) => {
	await register(page, uniqueEmail('keys-expiry'));
	await page.goto('/settings/api-keys');

	// An empty expiry: the body has no expires_in_days, and the API creates the key.
	let request = page.waitForRequest((r) => isKeyCreate(r.method(), r.url()));
	await createKey(page, 'No expiry');
	let sent = await request;
	expect(sent.postDataJSON()).toEqual({ name: 'No expiry', scope: 'read' });
	expect((await sent.response())?.status()).toBe(201);
	// The columns: Name, Scope, Role, Made by, Key, Created, Last used, Expires.
	await expect(keyRow(page, 'No expiry').getByRole('cell').nth(7)).toHaveText('does not expire');

	// 30 days: the body holds the number, and the key has an expiry date.
	request = page.waitForRequest((r) => isKeyCreate(r.method(), r.url()));
	await createKey(page, 'Thirty days', '30');
	sent = await request;
	expect(sent.postDataJSON()).toEqual({ name: 'Thirty days', scope: 'read', expires_in_days: 30 });
	expect((await sent.response())?.status()).toBe(201);
	await expect(keyRow(page, 'Thirty days').getByRole('cell').nth(7)).toHaveText(/^\d{4}-\d{2}-\d{2} \d{2}:\d{2} UTC$/);

	// A bad value sends no request. The expiry input has type="number" with min, max, and step, and
	// the form has no novalidate: the browser keeps text such as abc out of the input, and its own
	// check stops a submit with 0. With the browser check off, the zod schema shows its message.
	const creates: string[] = [];
	page.on('request', (r) => {
		if (isKeyCreate(r.method(), r.url())) creates.push(r.url());
	});
	const form = page.locator('form').filter({ has: page.getByRole('button', { name: 'Create key' }) });
	const days = form.getByLabel('Expires after (days, optional)');
	await form.getByLabel('Name').fill('Bad expiry');
	await days.fill('0');
	await form.getByRole('button', { name: 'Create key' }).click();
	expect(await days.evaluate((input) => (input as HTMLInputElement).validity.rangeUnderflow)).toBe(true);

	await form.evaluate((element) => {
		(element as HTMLFormElement).noValidate = true;
	});
	await form.getByRole('button', { name: 'Create key' }).click();
	await expect(days).toHaveAttribute('aria-invalid', 'true');
	await expect(days.locator('..').getByText('Use a whole number from 1 to 365.')).toBeVisible();
	await expect(keyRow(page, 'Bad expiry')).toHaveCount(0);
	await expect(page.getByText(/^2 of \d+ keys of this tenant\./)).toBeVisible();
	expect(creates).toEqual([]);
});

test('a revoked key leaves the list and stops working', async ({ page, request }) => {
	await register(page, uniqueEmail('keys-revoke'));
	await page.goto('/settings/api-keys');
	const token = await createKey(page, 'To revoke');
	const auth = { headers: { Authorization: `Bearer ${token}` } };
	expect((await request.get(`${apiURL}/api/session`, auth)).status()).toBe(200);

	await page.getByRole('button', { name: 'Revoke the key To revoke' }).click();
	const dialog = page.getByRole('alertdialog');
	await expect(dialog.getByText('Revoke this key?')).toBeVisible();
	await dialog.getByRole('button', { name: 'Revoke', exact: true }).click();
	await expect(page.getByText('Key revoked.')).toBeVisible();
	await expect(keyRow(page, 'To revoke')).toHaveCount(0);
	await expect(page.getByText('You have no keys. Create one below.')).toBeVisible();

	expect((await request.get(`${apiURL}/api/session`, auth)).status()).toBe(401);
});

test('only an operator opens the plans page, and the operator sets the plan of an account', async ({ browser, page }) => {
	expect(adminEmail, 'run.sh sets E2E_ADMIN_EMAIL in the module fixture').not.toBe('');
	const target = uniqueEmail('keys-plan');
	const other = await browser.newContext();
	const visitor = await other.newPage();
	await register(visitor, target);
	// A user without the operator mark gets the access error. The guard runs before the admin read.
	const reads: string[] = [];
	visitor.on('request', (r) => {
		if (new URL(r.url()).pathname === '/api/admin/apikeys') reads.push(r.method());
	});
	await visitor.goto('/admin/apikeys');
	await expect(visitor.getByRole('heading', { name: 'Access denied' })).toBeVisible();
	await expect(visitor.getByText(messages.operatorDenied)).toBeVisible();
	expect(reads).toEqual([]);
	await other.close();

	await signIn(page, adminEmail);
	await page.goto('/admin/apikeys');
	await expect(page.getByRole('heading', { name: 'API plans', level: 1 })).toBeVisible();
	const form = page.locator('form').filter({ has: page.getByRole('button', { name: 'Save plan' }) });
	const tenantValue = await form.locator('#plan-tenant option', { hasText: target }).getAttribute('value');
	await form.getByLabel('Tenant').selectOption(tenantValue ?? '');
	await form.getByLabel('Plan').selectOption('pro');
	await form.getByRole('button', { name: 'Save plan' }).click();
	await expect(page.getByText('Plan saved.')).toBeVisible();
	// The account list shows the account with its new plan.
	const account = page.locator('span.font-medium', { hasText: target }).locator('..');
	await expect(account).toContainText('Plan pro');
});
