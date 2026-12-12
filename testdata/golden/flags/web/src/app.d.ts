// See https://svelte.dev/docs/kit/types#app.d.ts for information about these interfaces.

declare global {
	/** The public origin from vite.config.js (PUBLIC_ORIGIN), the same string as paths.origin. */
	const __PUBLIC_ORIGIN__: string;

	namespace App {
		/** The signed-in user, as `GET /api/session` returns it. */
		interface User {
			id: number;
			email: string;
			/** The role of the membership in the active tenant. */
			role: string;
			/** The active tenant of the session. */
			tenant_id: number;
			/** True for an operator of this app. Only an operator opens a page under /admin/. */
			operator: boolean;
		}
		/** A tenant, as `GET /api/session` returns it. */
		interface Tenant {
			id: number;
			name: string;
			/** True when the tenant is the personal tenant of the user. */
			personal: boolean;
		}
		/** A membership of the user: a tenant and the role of the user in it. */
		interface TenantChoice extends Tenant {
			role: string;
		}
		interface Locals {
			user: User | null;
			/** The public flags of this request, as GET /api/flags returns them. */
			flags?: Record<string, boolean>;
		}
		// interface Error {}
		// interface PageData {}
		// interface PageState {}
		// interface Platform {}
	}
}

export {};
