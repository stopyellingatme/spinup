package retellfake

import (
	"fmt"
	"regexp"
	"strings"
)

// Fact is one behavior of the fake and its source.
type Fact struct {
	ID       string // "F1"
	Behavior string
	// URL is the page. It can be empty for the status "assumed" and is empty for "control".
	URL string
	// Reason says why the fake behaves so. Required for "assumed" and "control".
	// For "partly" it says which part is a guess.
	Reason string
	Date   string // the day the page was read or the choice was made, for example 2026-12-10
	Status string // "verified", "partly", "assumed", or "control"
}

const (
	docs = "https://docs.retellai.com/"
	read = "2026-12-10"
)

// Provenance lists each behavior of the fake (ADR 0046 section 6.5, ADR 0049 section T4.2, and ADR 0054 section 11.8). Each page
// was read on the date of its entry. No account was made and no vendor API was called.
var Provenance = []Fact{
	{ID: "F1", Behavior: "Each API call needs the header `Authorization: Bearer <key>`.",
		URL: docs + "api-references/create-agent", Date: read, Status: "verified"},
	{ID: "F2", Behavior: "A call with no key or a wrong key answers 401.",
		URL: docs + "api-references/create-agent", Reason: "The body of the answer is a guess.", Date: read, Status: "partly"},
	{ID: "F3", Behavior: "`POST /create-retell-llm` accepts `general_prompt` and `begin_message`, and answers 201 with `llm_id`.",
		URL: docs + "api-references/create-retell-llm", Date: read, Status: "verified"},
	{ID: "F4", Behavior: "`PATCH /update-retell-llm/{llm_id}` answers 200.",
		URL: docs + "api-references/update-retell-llm", Date: read, Status: "verified"},
	{ID: "F5", Behavior: "`POST /create-agent` needs `response_engine` and `voice_id`. It accepts `agent_name`, `webhook_url`, `webhook_events`, " +
		"`data_storage_setting` (`everything`, `everything_except_pii`, or `basic_attributes_only`), and `data_storage_retention_days` from 1 to 730. " +
		"It answers 201 with `agent_id`, `version`, and `is_published`.",
		URL: docs + "api-references/create-agent", Date: read, Status: "verified"},
	{ID: "F6", Behavior: "A create call with a required field missing answers 400.",
		URL: docs + "api-references/create-agent", Reason: "The page does not state the status. 400 is the usual status for a missing field.", Date: read, Status: "assumed"},
	{ID: "F7", Behavior: "`PATCH /update-agent/{agent_id}` accepts the agent fields of F5, the two storage fields included, and answers 200 with the agent.",
		URL: docs + "api-references/update-agent", Date: read, Status: "verified"},
	{ID: "F8", Behavior: "An update of a published version is refused. The fake answers 400.",
		URL: docs + "api-references/update-agent", Reason: "The page states the rule. The status is a guess.", Date: read, Status: "partly"},
	{ID: "F9", Behavior: "An update call or a number call for an unknown ID answers 404.",
		Reason: "404 is the usual status for an unknown ID, and the adapter maps it to voice.ErrNotFound.", Date: read, Status: "assumed"},
	{ID: "F10", Behavior: "`PATCH /update-phone-number/{phone_number}` accepts `inbound_agents`, a list of entries with `agent_id` and `weight`. " +
		"The weights must add up to 1. It answers 200.",
		URL: docs + "api-references/update-phone-number", Date: read, Status: "verified"},
	{ID: "F11", Behavior: "An event is a POST with a JSON body that has `event` and `call`.",
		URL: docs + "features/webhook", Date: read, Status: "verified"},
	{ID: "F12", Behavior: "The default events of an agent are `call_started`, `call_ended`, and `call_analyzed`.",
		URL: docs + "features/webhook", Reason: "The page api-references/create-agent states the same default.", Date: read, Status: "verified"},
	{ID: "F13", Behavior: "The `call` object has `call_id`, `agent_id`, `call_status`, `direction`, `from_number`, `to_number`, `start_timestamp`, " +
		"`end_timestamp`, `duration_ms`, `transcript`, and `call_analysis.call_summary`. The times are in milliseconds.",
		URL: docs + "api-references/get-call", Reason: "Verified for the call object of the API.", Date: read, Status: "verified"},
	{ID: "F14", Behavior: "`call_started` holds no end time and no transcript. `call_ended` holds the transcript. `call_analyzed` also holds the summary.",
		URL: docs + "features/webhook", Reason: "The page does not list the fields of each event.", Date: read, Status: "partly"},
	{ID: "F15", Behavior: "The header `X-Retell-Signature` has the form `v=<milliseconds>,d=<hex>`: HMAC-SHA256 with the API key over the body " +
		"followed by the timestamp. A receiver accepts a window of 5 minutes.",
		URL: docs + "features/secure-webhook", Date: read, Status: "verified"},
	{ID: "F16", Behavior: "The sender waits 10 seconds for an answer, and each 2xx status is a success. After a failure it sends the event again, up to 3 times.",
		URL: docs + "features/webhook", Reason: "The wait between two tries is a guess: the fake does not wait.", Date: read, Status: "verified"},
	{ID: "F17", Behavior: "The base address of the API is `https://api.retellai.com`.",
		URL: docs + "api-references/update-agent", Reason: "The page names it the production server.", Date: read, Status: "verified"},
	{ID: "F18", Behavior: "An agent call with no `data_storage_setting` stores `everything`. An agent call with no `data_storage_retention_days` stores no end of the retention.",
		URL: docs + "api-references/create-agent", Reason: "The page api-references/update-agent states the same defaults.", Date: read, Status: "verified"},
	{ID: "F19", Behavior: "A storage setting outside the three names, or a number of days outside 1 to 730, answers 400.",
		URL: docs + "api-references/create-agent", Reason: "The page states the values. The status is a guess.", Date: read, Status: "partly"},
	{ID: "F20", Behavior: "`POST /_fake/numbers` makes a phone number.",
		Reason: "An owner with no vendor account needs a number in dev. The vendor sells a number in its dashboard.", Date: read, Status: "control"},
	{ID: "F21", Behavior: "`POST /_fake/calls` runs one synthetic call and sends its events. It refuses an agent with `basic_attributes_only`: " +
		"if an event of such an agent holds the transcript and the summary is not verified, so it is not in the fake (ADR 0046 section 6.6).",
		Reason: "An owner with no vendor account needs a call in dev. At the vendor a person makes the call.", Date: read, Status: "control"},
	// F22 to F28: the tool call of an agent (ADR 0049 section T4.2).
	{ID: "F22", Behavior: "`create-retell-llm` and `update-retell-llm` accept `general_tools`. A custom tool needs `type`, `name`, and `url`. " +
		"It accepts `description`, `parameters`, `method`, `timeout_ms`, `max_retry`, and `args_at_root`.",
		URL: docs + "api-references/create-retell-llm", Reason: "The page also states timeout_ms from 1000 to 600000 with the default 120000, " +
			"and max_retry from 0 to 5 with the default 0. The fake does not refuse a value outside these ranges.", Date: read, Status: "verified"},
	{ID: "F23", Behavior: "A create or an update call with a custom tool that has a required field missing answers 400.",
		URL: docs + "api-references/create-retell-llm", Reason: "The page states the required fields. The status is a guess.", Date: read, Status: "partly"},
	{ID: "F24", Behavior: "A tool request is a `POST` with a JSON body that has `name`, `call`, and `args`.",
		URL: docs + "build/conversation-flow/custom-function", Reason: "The page also states that with args_at_root the body holds only the arguments. " +
			"The fake does so, and the adapter always sends args_at_root false.", Date: read, Status: "verified"},
	{ID: "F25", Behavior: "The tool request has the header `X-Retell-Signature`, an HMAC-SHA256 of the body with the API key.",
		URL: docs + "build/conversation-flow/custom-function", Reason: "The page states the header, the hash, the key, the raw body, and the same verify function " +
			"of the vendor library as for an event. The form v=<milliseconds>,d=<hex> of the value is taken from the event signature (F15) and is a guess for a tool call.",
		Date: read, Status: "partly"},
	{ID: "F26", Behavior: "The fake treats a 2xx answer as a success and returns the body. It sends the request one time.",
		URL: docs + "build/conversation-flow/custom-function", Reason: "Verified for the 2xx rule and for the retry default of 0. " +
			"The fake sends one time also for a tool with max_retry above 0, which the adapter never sends.", Date: read, Status: "verified"},
	{ID: "F27", Behavior: "The `call` object of a tool request has `call_id`, `agent_id`, `direction`, `from_number`, and `to_number`.",
		URL: docs + "build/conversation-flow/custom-function", Reason: "The page says that the body holds the call object, and the field list is that of F13. " +
			"The page also says that the call object holds the metadata, the dynamic variables, and the transcript up to the moment of the tool call. " +
			"The fake sends none of these.", Date: read, Status: "partly"},
	{ID: "F28", Behavior: "`POST /_fake/tool-calls` runs one synthetic tool call.",
		Reason: "A developer with no vendor account needs a tool call in dev. At the vendor a caller makes it by speaking.", Date: read, Status: "control"},
	// F29 to F37: the import of a number that the account bought at the texts vendor (ADR 0054 section 11.8).
	{ID: "F29", Behavior: "An import is `POST /import-phone-number` with `phone_number` and `termination_uri`, and with `sip_trunk_auth_username` and " +
		"`sip_trunk_auth_password` as optional fields. The answer is 201 with the number, and its `phone_number_type` is `custom`.",
		URL: docs + "api-references/import-phone-number", Reason: "The page states the call, the fields, and the status. The type of an imported number " +
			"is from the list of values on the page of the read call. No page says which value an imported number gets.", Date: read, Status: "partly"},
	{ID: "F30", Behavior: "An import with no `phone_number` or with no `termination_uri` answers 400.",
		URL: docs + "api-references/import-phone-number", Reason: "The page lists the status 400 and the two required fields. " +
			"That this status is the answer to a missing field is a guess.", Date: read, Status: "partly"},
	{ID: "F31", Behavior: "An import of a number that the fake has answers 400.",
		Reason: "No page states this answer. The adapter reads first, so it does not depend on it.", Date: read, Status: "assumed"},
	{ID: "F32", Behavior: "A read is `GET /get-phone-number/{number}`. It answers 200 with `phone_number` and `phone_number_type`.",
		URL: docs + "api-references/get-phone-number", Date: read, Status: "verified"},
	{ID: "F33", Behavior: "A read of a number that the fake does not have answers 404.",
		Reason: "The page lists the statuses 400, 401, 422, and 500, and it does not say which one is the answer for such a number. " +
			"The adapter takes each 4xx status that is not 401, 403, or 429.", Date: read, Status: "assumed"},
	{ID: "F34", Behavior: "A delete is `DELETE /delete-phone-number/{number}`. It answers 204, and the fake then does not have the number.",
		URL: docs + "api-references/delete-phone-number", Reason: "The page states the call and the status. It states the effect only for a number " +
			"that the vendor sold: the vendor gives it back to its carrier.", Date: read, Status: "partly"},
	{ID: "F35", Behavior: "A delete of a number that the fake does not have answers 404.",
		Reason: "As F33: the page lists the statuses 401, 422, and 500, and no status for such a number. " +
			"The adapter reads first, so it does not depend on it.", Date: read, Status: "assumed"},
	{ID: "F36", Behavior: "`PATCH /update-phone-number/{phone_number}` works for an imported number as for each other number.",
		Reason: "The page of the update call names no type of number.", Date: read, Status: "assumed"},
	{ID: "F37", Behavior: "`Imported` is a method of the fake, and a number of `AddNumber` has the type `retell-twilio`.",
		Reason: "A test needs the result, and a number of the control route of F20 must differ from an imported one.", Date: read, Status: "control"},
	{ID: "F38", Behavior: "`DELETE /delete-agent/{agent_id}` removes the agent. It answers 204, or 404 if absent.", Reason: "The route and its answers await verification.", Date: read, Status: "assumed"},
	{ID: "F39", Behavior: "`DELETE /delete-retell-llm/{llm_id}` removes the response engine. It answers 204, or 404 if absent.", Reason: "The route and its answers await verification.", Date: read, Status: "assumed"},
}

var datePattern = regexp.MustCompile(`^20[0-9]{2}-[01][0-9]-[0-3][0-9]$`)

// checkProvenance returns each problem of list (ADR 0046 section 6.4). routes
// holds "METHOD pattern" for each route of the fake. Some entry must name each route.
func checkProvenance(list []Fact, routes []string) []error {
	var errs []error
	seen := map[string]bool{}
	for i, f := range list {
		name := f.ID
		if name == "" {
			name = fmt.Sprintf("entry %d", i)
			errs = append(errs, fmt.Errorf("%s has no ID", name))
		} else if seen[f.ID] {
			errs = append(errs, fmt.Errorf("the ID %s is used twice", f.ID))
		}
		seen[f.ID] = true
		if strings.TrimSpace(f.Behavior) == "" {
			errs = append(errs, fmt.Errorf("%s has no behavior", name))
		}
		if !datePattern.MatchString(f.Date) {
			errs = append(errs, fmt.Errorf("%s has no date in the form 2026-12-10", name))
		}
		if f.URL != "" && !strings.HasPrefix(f.URL, docs) {
			errs = append(errs, fmt.Errorf("%s has a page outside %s", name, docs))
		}
		switch f.Status {
		case "verified", "partly":
			if f.URL == "" {
				errs = append(errs, fmt.Errorf("%s has the status %s and no page", name, f.Status))
			}
		case "assumed":
		case "control":
			if f.URL != "" {
				errs = append(errs, fmt.Errorf("%s has the status control and a page", name))
			}
		default:
			errs = append(errs, fmt.Errorf("%s has the unknown status %q", name, f.Status))
		}
		if (f.Status == "assumed" || f.Status == "control") && strings.TrimSpace(f.Reason) == "" {
			errs = append(errs, fmt.Errorf("%s has the status %s and no reason", name, f.Status))
		}
	}
	for _, r := range routes {
		named := false
		for _, f := range list {
			if strings.Contains(f.Behavior, "`"+r+"`") || strings.Contains(f.Behavior, "`"+r+" ") {
				named = true
				break
			}
		}
		if !named {
			errs = append(errs, fmt.Errorf("no entry names the route %s", r))
		}
	}
	return errs
}
