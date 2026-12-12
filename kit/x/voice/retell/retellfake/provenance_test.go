package retellfake

import (
	"strings"
	"testing"
)

// adrTable is the table of ADR 0046 section 6.5: the ID, the page, and the status of each entry.
var adrTable = []struct{ id, page, status string }{
	{"F1", "api-references/create-agent", "verified"},
	{"F2", "api-references/create-agent", "partly"},
	{"F3", "api-references/create-retell-llm", "verified"},
	{"F4", "api-references/update-retell-llm", "verified"},
	{"F5", "api-references/create-agent", "verified"},
	{"F6", "api-references/create-agent", "assumed"},
	{"F7", "api-references/update-agent", "verified"},
	{"F8", "api-references/update-agent", "partly"},
	{"F9", "", "assumed"},
	{"F10", "api-references/update-phone-number", "verified"},
	{"F11", "features/webhook", "verified"},
	{"F12", "features/webhook", "verified"},
	{"F13", "api-references/get-call", "verified"},
	{"F14", "features/webhook", "partly"},
	{"F15", "features/secure-webhook", "verified"},
	{"F16", "features/webhook", "verified"},
	{"F17", "api-references/update-agent", "verified"},
	{"F18", "api-references/create-agent", "verified"},
	{"F19", "api-references/create-agent", "partly"},
	{"F20", "", "control"},
	{"F21", "", "control"},
	// ADR 0049 section T4.2.
	{"F22", "api-references/create-retell-llm", "verified"},
	{"F23", "api-references/create-retell-llm", "partly"},
	{"F24", "build/conversation-flow/custom-function", "verified"},
	{"F25", "build/conversation-flow/custom-function", "partly"},
	{"F26", "build/conversation-flow/custom-function", "verified"},
	{"F27", "build/conversation-flow/custom-function", "partly"},
	{"F28", "", "control"},
	// ADR 0054 section 11.8.
	{"F29", "api-references/import-phone-number", "partly"},
	{"F30", "api-references/import-phone-number", "partly"},
	{"F31", "", "assumed"},
	{"F32", "api-references/get-phone-number", "verified"},
	{"F33", "", "assumed"},
	{"F34", "api-references/delete-phone-number", "partly"},
	{"F35", "", "assumed"},
	{"F36", "", "assumed"},
	{"F37", "", "control"},
	{"F38", "", "assumed"},
	{"F39", "", "assumed"},
}

func TestProvenance(t *testing.T) {
	t.Parallel()
	if errs := checkProvenance(Provenance, routeNames()); len(errs) != 0 {
		for _, err := range errs {
			t.Error(err)
		}
	}
	if len(Provenance) != len(adrTable) {
		t.Fatalf("Provenance has %d entries, want %d", len(Provenance), len(adrTable))
	}
	for i, want := range adrTable {
		got := Provenance[i]
		wantURL := ""
		if want.page != "" {
			wantURL = docs + want.page
		}
		if got.ID != want.id || got.URL != wantURL || got.Status != want.status || got.Date != "2026-12-10" || got.Behavior == "" {
			t.Errorf("entry %d = %+v, want the ID %s, the page %q, the status %s, and the date 2026-12-10", i, got, want.id, wantURL, want.status)
		}
		if (got.Status == "assumed" || got.Status == "control" || got.Status == "partly") && got.Reason == "" {
			t.Errorf("%s has no reason", got.ID)
		}
	}
	for _, r := range []string{"POST /_fake/numbers", "POST /_fake/calls", "POST /_fake/tool-calls"} {
		f := factOf(t, r)
		if f.Status != "control" || f.URL != "" {
			t.Errorf("the route %s has the entry %+v, want the status control and no page", r, f)
		}
	}
	if f := factOf(t, "POST /_fake/numbers"); f.ID != "F20" {
		t.Errorf("POST /_fake/numbers has %s, want F20", f.ID)
	}
	if f := factOf(t, "POST /_fake/calls"); f.ID != "F21" {
		t.Errorf("POST /_fake/calls has %s, want F21", f.ID)
	}
	if f := factOf(t, "POST /_fake/tool-calls"); f.ID != "F28" {
		t.Errorf("POST /_fake/tool-calls has %s, want F28", f.ID)
	}
	// The number routes of ADR 0054 section 11.7.
	for route, id := range map[string]string{
		"POST /import-phone-number":            "F29",
		"GET /get-phone-number/{number}":       "F32",
		"DELETE /delete-phone-number/{number}": "F34",
	} {
		if f := factOf(t, route); f.ID != id {
			t.Errorf("%s has %s, want %s", route, f.ID, id)
		}
	}
	// The fake has no new control route.
	var control []string
	for _, r := range routes {
		if r.control {
			control = append(control, r.method+" "+r.pattern)
		}
	}
	if strings.Join(control, ",") != "POST /_fake/numbers,POST /_fake/calls,POST /_fake/tool-calls" {
		t.Errorf("the control routes are %v, want the three of F20, F21, and F28", control)
	}
}

func factOf(t *testing.T, route string) Fact {
	t.Helper()
	for _, f := range Provenance {
		if strings.Contains(f.Behavior, route) {
			return f
		}
	}
	t.Fatalf("no entry names the route %s", route)
	return Fact{}
}

func TestProvenanceCheckFails(t *testing.T) {
	t.Parallel()
	routes := routeNames()
	for _, c := range []struct {
		name   string
		edit   func([]Fact) []Fact
		routes []string
		want   string
	}{
		{"no date", func(l []Fact) []Fact { l[0].Date = ""; return l }, routes, "date"},
		{"a bad date", func(l []Fact) []Fact { l[0].Date = "10.12.2026"; return l }, routes, "date"},
		{"an unknown status", func(l []Fact) []Fact { l[0].Status = "guess"; return l }, routes, "status"},
		{"a verified entry with no page", func(l []Fact) []Fact { l[0].URL = ""; return l }, routes, "page"},
		{"a partly entry with no page", func(l []Fact) []Fact { l[1].URL = ""; return l }, routes, "page"},
		{"an assumed entry with no reason", func(l []Fact) []Fact { l[8].Reason = ""; return l }, routes, "reason"},
		{"a control entry with no reason", func(l []Fact) []Fact { l[19].Reason = ""; return l }, routes, "reason"},
		{"a control entry with a page", func(l []Fact) []Fact { l[19].URL = docs + "features/webhook"; return l }, routes, "page"},
		{"a route that no entry names", func(l []Fact) []Fact { return l }, append(routes, "DELETE /missing/{id}"), "DELETE /missing/{id}"},
		{"a control route with no entry", func(l []Fact) []Fact { return append(l[:20:20], l[21:]...) }, routes, "POST /_fake/calls"},
		{"the tool control route with no entry", func(l []Fact) []Fact { return l[:27:27] }, routes, "POST /_fake/tool-calls"},
		{"an ID twice", func(l []Fact) []Fact { l[1].ID = "F1"; return l }, routes, "F1"},
		{"no ID", func(l []Fact) []Fact { l[1].ID = ""; return l }, routes, "ID"},
		{"no behavior", func(l []Fact) []Fact { l[1].Behavior = ""; return l }, routes, "behavior"},
		{"a page outside the docs", func(l []Fact) []Fact { l[0].URL = "https://example.com/x"; return l }, routes, "page"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			list := c.edit(append([]Fact(nil), Provenance...))
			errs := checkProvenance(list, c.routes)
			if len(errs) == 0 {
				t.Fatal("checkProvenance found no problem")
			}
			joined := ""
			for _, err := range errs {
				joined += err.Error() + "\n"
			}
			if !strings.Contains(joined, c.want) {
				t.Fatalf("problems %q do not name %q", joined, c.want)
			}
		})
	}
	// An assumed entry with no page and a reason passes (F9).
	if errs := checkProvenance(Provenance[8:9], nil); len(errs) != 0 {
		t.Fatalf("F9 fails: %v", errs)
	}
}

// TestProvenanceNamesTheMetadataLimit follows ADR 0046 section 6.6: the list
// says that the fake does not simulate the events of a metadata-only agent.
func TestProvenanceNamesTheMetadataLimit(t *testing.T) {
	t.Parallel()
	for _, f := range Provenance {
		if strings.Contains(f.Behavior, "basic_attributes_only") && strings.Contains(f.Behavior, "not in the fake") {
			return
		}
	}
	t.Fatal("no entry of Provenance says that the events of an agent with basic_attributes_only are not in the fake")
}

func TestDeleteProvenance(t *testing.T) {
	for _, route := range []string{"DELETE /delete-agent/{agent_id}", "DELETE /delete-retell-llm/{llm_id}"} {
		f := factOf(t, route)
		if f.Status != "assumed" || f.Reason == "" {
			t.Errorf("%s: %+v", route, f)
		}
	}
}
