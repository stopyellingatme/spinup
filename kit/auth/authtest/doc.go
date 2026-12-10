// Package authtest helps tests of handlers that need a signed-in user (ADR 0015 §1).
//
// Wrap a handler with [As] to provide a user. The handler can read the user with
// [auth.UserFrom].
//
//	handler := authtest.As(resourceHandler, 42)
//
// A test of tenant isolation uses [TwoTenants] (ADR 0043 section 4.16). It gives
// two tenants with their members. [AsMember] serves a member of a tenant with a
// role, and [AsOperator] serves an operator.
//
//	f := authtest.TwoTenants(t, pool, roles.Set)
//	handler := authtest.AsMember(resourceHandler, f.MemberA.ID, f.TenantA, roles.Staff)
package authtest
