import createClient from 'openapi-fetch';
import type { paths } from './schema';

/**
 * api calls the Go API with types from schema.d.ts (`spinup g client` regenerates it).
 *
 * The app runs in the browser only. The base URL is empty, so a request goes to the page origin.
 * There the Vite proxy (dev) or the Go binary (production) sends /api to the Go API. The browser
 * sends the session cookie, so a call needs no cookie code and no origin.
 *
 * In a universal load (`+page.ts`), pass the `fetch` of the load, wrapped with `observedFetch` of
 * `#lib/session-watch.js`. A 401 of the API then starts a new session read:
 *
 *     const { data } = await api.GET('/api/things', { fetch: observedFetch(fetch) });
 *
 * Do not pass `baseUrl`.
 */
export const api = createClient<paths>({ baseUrl: '' });
