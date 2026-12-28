package twiliofake

import "github.com/stopyellingatme/spinup/kit/x/devfakes"

const (
	docs = "https://www.twilio.com/docs/"
	read = "2026-12-10"
)

// Provenance lists each behavior of the fake (ADR 0050 section 10.5 and ADR 0054 section 8.5). Each page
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
	// T19 to T29 are the rows of ADR 0054 section 8.5.
	{ID: "T19", Behavior: "A search is `GET /2010-04-01/Accounts/{AccountSid}/AvailablePhoneNumbers/{CountryCode}/Local.json` with the filters `AreaCode`, `Contains`, `SmsEnabled`, and `PageSize`. " +
		"The answer has the list `available_phone_numbers`, and an entry has `phone_number`, `locality`, `region`, `iso_country`, `address_requirements`, and `capabilities` with `voice`, `sms`, and `mms`.",
		URL: docs + "phone-numbers/api/availablephonenumberlocal-resource",
		Reason: "The page lists more filters and more properties. The fake reads only these. The page names the values none, any, local, and foreign for `address_requirements`, " +
			"and the keys of `capabilities` are in lower case in its schema. The adapter decodes the keys with no regard to case.",
		Date: read, Status: "verified"},
	{ID: "T20", Behavior: "A search with no match answers 200 with an empty list.",
		Reason: "The page does not show the answer of a search with no match.", Date: read, Status: "assumed"},
	{ID: "T21", Behavior: "A purchase is `POST /2010-04-01/Accounts/{AccountSid}/IncomingPhoneNumbers.json` with `PhoneNumber`, `SmsUrl`, `SmsMethod`, and `FriendlyName`. " +
		"The answer is 201 with `sid` (it starts with `PN`), `phone_number`, `friendly_name`, `capabilities`, and `sms_url`.",
		URL:    docs + "phone-numbers/api/incomingphonenumber-resource",
		Reason: "The page states the call and the fields. The status 201 is a guess. The adapter accepts each 2xx status.",
		Date:   read, Status: "partly"},
	{ID: "T22", Behavior: "A purchase of a number that the fake does not offer, or that the account has, answers 400 with the code 21422.",
		URL: docs + "api/errors/21422", Reason: "The page states the code and its cause. The status is a guess.", Date: read, Status: "partly"},
	{ID: "T23", Behavior: "A list `GET /2010-04-01/Accounts/{AccountSid}/IncomingPhoneNumbers.json` with the filter `PhoneNumber` returns the number of the account with that exact value, " +
		"in the list `incoming_phone_numbers`. The entry has `sid`, `phone_number`, `friendly_name`, and `sms_url`.",
		URL: docs + "phone-numbers/api/incomingphonenumber-resource",
		Reason: "The page shows the filter with an exact value. The name of the list is from the example of the page. " +
			"The page also lets the filter match a part of a number. The fake does not, and the adapter keeps only an entry with the exact number.",
		Date: read, Status: "partly"},
	{ID: "T24", Behavior: "A release is `DELETE /2010-04-01/Accounts/{AccountSid}/IncomingPhoneNumbers/{Sid}.json` and answers 204. An unknown SID answers 404.",
		URL:    docs + "phone-numbers/api/incomingphonenumber-resource",
		Reason: "The page states the call. Both statuses are from the general table of usage/twilios-response. The code 20404 is a guess.",
		Date:   read, Status: "partly"},
	{ID: "T25", Behavior: "A text to a bought number goes to its `SmsUrl`.",
		URL: docs + "phone-numbers/api/incomingphonenumber-resource", Reason: "The page states the property `sms_url`.", Date: read, Status: "verified"},
	{ID: "T26", Behavior: "A bought number is in the list of T23 at once.",
		Reason: "No page states how fast a new number shows in a read. Rule 4.2 of ADR 0054 does not depend on it: an empty read never closes an order.",
		Date:   read, Status: "assumed"},
	{ID: "T27", Behavior: "A released number sends no text and gets none.",
		URL:    docs + "phone-numbers/api/incomingphonenumber-resource",
		Reason: "The page says that the vendor can give a released number to another customer. The rest is a guess.",
		Date:   read, Status: "partly"},
	{ID: "T28", Behavior: "The fake ignores an idempotency header on a purchase.",
		Reason: "The pages that were read name no idempotency value for this call.", Date: read, Status: "assumed"},
	{ID: "T29", Behavior: "The fake offers five fiction numbers by default, and `Offer` and `Owned` are methods.",
		Reason: "Dev needs numbers with no vendor account, and a test needs the result. They are no HTTP routes. " +
			"The default numbers end in 5550100 to 5550104 after the area code of the search, or after 555 with no area code. " +
			"The fake offers them for the countries US and CA only, because the range for fiction is a range of the North American plan.",
		Date: read, Status: "control"},
	// T30 to T33 are the rows of ADR 0054 section 11.8.
	{ID: "T30", Behavior: "An update is `POST /2010-04-01/Accounts/{AccountSid}/IncomingPhoneNumbers/{Sid}.json` with a form body. " +
		"With `TrunkSid` the fake stores the trunk of the number and answers 200 with the number. The fake supports no other field of the update.",
		URL: docs + "phone-numbers/api/incomingphonenumber-resource",
		Reason: "The page states the call and the parameter `TrunkSid`, and that the trunk then handles each call to the number. " +
			"The status is a guess: the page shows the body of the answer and no status.",
		Date: read, Status: "partly"},
	{ID: "T31", Behavior: "An update of an unknown SID answers 404.",
		URL:    docs + "usage/twilios-response",
		Reason: "The status is from the general table. The page of the call states no error. The code 20404 is a guess.",
		Date:   read, Status: "partly"},
	{ID: "T32", Behavior: "A number with a trunk sends and gets texts as before: a text to it goes to its `SmsUrl`, and a send from it works.",
		URL: docs + "sip-trunking/api/phonenumber-resource",
		Reason: "The page lists `sms_url` as the address that the vendor calls for a text to a number of a trunk. " +
			"No page says in a sentence that a send works for such a number.",
		Date: read, Status: "partly"},
	{ID: "T33", Behavior: "`Trunk` is a method of the fake.",
		Reason: "A test needs the result. It is no HTTP route.", Date: read, Status: "control"},
	{ID: "T34", Behavior: "`GET /2010-04-01/Accounts/{AccountSid}/Messages/{Sid}.json` reads a message. " +
		"The fields `direction`, `from`, `to`, and `body` describe the message. The direction is `inbound` for an incoming message.",
		URL:    docs + "messaging/api/message-resource",
		Reason: "The page states the call and the fields. The fake stores inbound texts before delivery. The 404 status is not verified.",
		Date:   "2026-12-13", Status: "partly"},
}
