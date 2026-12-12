// Managed by spinup: `spinup upgrade` keeps this file current.
// The tests of lib/webhooks-admin.ts: the filter of the page URL and the replay rule of each row.
import { describe, expect, it, vi } from 'vitest';
import { filterQuery, readFilter, replayMode, type WebhookEvent } from './webhooks-admin.js';

vi.mock('#lib/session-watch.js', () => ({ observedFetch: (fetch: typeof globalThis.fetch) => fetch }));

function event(fields: Partial<WebhookEvent>): WebhookEvent {
	return {
		id: 1,
		source: 'example',
		type: 'item_updated',
		key: 'evt_1',
		tenant_id: null,
		status: 'failed',
		attempts: 1,
		last_error_code: '',
		last_error: '',
		has_payload: true,
		received_at: '2026-01-01T00:00:00Z',
		processed_at: null,
		...fields
	};
}

describe('readFilter', () => {
	it('reads a valid status, source, and page position', () => {
		const { filter, problems } = readFilter(new URLSearchParams('status=failed&source=example&before_id=42'));
		expect(problems).toEqual([]);
		expect(filter).toEqual({ status: 'failed', source: 'example', before_id: 42 });
	});

	it('leaves out each value that the API refuses, with a message', () => {
		const { filter, problems } = readFilter(new URLSearchParams('status=lost&source=Bad-Name&before_id=-1'));
		expect(filter).toEqual({ status: '', source: '', before_id: null });
		expect(problems).toHaveLength(3);
		for (const problem of problems) expect(problem).toContain('Try:');
	});

	it('gives the empty filter for an empty query', () => {
		expect(readFilter(new URLSearchParams())).toEqual({
			filter: { status: '', source: '', before_id: null },
			problems: []
		});
	});
});

describe('filterQuery', () => {
	it('writes no empty value', () => {
		expect(filterQuery({ status: '', source: '', before_id: null })).toBe('');
		expect(filterQuery({ status: 'done', source: '', before_id: null })).toBe('?status=done');
		expect(filterQuery({ status: '', source: 'example', before_id: 7 })).toBe('?source=example&before_id=7');
	});

	it('gives back the filter that readFilter reads', () => {
		const filter = { status: 'unresolved', source: 'example', before_id: 9 } as const;
		expect(readFilter(new URLSearchParams(filterQuery(filter).slice(1))).filter).toEqual(filter);
	});
});

describe('replayMode', () => {
	it('offers a replay for a failed, an unresolved, and an ignored event', () => {
		for (const status of ['failed', 'unresolved', 'ignored'] as const) {
			expect(replayMode(event({ status }))).toBe('replay');
		}
	});

	it('needs force for a done event', () => {
		expect(replayMode(event({ status: 'done' }))).toBe('force');
	});

	it('offers nothing for a pending event or an event with no payload', () => {
		expect(replayMode(event({ status: 'pending' }))).toBe('none');
		expect(replayMode(event({ status: 'failed', has_payload: false }))).toBe('none');
		expect(replayMode(event({ status: 'done', has_payload: false }))).toBe('none');
	});
});
