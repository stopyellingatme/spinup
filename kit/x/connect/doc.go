// Package connect holds the connected accounts of a tenant (ADR 0049 Part 1). A
// tenant gives the app access to its account at an outside service with the OAuth
// 2.0 authorization code grant. The package stores the tokens as values of
// crypt.Seal, refreshes them under a row lock, and removes them.
//
// This is not sign-in. The OIDC sign-in of kit/auth proves who a user is and keeps
// no token. A connection keeps the tokens of a tenant and proves nothing about a
// user. The two flows share no table, no route, and no state.
//
// The package knows no named vendor. The app declares each provider with
// [GenericOptions] in its own code. Each token call is one call of the package
// httpc, and the package does not use golang.org/x/oauth2.
//
// No list function and no route returns a token. The package keeps no token in
// memory between two calls.
package connect
