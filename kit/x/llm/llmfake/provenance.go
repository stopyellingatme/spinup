package llmfake

import "github.com/stopyellingatme/spinup/kit/x/devfakes"

const docs = "https://platform.claude.com/docs/en/"
const read = "2026-12-10"

// Provenance lists each behavior of the fake and its source.
// A6, A8, and A9 reflect the Messages reference read on 2026-12-10.
// No account was created and no vendor API was called.
var Provenance = []devfakes.Fact{
	{ID: "A1", Behavior: "`POST /v1/messages` needs model, max_tokens, and messages in JSON. A missing field answers 400.", URL: docs + "api/messages", Date: read, Status: "verified"},
	{ID: "A2", Behavior: "A missing or wrong x-api-key answers 401 with authentication_error.", URL: docs + "api/errors", Date: read, Status: "verified"},
	{ID: "A3", Behavior: "A missing anthropic-version or a value other than 2026-10-21 answers 400.", URL: docs + "api/versioning", Reason: "The versioning page requires the header. The call reference marks it optional. The fake uses the stricter rule.", Date: read, Status: "partly"},
	{ID: "A4", Behavior: "A body with temperature, top_p, or top_k answers 400.", URL: docs + "api/migration-2026-10-21", Date: read, Status: "verified"},
	{ID: "A5", Behavior: "System and message content accept a string or text blocks. Message roles are user and assistant.", URL: docs + "api/messages", Date: read, Status: "verified"},
	{ID: "A6", Behavior: "A message list that ends with assistant answers 400.", URL: docs + "api/messages/create", Reason: "The page states 400 for models without prefill support. The fake applies that rule to each configured model.", Date: read, Status: "partly"},
	{ID: "A7", Behavior: "A 200 has id, type message, role assistant, content, model, stop_reason, stop_sequence, and usage with input_tokens and output_tokens.", URL: docs + "api/messages", Date: read, Status: "verified"},
	{ID: "A8", Behavior: "Reply.Thinking adds a thinking block before the text block.", URL: docs + "api/messages", Reason: "The reference defines type thinking, thinking, and signature. Their contents and the block order in the fake are test choices.", Date: read, Status: "partly"},
	{ID: "A9", Behavior: "A refusal is a 200 with stop_reason refusal.", URL: docs + "api/messages", Date: read, Status: "verified"},
	{ID: "A10", Behavior: "An error has type error, error.type, error.message, and request_id. Each answer has the request-id header.", URL: docs + "api/errors", Date: read, Status: "verified"},
	{ID: "A11", Behavior: "The status types include 400 invalid_request_error, 401 authentication_error, and 402 billing_error. " +
		"They include 403 permission_error, 404 not_found_error, and 413 request_too_large. " +
		"They include 429 rate_limit_error, 500 api_error, 504 timeout_error, and 529 overloaded_error.", URL: docs + "api/errors", Date: read, Status: "verified"},
	{ID: "A12", Behavior: "A 429 can have retry-after in seconds.", URL: docs + "api/rate-limits", Date: read, Status: "verified"},
	{ID: "A13", Behavior: "A model that the fake does not know answers 404 with not_found_error.", URL: docs + "api/errors", Reason: "The page states the type for a missing resource. The answer for an unknown or retired model remains a guess.", Date: read, Status: "partly"},
	{ID: "A14", Behavior: "Zero token numbers use the bytes of the request texts and answer text divided by four, rounded up.", Reason: "The fake has no tokenizer. A test can program exact numbers.", Date: read, Status: "assumed"},
	{ID: "A15", Behavior: "The fake ignores unknown headers, including an idempotency header.", Reason: "The pages name no idempotency header for this call.", Date: read, Status: "assumed"},
	{ID: "A16", Behavior: "Push, Requests, Reply.Cut, Reply.Hold, and the fixed default answer are test controls. They have no HTTP route.", Reason: "Tests need programmed replies, lost answers, held answers, and request copies. Dev needs a fixed answer.", Date: read, Status: "control"},
	{ID: "A17", Behavior: "A text block with a nonempty citations array in a user message answers 400. An empty array, null, and citations in an assistant message pass.", URL: docs + "api/migration-2026-10-21", Date: read, Status: "verified"},
}
