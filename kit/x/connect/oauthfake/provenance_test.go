package oauthfake

import (
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/devfakes"
)

// adrTable is the table of ADR 0049 section 13.5: the ID, the page, and the status of each entry.
var adrTable = []struct{ id, page, status string }{
	{"O1", "rfc6749.txt", "verified"},
	{"O2", "rfc6749.txt", "verified"},
	{"O3", "rfc6749.txt", "verified"},
	{"O4", "rfc6749.txt", "verified"},
	{"O5", "rfc6749.txt", "verified"},
	{"O6", "rfc6749.txt", "verified"},
	{"O7", "rfc6749.txt", "verified"},
	{"O8", "rfc7636.txt", "verified"},
	{"O9", "rfc7636.txt", "partly"},
	{"O10", "rfc7009.txt", "partly"},
	{"O11", "", "assumed"},
	{"O12", "", "assumed"},
	{"O13", "rfc6749.txt", "verified"},
	{"O14", "", "control"},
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
		wantURL := ""
		if want.page != "" {
			wantURL = "https://www.rfc-editor.org/rfc/" + want.page
		}
		if got.ID != want.id || got.URL != wantURL || got.Status != want.status || got.Date != "2026-12-10" {
			t.Errorf("entry %d = %+v, want the ID %s, the page %q, the status %s, and the date 2026-12-10", i, got, want.id, wantURL, want.status)
		}
		if got.Status != "verified" && got.Reason == "" {
			t.Errorf("%s has no reason", got.ID)
		}
	}
	for _, r := range routeNames() {
		if !strings.HasPrefix(r, "GET ") && !strings.HasPrefix(r, "POST ") {
			t.Errorf("route %q has no method", r)
		}
	}
	if len(routeNames()) != 4 {
		t.Errorf("the fake has %d routes, want the four endpoints of ADR 0049 section 13.1", len(routeNames()))
	}
}
