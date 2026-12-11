import { expect, test, type Page } from '@playwright/test';
import { adminEmail, baseURL, openSignOut, register, signIn, uniqueEmail, watchCSP } from '../helpers';

// The embed shell with the module pages (ADR 0039 section 11.7). The user menu lists the links
// under Account in this order: Tenants, Audit trail, API keys, API plans, Billing.
// Only an operator sees Tenants, Audit trail, and API plans.

/** menuItems opens the user menu and returns the text of each item in order. */
async function menuItems(page: Page, email: string): Promise<string[]> {
	await expect(page.getByRole('menuitem')).toHaveCount(0);
	await (await openSignOut(page, email)).waitFor();
	return (await page.getByRole('menuitem').allInnerTexts()).map((text) => text.trim());
}

/** openFromMenu opens the user menu and follows the link with the label. */
async function openFromMenu(page: Page, email: string, label: string): Promise<void> {
	// A menu that still closes can take the click. Wait until no item is left.
	await expect(page.getByRole('menuitem')).toHaveCount(0);
	await (await openSignOut(page, email)).waitFor();
	await page.getByRole('menuitem', { name: label, exact: true }).click();
}

test('a user has the API keys and Billing links, and no API plans link', async ({ page }) => {
	const violations = await watchCSP(page);
	const email = uniqueEmail('shell-user');
	await register(page, email);
	expect(await menuItems(page, email)).toEqual(['Account', 'API keys', 'Billing', 'Sign out']);
	await expect(page.getByRole('menuitem', { name: 'API plans' })).toHaveCount(0);
	await page.keyboard.press('Escape');

	await openFromMenu(page, email, 'API keys');
	await expect(page).toHaveURL(`${baseURL}/settings/api-keys`);
	await expect(page.getByRole('heading', { name: 'API keys', level: 1 })).toBeVisible();
	expect(await violations()).toEqual([]);

	await openFromMenu(page, email, 'Billing');
	await expect(page).toHaveURL(`${baseURL}/settings/billing`);
	await expect(page.getByRole('heading', { name: 'Billing', level: 1 })).toBeVisible();
	expect(await violations()).toEqual([]);
});

test('an operator has the tenant, audit, key, plan, and billing links, and each opens its page', async ({
	page
}) => {
	expect(adminEmail, 'run.sh sets E2E_ADMIN_EMAIL in the module fixture').not.toBe('');
	const violations = await watchCSP(page);
	await signIn(page, adminEmail);
	expect(await menuItems(page, adminEmail)).toEqual([
		'Account',
		'Tenants',
		'Audit trail',
		'API keys',
		'API plans',
		'Billing',
		'Sign out'
	]);
	await page.keyboard.press('Escape');

	const pages = [
		{ label: 'Tenants', path: '/admin/tenants', heading: 'Tenants' },
		{ label: 'Audit trail', path: '/admin/audit', heading: 'Audit trail' },
		{ label: 'API keys', path: '/settings/api-keys', heading: 'API keys' },
		{ label: 'API plans', path: '/admin/apikeys', heading: 'API plans' },
		{ label: 'Billing', path: '/settings/billing', heading: 'Billing' }
	];
	for (const target of pages) {
		await openFromMenu(page, adminEmail, target.label);
		await expect(page).toHaveURL(`${baseURL}${target.path}`);
		await expect(page.getByRole('heading', { name: target.heading, level: 1 })).toBeVisible();
		expect(await violations(), `the CSP violations of ${target.path}`).toEqual([]);
	}

	// A document load of each page also runs with no violation.
	for (const target of pages) {
		await page.goto(target.path);
		await expect(page.getByRole('heading', { name: target.heading, level: 1 })).toBeVisible();
		expect(await violations(), `the CSP violations of ${target.path} after a load`).toEqual([]);
	}
});

test('a key name with markup stays text on the key page', async ({ page }) => {
	// ADR 0036 section 3.1. If a view renders the name as HTML, the image fails to load and its
	// handler sets window.__xss. A safe view shows the name as literal text.
	const name = '<img src=x onerror="window.__xss=1">';
	const violations = await watchCSP(page);
	const dialogs: string[] = [];
	page.on('dialog', (dialog) => {
		dialogs.push(`${dialog.type()}: ${dialog.message()}`);
		void dialog.dismiss();
	});

	await register(page, uniqueEmail('shell-xss'));
	await page.goto('/settings/api-keys');
	const form = page.locator('form').filter({ has: page.getByRole('button', { name: 'Create key' }) });
	await form.getByLabel('Name').fill(name);
	await form.getByRole('button', { name: 'Create key' }).click();
	await expect(page.getByText(`Key “${name}” is ready`)).toBeVisible();

	const expectSafe = async () => {
		await expect(page.getByRole('cell', { name, exact: true })).toBeVisible();
		await expect(page.locator('img[src="x"]')).toHaveCount(0);
		expect(await page.evaluate(() => (window as unknown as { __xss?: unknown }).__xss)).toBeUndefined();
		expect(dialogs).toEqual([]);
		expect(await violations()).toEqual([]);
	};
	await expectSafe();

	// The revoke dialog names the key too. Cancel keeps the key.
	await page.getByRole('button', { name: `Revoke the key ${name}` }).click();
	const dialog = page.getByRole('alertdialog');
	await expect(dialog).toContainText(`The key “${name}” stops working at once.`);
	await expectSafe();
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	await expect(dialog).toHaveCount(0);

	// A document load reads the list from the API again.
	await page.reload();
	await expectSafe();
});
