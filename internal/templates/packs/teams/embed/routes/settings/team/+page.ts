import { error } from '@sveltejs/kit';
import { requireUser } from '#lib/auth.js';
import { listInvitations, listMembers, teamMessage, TEAM_DEP, type Invitation } from '#lib/team.js';
import type { PageLoad } from './$types';

// Each member opens this page. The answer of GET /api/tenant/members says what the caller can
// change: the page reads no role name from a generated file. The Go API checks the role again on
// every call. A change invalidates TEAM_DEP to read the page again.
export const load: PageLoad = async ({ fetch, parent, url, depends }) => {
	depends(TEAM_DEP);
	const { user } = await parent();
	requireUser(user, url);
	const team = await listMembers(fetch);
	if (!team.ok) error(team.status, teamMessage(team.errors));
	let invitations: Invitation[] = [];
	if (team.data.can_manage) {
		const open = await listInvitations(fetch);
		if (!open.ok) error(open.status, teamMessage(open.errors));
		invitations = open.data;
	}
	return { team: team.data, invitations };
};
