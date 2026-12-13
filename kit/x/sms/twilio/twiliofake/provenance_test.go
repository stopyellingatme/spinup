package twiliofake

import (
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/devfakes"
)

// adrTable is the table of ADR 0050 section 10.5: the ID, the page, and the status of each entry.
// The rows T3, T4, and T12 differ from the ADR after the pages were read again on 2026-12-10:
// T3 names the page that states 401, and T4 and T12 are partly (see the reason of each entry).
var adrTable = []struct{ id, page, status string }{
	{"T1", docs + "messaging/api/message-resource", "verified"},
	{"T2", docs + "usage/requests-to-twilio", "verified"},
	{"T3", docs + "usage/twilios-response", "partly"},
	{"T4", docs + "messaging/api/message-resource", "partly"},
	{"T5", docs + "messaging/api/message-resource", "verified"},
	{"T6", docs + "usage/twilios-response", "verified"},
	{"T7", docs + "messaging/api/message-resource", "partly"},
	{"T8", "", "assumed"},
	{"T9", docs + "api/errors/21610", "partly"},
	{"T10", "https://help.twilio.com/articles/223134027", "partly"},
	{"T11", docs + "messaging/guides/webhook-request", "partly"},
	{"T12", docs + "usage/webhooks/webhooks-security", "partly"},
	{"T13", docs + "messaging/tutorials/advanced-opt-out", "verified"},
	{"T14", docs + "messaging/api/message-resource", "partly"},
	{"T15", "", "assumed"},
	{"T16", "", "control"},
	{"T17", "", "control"},
	{"T18", "", "control"},
	// ADR 0054 section 8.5.
	{"T19", docs + "phone-numbers/api/availablephonenumberlocal-resource", "verified"},
	{"T20", "", "assumed"},
	{"T21", docs + "phone-numbers/api/incomingphonenumber-resource", "partly"},
	{"T22", docs + "api/errors/21422", "partly"},
	{"T23", docs + "phone-numbers/api/incomingphonenumber-resource", "partly"},
	{"T24", docs + "phone-numbers/api/incomingphonenumber-resource", "partly"},
	{"T25", docs + "phone-numbers/api/incomingphonenumber-resource", "verified"},
	{"T26", "", "assumed"},
	{"T27", docs + "phone-numbers/api/incomingphonenumber-resource", "partly"},
	{"T28", "", "assumed"},
	{"T29", "", "control"},
	// ADR 0054 section 11.8.
	{"T30", docs + "phone-numbers/api/incomingphonenumber-resource", "partly"},
	{"T31", docs + "usage/twilios-response", "partly"},
	{"T32", docs + "sip-trunking/api/phonenumber-resource", "partly"},
	{"T33", "", "control"},
	{"T34", docs + "messaging/api/message-resource", "partly"},
}

func TestProvenance(t *testing.T) {
	t.Parallel()
	if err := devfakes.CheckFacts(Provenance, routeNames()); err != nil {
		t.Fatal(err)
	}
	if len(Provenance) != len(adrTable) {
		t.Fatalf("Provenance has %d entries, want %d", len(Provenance), len(adrTable))
	}
	for i, want := range adrTable {
		got := Provenance[i]
		date := "2026-12-10"
		if want.id == "T34" {
			date = "2026-12-13"
		}
		if got.ID != want.id || got.URL != want.page || got.Status != want.status || got.Date != date || got.Behavior == "" {
			t.Errorf("entry %d = %+v, want the ID %s, the page %q, the status %s, and the date %s", i, got, want.id, want.page, want.status, date)
		}
		if got.Status != "verified" && got.Reason == "" {
			t.Errorf("%s has no reason", got.ID)
		}
	}
	for route, id := range map[string]string{
		"POST /2010-04-01/Accounts/{AccountSid}/Messages.json":       "T1",
		"POST /2010-04-01/Accounts/{AccountSid}/Messages/{Sid}.json": "T14",
		"GET /2010-04-01/Accounts/{AccountSid}/Messages/{Sid}.json":  "T34",
		"POST /_fake/numbers": "T16",
		"POST /_fake/inbound": "T17",
		"GET /_fake/messages": "T18",
		"GET /2010-04-01/Accounts/{AccountSid}/AvailablePhoneNumbers/{CountryCode}/Local.json": "T19",
		"POST /2010-04-01/Accounts/{AccountSid}/IncomingPhoneNumbers.json":                     "T21",
		"GET /2010-04-01/Accounts/{AccountSid}/IncomingPhoneNumbers.json":                      "T23",
		"DELETE /2010-04-01/Accounts/{AccountSid}/IncomingPhoneNumbers/{Sid}.json":             "T24",
		"POST /2010-04-01/Accounts/{AccountSid}/IncomingPhoneNumbers/{Sid}.json":               "T30",
	} {
		found := false
		for _, f := range Provenance {
			if strings.Contains(f.Behavior, "`"+route+"`") {
				found = true
				if f.ID != id {
					t.Errorf("the route %s has the entry %s, want %s", route, f.ID, id)
				}
			}
		}
		if !found {
			t.Errorf("no entry names the route %s", route)
		}
	}
	if len(routeNames()) != 11 {
		t.Errorf("the fake has %d routes, want 11", len(routeNames()))
	}
	// A route that no entry names fails the check.
	if err := devfakes.CheckFacts(Provenance, append(routeNames(), "GET /2010-04-01/Accounts/{AccountSid}/Messages.json")); err == nil {
		t.Fatal("CheckFacts passed a route with no entry")
	}
}
