// The admin role of the connections page (ADR 0049 section 6.3). The Go API checks the role of the
// membership in the active tenant on every call, so this rule only hides the link and the page.
// If [auth] admin_role in spinup.toml names another role, write that role here.

/** connectAdminRole is the role that connects and removes the accounts of a tenant. */
export const connectAdminRole = 'manager';

/** canManageConnections is true for a signed-in user with the admin role in the active tenant. */
export function canManageConnections(user: App.User | null | undefined): boolean {
	return user?.role === connectAdminRole;
}
