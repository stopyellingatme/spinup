package devfakes

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Fact is one behavior of a fake and its source. The fields and the status names
// are those of ADR 0046 section 6.4.
//
// Status is "verified" (the page states the behavior), "partly" (the page states a
// part, and the entry says which part is a guess), "assumed" (no page states it, and
// Reason says why the fake behaves so), or "control" (a route of the fake itself,
// with no page and with a Reason).
type Fact struct {
	// ID names the entry, for example "O1".
	ID string
	// Behavior describes what the fake does. It names each route in backticks,
	// for example `POST /token`.
	Behavior string
	// URL is the page of the source. It is required for "verified" and "partly",
	// and empty for "control".
	URL string
	// Reason says why the fake behaves so. It is required for "assumed" and "control".
	Reason string
	// Date is the day that the page was read or the choice was made, for example 2026-12-10.
	Date string
	// Status is "verified", "partly", "assumed", or "control".
	Status string
}

var factDate = regexp.MustCompile(`^20[0-9]{2}-[01][0-9]-[0-3][0-9]$`)

// CheckFacts returns an error for each entry that breaks a rule of ADR 0046 section 6.4,
// and for each route of routes that no entry names. A route has the form "METHOD pattern",
// and an entry names it in backticks. It returns nil when the list is valid.
func CheckFacts(facts []Fact, routes []string) error {
	var errs []error
	seen := map[string]bool{}
	for i, f := range facts {
		name := f.ID
		if strings.TrimSpace(f.ID) == "" {
			name = fmt.Sprintf("entry %d", i+1)
			errs = append(errs, fmt.Errorf("%s has no ID", name))
		} else if seen[f.ID] {
			errs = append(errs, fmt.Errorf("the ID %s is used twice", f.ID))
		}
		seen[f.ID] = true
		if strings.TrimSpace(f.Behavior) == "" {
			errs = append(errs, fmt.Errorf("%s has no behavior", name))
		}
		if !factDate.MatchString(f.Date) {
			errs = append(errs, fmt.Errorf("%s has no date in the form 2026-12-10", name))
		}
		switch f.Status {
		case "verified", "partly":
			if strings.TrimSpace(f.URL) == "" {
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
		for _, f := range facts {
			if strings.Contains(f.Behavior, "`"+r+"`") || strings.Contains(f.Behavior, "`"+r+" ") {
				named = true
				break
			}
		}
		if !named {
			errs = append(errs, fmt.Errorf("no entry names the route %s", r))
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("devfakes: the provenance list breaks a rule of ADR 0046 section 6.4:\n%w\nTry: correct each entry above, or add an entry that names each route of the fake", errors.Join(errs...))
}
