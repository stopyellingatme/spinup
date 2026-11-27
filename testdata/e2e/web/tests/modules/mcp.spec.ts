import { expect, test } from '@playwright/test';
import { apiURL, baseURL, password, uniqueEmail } from '../helpers';

// The MCP endpoint of embed mode (ADR 0039 section 11.6). The module has no page. The Go mux
// answers both paths, so the SPA fallback of app.WithSPA never serves index.html for them.

const metadataPath = '/.well-known/oauth-protected-resource/api/mcp';
const listTools = { jsonrpc: '2.0', id: 1, method: 'tools/list', params: {} };
// The headers of an MCP client. No case sends an Origin header.
const rpcHeaders = {
	'Content-Type': 'application/json',
	Accept: 'application/json, text/event-stream',
	'MCP-Protocol-Version': '2025-11-25'
};

test('the protected resource metadata is JSON from the Go API, not the SPA shell', async ({ request }) => {
	const res = await request.get(`${apiURL}${metadataPath}`);
	expect(res.status()).toBe(200);
	expect(res.headers()['content-type']).toContain('application/json');
	const text = await res.text();
	expect(text).not.toMatch(/<!doctype html|<html/i);
	const body = JSON.parse(text) as { resource?: unknown };
	expect(body).toHaveProperty('resource');
	expect(body.resource).toBe(`${baseURL}/api/mcp`);
});

test('a call without a key answers 401 with the metadata address', async ({ request }) => {
	const res = await request.post(`${apiURL}/api/mcp`, { headers: rpcHeaders, data: JSON.stringify(listTools) });
	expect(res.status()).toBe(401);
	const challenge = res.headers()['www-authenticate'] ?? '';
	expect(challenge).toContain(`resource_metadata="${baseURL}${metadataPath}"`);
});

test('a key from the apikeys API lists the tools', async ({ playwright, request }) => {
	// The request context keeps the session cookie of the new account.
	const email = uniqueEmail('mcp');
	const registered = await request.post(`${apiURL}/api/auth/register`, { data: { email, password } });
	expect(registered.status()).toBe(201);
	const created = await request.post(`${apiURL}/api/me/keys`, { data: { name: 'MCP client', scope: 'read' } });
	expect(created.status()).toBe(201);
	const { token } = (await created.json()) as { token: string };
	expect(token.startsWith('gate')).toBe(true);

	// A new context has no cookie, so the key is the only credential.
	const client = await playwright.request.newContext();
	try {
		const res = await client.post(`${apiURL}/api/mcp`, {
			headers: { ...rpcHeaders, Authorization: `Bearer ${token}` },
			data: JSON.stringify(listTools)
		});
		expect(res.status()).toBe(200);
		const body = (await res.json()) as { jsonrpc?: string; id?: number; result?: { tools?: { name: string }[] } };
		expect(body.jsonrpc).toBe('2.0');
		expect(body.id).toBe(1);
		// The module scaffold api/internal/mcp/whoami.go has the read-only tool whoami.
		expect((body.result?.tools ?? []).map((tool) => tool.name)).toContain('whoami');
	} finally {
		await client.dispose();
	}
});
