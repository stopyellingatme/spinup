package devfakes

import (
	"strings"
	"testing"
)

func validFacts() []Fact {
	return []Fact{
		{ID: "A1", Behavior: "`GET /items` answers 200 with a list.", URL: "https://www.rfc-editor.org/rfc/rfc9110.txt", Date: "2026-12-10", Status: "verified"},
		{ID: "A2", Behavior: "`POST /items` answers 201.", URL: "https://www.rfc-editor.org/rfc/rfc9110.txt", Reason: "The status of a copy is a guess.", Date: "2026-12-10", Status: "partly"},
		{ID: "A3", Behavior: "An unknown ID answers 404.", Reason: "404 is the usual status.", Date: "2026-12-10", Status: "assumed"},
		{ID: "A4", Behavior: "`POST /_fake/items` makes an item.", Reason: "A developer needs an item in dev.", Date: "2026-12-10", Status: "control"},
	}
}

var validRoutes = []string{"GET /items", "POST /items", "POST /_fake/items"}

func TestCheckFactsPasses(t *testing.T) {
	t.Parallel()
	if err := CheckFacts(validFacts(), validRoutes); err != nil {
		t.Fatalf("CheckFacts: %v", err)
	}
	if err := CheckFacts(validFacts(), nil); err != nil {
		t.Fatalf("CheckFacts with no route: %v", err)
	}
}

func TestCheckFactsFails(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		edit   func([]Fact) []Fact
		routes []string
		want   string
	}{
		{"no ID", func(l []Fact) []Fact { l[1].ID = ""; return l }, validRoutes, "no ID"},
		{"an ID twice", func(l []Fact) []Fact { l[1].ID = "A1"; return l }, validRoutes, "A1"},
		{"an unknown status", func(l []Fact) []Fact { l[0].Status = "guess"; return l }, validRoutes, "status"},
		{"a verified entry with no URL", func(l []Fact) []Fact { l[0].URL = ""; return l }, validRoutes, "page"},
		{"a partly entry with no URL", func(l []Fact) []Fact { l[1].URL = ""; return l }, validRoutes, "page"},
		{"a verified entry with no date", func(l []Fact) []Fact { l[0].Date = ""; return l }, validRoutes, "date"},
		{"a date in another form", func(l []Fact) []Fact { l[0].Date = "10.12.2026"; return l }, validRoutes, "date"},
		{"an assumed entry with no reason", func(l []Fact) []Fact { l[2].Reason = " "; return l }, validRoutes, "reason"},
		{"a control entry with no reason", func(l []Fact) []Fact { l[3].Reason = ""; return l }, validRoutes, "reason"},
		{"a control entry with a page", func(l []Fact) []Fact { l[3].URL = "https://www.rfc-editor.org/rfc/rfc9110.txt"; return l }, validRoutes, "page"},
		{"no behavior", func(l []Fact) []Fact { l[1].Behavior = ""; return l }, validRoutes, "behavior"},
		{"a route that no entry names", func(l []Fact) []Fact { return l }, append(append([]string(nil), validRoutes...), "DELETE /items/{id}"), "DELETE /items/{id}"},
		{"a route named only as a prefix", func(l []Fact) []Fact { l[0].Behavior = "`GET /items/{id}` answers 200."; return l }, validRoutes, "GET /items"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := CheckFacts(c.edit(validFacts()), c.routes)
			if err == nil {
				t.Fatal("CheckFacts found no problem")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %q does not name %q", err, c.want)
			}
			if !strings.Contains(err.Error(), "\nTry: ") {
				t.Errorf("error %q has no Try: line", err)
			}
		})
	}
}
