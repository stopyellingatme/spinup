package twiliofake

import "github.com/stopyellingatme/spinup/kit/x/devfakes"

const (
	docs = "https://www.twilio.com/docs/"
	read = "2026-12-10"
)

// Provenance lists each behavior of the fake (ADR 0050 section 10.5). Each page
// was read on the date of its entry. No account was made and no vendor API was called.
var Provenance = []devfakes.Fact{
	{ID: "T1", Behavior: "The base address of the API is `https://api.twilio.com`. A send is `POST /2010-04-01/Accounts/{AccountSid}/Messages.json` with a form body.",
		URL: docs + "messaging/api/message-resource", Date: read, Status: "verified"},
	{ID: "T2", Behavior: "Each API call needs HTTP Basic with the account SID and the auth token.",
		URL: docs + "usage/requests-to-twilio", Reason: "The page also allows an API key in place of the account SID and the auth token. The fake does not.",
		Date: read, Status: "verified"},
	{ID: "T3", Behavior: "A call with wrong credentials, or with another account SID in the path, answers 401.",
		URL: docs + "usage/twilios-response",
		Reason: "The page states 401 for credentials that are missing or not valid. The page usage/requests-to-twilio does not state the status. " +
			"The code 20003 in the body and the answer for another account SID in the path are a guess.",
		Date: read, Status: "partly"},
	{ID: "T4", Behavior: "A send needs `To`, `Body`, and `From`. A send with one of them missing answers 400.",
		URL: docs + "messaging/api/message-resource",
		Reason: "The page states a recipient, a sender, and content. It also allows a messaging service in place of `From`, and media or a content template in place of `Body`. " +
			"The fake does not. The status 400 and the codes 21602, 21603, and 21604 are a guess.",
		Date: read, Status: "partly"},
	{ID: "T5", Behavior: "An accepted send answers 201 with JSON that has `sid` and the status `queued`.",
		URL:    docs + "messaging/api/message-resource",
		Reason: "The page states `sid` and the status `queued` for a send with `From`. The page usage/twilios-response states 201 for a POST that makes a resource.",
		Date:   read, Status: "verified"},
	{ID: "T6", Behavior: "An error answer is JSON with `code`, `message`, `more_info`, and `status`.",
		URL: docs + "usage/twilios-response", Date: read, Status: "verified"},
	{ID: "T7", Behavior: "A body of more than 1600 characters answers 400.",
		URL: docs + "messaging/api/message-resource", Reason: "The page states the limit. The status and the code 21617 are a guess.", Date: read, Status: "partly"},
	{ID: "T8", Behavior: "A send from a number that the fake does not have answers 400.",
		Reason: "The vendor sends only from a number of the account. The status and the code 21606 are a guess.", Date: read, Status: "assumed"},
	{ID: "T9", Behavior: "A send to a person who stopped texts of the sender number answers 400 with the code 21610.",
		URL: docs + "api/errors/21610", Reason: "The page states the code and its cause. The status is a guess.", Date: read, Status: "partly"},
	{ID: "T10", Behavior: "A reply with one of the stop words `STOP`, `STOPALL`, `UNSUBSCRIBE`, `CANCEL`, `END`, `QUIT`, `REVOKE`, and `OPTOUT` blocks the person for that sender number, " +
		"and a reply with `START` or `UNSTOP` removes the block. The reply still goes to the inbound address.",
		URL: "https://help.twilio.com/articles/223134027",
		Reason: "Read as a summary of the page. That the reply still reaches the webhook is a part of that summary. On 2026-12-10 the page gave no article text to a plain fetch. " +
			"The page messaging/tutorials/advanced-opt-out lists the same stop words and names START and UNSTOP as reserved opt-in words.",
		Date: read, Status: "partly"},
	{ID: "T11", Behavior: "A reply is a `POST` with a form body: `MessageSid`, `AccountSid`, `From`, `To`, `Body`, `NumMedia`, and `NumSegments`.",
		URL: docs + "messaging/guides/webhook-request",
		Reason: "The page states the form encoding and the fields. The method is a setting of the number at the vendor, and the fake always sends `POST`. " +
			"Each name of a reply on the page is a capital letter followed by letters and digits, for example `MediaUrl0`. " +
			"The source refuses a reply with a name of another form.",
		Date: read, Status: "partly"},
	{ID: "T12", Behavior: "The reply has the header `X-Twilio-Signature`: the base64 of the HMAC-SHA1, with the auth token, of the full URL followed by each form name and value in the order of the names.",
		URL: docs + "usage/webhooks/webhooks-security",
		Reason: "The page states the full URL, each parameter sorted by name and appended to the URL, HMAC-SHA1, and the auth token as the key. " +
			"It does not state the join of a name and its value, the byte order of the sort, the base64 encoding, or the rule for a name that is present two times. " +
			"The source refuses a reply with a name that is present two times. " +
			"The source checks the address with and without the default port of its scheme (443 for https, 80 for http), " +
			"because the validator of the vendor checks both forms: https://github.com/twilio/twilio-python/blob/main/twilio/request_validator.py. The adapter tests both forms with the fake, not with the vendor.",
		Date: read, Status: "partly"},
	{ID: "T13", Behavior: "The fake sends `OptOutType` only when the input names it.",
		URL: docs + "messaging/tutorials/advanced-opt-out", Reason: "The page states the values `START`, `STOP`, and `HELP` when a reply matches a keyword of the opt-out service of the vendor.",
		Date: read, Status: "verified"},
	{ID: "T14", Behavior: "`POST /2010-04-01/Accounts/{AccountSid}/Messages/{Sid}.json` with an empty `Body` removes the body of the text and answers 200. For an unknown ID it answers 404.",
		URL: docs + "messaging/api/message-resource", Reason: "The page states the call. Both statuses and the code 20404 are a guess.", Date: read, Status: "partly"},
	{ID: "T15", Behavior: "The fake sends a reply one time and does not send it again after a failure.",
		Reason: "The retry rule of the vendor for this webhook was not read. The page messaging/guides/webhook-request names no retry.", Date: read, Status: "assumed"},
	{ID: "T16", Behavior: "`POST /_fake/numbers` makes a sender number.",
		Reason: "An owner with no vendor account needs a number in dev.", Date: read, Status: "control"},
	{ID: "T17", Behavior: "`POST /_fake/inbound` sends one reply.",
		Reason: "In dev no phone sends a text.", Date: read, Status: "control"},
	{ID: "T18", Behavior: "`GET /_fake/messages` lists the accepted texts.",
		Reason: "In dev no phone shows a text.", Date: read, Status: "control"},
}
