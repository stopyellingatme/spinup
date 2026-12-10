package oauthfake

import "github.com/stopyellingatme/spinup/kit/x/devfakes"

const (
	rfc  = "https://www.rfc-editor.org/rfc/"
	read = "2026-12-10"
)

// Provenance lists each behavior of the fake (ADR 0049 section 13.5). Each page
// was read on the date of its entry. The fake is one generic authorization server.
// It is not the fake of a vendor.
var Provenance = []devfakes.Fact{
	{ID: "O1", Behavior: "`GET /authorize` needs `response_type=code` and `client_id`. It accepts `redirect_uri`, `scope`, and `state`.",
		URL: rfc + "rfc6749.txt", Reason: "Section 4.1.1.", Date: read, Status: "verified"},
	{ID: "O2", Behavior: "An approved request redirects to the redirect URL with `code` and the exact `state`. " +
		"A denied one redirects with `error=access_denied` and the state.",
		URL: rfc + "rfc6749.txt", Reason: "Sections 4.1.2 and 4.1.2.1.", Date: read, Status: "verified"},
	{ID: "O3", Behavior: "`POST /token` with `grant_type=authorization_code` needs `code` and the same `redirect_uri`. " +
		"A code works one time and ends after 10 minutes. A second use answers `invalid_grant` and ends the tokens of the code.",
		URL: rfc + "rfc6749.txt", Reason: "Sections 4.1.2 and 4.1.3. The standard says that the server should end the tokens. The fake always does.",
		Date: read, Status: "verified"},
	{ID: "O4", Behavior: "The token answer is 200 with JSON: `access_token`, `token_type` (`Bearer`), `expires_in`, `refresh_token`, and `scope`. " +
		"It has `Cache-Control: no-store`.",
		URL: rfc + "rfc6749.txt", Reason: "Section 5.1.", Date: read, Status: "verified"},
	{ID: "O5", Behavior: "The fake accepts the client credentials with HTTP Basic and in the body.",
		URL: rfc + "rfc6749.txt", Reason: "Section 2.3.1.", Date: read, Status: "verified"},
	{ID: "O6", Behavior: "An error of the token endpoint is 400 with JSON and the field `error`. Wrong client credentials answer 401 with `invalid_client`.",
		URL: rfc + "rfc6749.txt", Reason: "Section 5.2.", Date: read, Status: "verified"},
	{ID: "O7", Behavior: "`grant_type=refresh_token` needs `refresh_token`. A refresh token of an ended grant answers `invalid_grant`. " +
		"With `RotateRefresh` the answer holds a new refresh token, and the old one ends.",
		URL: rfc + "rfc6749.txt", Reason: "Sections 5.2 and 6.", Date: read, Status: "verified"},
	{ID: "O8", Behavior: "With `code_challenge` and `code_challenge_method=S256` in the authorize request, the token request needs a `code_verifier` " +
		"whose SHA-256 digest in unpadded base64url is the challenge. A wrong one answers `invalid_grant`.",
		URL: rfc + "rfc7636.txt", Reason: "Sections 4.2, 4.3, 4.5, and 4.6.", Date: read, Status: "verified"},
	{ID: "O9", Behavior: "A request with no `code_challenge` needs no verifier.",
		URL: rfc + "rfc7636.txt", Reason: "Section 4.3. The standard lets a server demand a challenge, and the fake does not.", Date: read, Status: "partly"},
	{ID: "O10", Behavior: "`POST /revoke` takes a form body with `token` and the client credentials. It answers 200, also for an unknown token. " +
		"A revoke of a refresh token or of an access token ends the whole grant.",
		URL: rfc + "rfc7009.txt", Reason: "Sections 2.1 and 2.2. The standard leaves the effect on the other tokens to the server, and the fake ends each one.",
		Date: read, Status: "partly"},
	{ID: "O11", Behavior: "`GET /userinfo` with a Bearer token answers with a JSON object: `sub` (the account ID) and `email` (the label). " +
		"A token that is not valid answers 401.",
		Reason: "An identity call differs for each service. The fake has one fixed form, and the generic provider reads it by the first row of ADR 0049 section 12.5.",
		Date:   read, Status: "assumed"},
	{ID: "O12", Behavior: "The token answer also holds `account_id`, the account ID, and `account_label`, the label.",
		Reason: "A service with the identity in the token answer exists, and the generic provider reads these two fields by the second row of ADR 0049 section 12.5.",
		Date:   read, Status: "assumed"},
	{ID: "O13", Behavior: "A scope that the consent did not grant is not in `scope` of the answer. With `OmitScope` the field is absent.",
		URL: rfc + "rfc6749.txt", Reason: "Section 5.1: the field is required when the grant differs from the request.", Date: read, Status: "verified"},
	{ID: "O14", Behavior: "`GET /authorize` from a browser shows the consent page: one button for each account and a deny button.",
		Reason: "A developer needs a consent step in dev. At a real service the page is the page of the vendor.", Date: read, Status: "control"},
}
