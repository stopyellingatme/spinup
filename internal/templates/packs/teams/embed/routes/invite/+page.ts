import { INVITE_TOKEN_DEP, lookupInvitation, takeInviteToken } from '#lib/team.js';
import type { PageLoad } from './$types';

// The page is public. The mail link is /invite#<token>. The browser never sends the fragment to a
// server, and the router does not pass it to a load. takeInviteToken reads it, removes it from the
// address bar, and keeps it in memory. The token goes only in the JSON body of the lookup. A new
// invitation link that arrives while the page shows invalidates INVITE_TOKEN_DEP.
export const load: PageLoad = async ({ fetch, depends }) => {
	depends(INVITE_TOKEN_DEP);
	const token = takeInviteToken();
	return { token, lookup: token === null ? null : await lookupInvitation(fetch, token) };
};
