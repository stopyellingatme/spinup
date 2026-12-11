import { expect, test } from '@playwright/test';
import { baseURL, createTodo, register, todoID, uniqueEmail } from '../helpers';

// The history page of an audited resource in embed mode (ADR 0039 section 11.5). run.sh generates
// the todo resource with --audit. The Go API filters the events by the active tenant.

test('the item page links to the history, and the history lists the create and the edit', async ({ page }) => {
	const email = uniqueEmail('audit-owner');
	await register(page, email);
	await createTodo(page, 'Audited row');
	const id = todoID(page.url());

	await page.goto(`/todos/${id}/edit`);
	await page.getByLabel('Title').fill('Audited row, edited');
	await page.getByRole('button', { name: /^Save/ }).click();
	await expect(page).toHaveURL(`${baseURL}/todos/${id}`);
	await expect(page.getByRole('heading', { name: 'Audited row, edited', level: 1 })).toBeVisible();

	await page.getByRole('link', { name: 'History', exact: true }).click();
	await expect(page).toHaveURL(`${baseURL}/todos/${id}/history`);
	await expect(page.getByRole('heading', { name: `History of todo #${id}`, level: 1 })).toBeVisible();
	const events = page.getByRole('list', { name: 'History', exact: true }).locator(':scope > li');
	await expect(events).toHaveCount(2);
	// The newest event comes first.
	await expect(events.nth(0)).toContainText(email);
	await expect(events.nth(0)).toContainText('update');
	await expect(events.nth(0)).toContainText('Audited row, edited');
	await expect(events.nth(1)).toContainText(email);
	await expect(events.nth(1)).toContainText('create');
});

test('a user in another tenant sees no history of the record', async ({ browser, page }) => {
	const owner = uniqueEmail('audit-first');
	await register(page, owner);
	await createTodo(page, 'Private history');
	const id = todoID(page.url());

	const other = await browser.newContext();
	const visitor = await other.newPage();
	await register(visitor, uniqueEmail('audit-second'));
	const historyRead = visitor.waitForResponse(
		(response) => response.request().method() === 'GET' && new URL(response.url()).pathname === `/api/todos/${id}/history`
	);
	await visitor.goto(`/todos/${id}/history`);
	expect((await historyRead).status()).toBe(404);
	await expect(visitor.getByRole('heading', { name: 'Page not found', level: 1 })).toBeVisible();
	await expect(visitor.getByText('Cannot read history. Try: retry the request.')).toBeVisible();
	await expect(visitor.getByRole('heading', { name: `History of todo #${id}`, level: 1 })).toHaveCount(0);
	await expect(visitor.getByRole('list', { name: 'History', exact: true })).toHaveCount(0);
	await expect(visitor.getByText(owner)).toHaveCount(0);
	await expect(visitor.getByText('Private history')).toHaveCount(0);
	await other.close();
});

test('the History link of the item page points to the history page of the record', async ({ page }) => {
	await register(page, uniqueEmail('audit-link'));
	await createTodo(page, 'Linked row');
	const id = todoID(page.url());
	await expect(page.getByRole('link', { name: 'History', exact: true })).toHaveAttribute('href', `/todos/${id}/history`);
});
