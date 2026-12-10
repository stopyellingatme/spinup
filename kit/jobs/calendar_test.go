package jobs_test

import (
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/jobs"
)

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func utc(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// checkResult fails when r is not in UTC or has a part below one minute (ADR 0051 section 2.1).
func checkResult(t *testing.T, what string, r time.Time) {
	t.Helper()
	if r.Location() != time.UTC || r.Second() != 0 || r.Nanosecond() != 0 {
		t.Fatalf("%s = %s, want a UTC time with no part below one minute", what, r)
	}
}

// TestCalendarCases holds the cases of ADR 0051 sections 2.3, 2.4, and 7.4.
func TestCalendarCases(t *testing.T) {
	t.Parallel()
	ny := mustZone(t, "America/New_York")
	berlin := mustZone(t, "Europe/Berlin")
	kolkata := mustZone(t, "Asia/Kolkata")
	lordHowe := mustZone(t, "Australia/Lord_Howe")
	auckland := mustZone(t, "Pacific/Auckland")

	cases := []struct {
		name string
		cal  jobs.Calendar
		next bool
		at   string
		want string
	}{
		// A time that does not exist: the first instant after the jump.
		{"New York 02:30 does not exist", jobs.Daily(2, 30).In(ny), true, "2026-03-08T05:00:00Z", "2026-03-08T07:00:00Z"},
		{"New York 02:30 does not exist, Prev", jobs.Daily(2, 30).In(ny), false, "2026-03-08T12:00:00Z", "2026-03-08T07:00:00Z"},
		{"New York after the jump", jobs.Daily(2, 30).In(ny), true, "2026-03-08T07:00:00Z", "2026-03-09T06:30:00Z"},
		// A time that occurs twice: the first instant only.
		{"New York 01:30 occurs twice", jobs.Daily(1, 30).In(ny), true, "2026-11-01T04:00:00Z", "2026-11-01T05:30:00Z"},
		{"New York the second 01:30 gives no occurrence", jobs.Daily(1, 30).In(ny), true, "2026-11-01T05:30:00Z", "2026-11-02T06:30:00Z"},
		{"New York the second 01:30, Prev", jobs.Daily(1, 30).In(ny), false, "2026-11-01T06:30:00Z", "2026-11-01T05:30:00Z"},
		{"Berlin 02:30 does not exist", jobs.Daily(2, 30).In(berlin), true, "2026-03-28T23:00:00Z", "2026-03-29T01:00:00Z"},
		{"Berlin 02:30 does not exist, Prev", jobs.Daily(2, 30).In(berlin), false, "2026-03-29T01:00:00Z", "2026-03-29T01:00:00Z"},
		{"Berlin 02:30 occurs twice", jobs.Daily(2, 30).In(berlin), true, "2026-10-24T22:00:00Z", "2026-10-25T00:30:00Z"},
		{"Berlin the second 02:30 gives no occurrence", jobs.Daily(2, 30).In(berlin), true, "2026-10-25T00:30:00Z", "2026-10-26T01:30:00Z"},
		// Hourly in a zone whose offset is not a whole hour.
		{"Kolkata hourly", jobs.Hourly(0).In(kolkata), true, "2026-06-15T07:00:00Z", "2026-06-15T07:30:00Z"},
		{"Kolkata hourly, Prev", jobs.Hourly(0).In(kolkata), false, "2026-06-15T07:29:59Z", "2026-06-15T06:30:00Z"},
		{"Kolkata hourly at an occurrence", jobs.Hourly(0).In(kolkata), true, "2026-06-15T07:30:00Z", "2026-06-15T08:30:00Z"},
		// Lord Howe moves its clock by 30 minutes. The clock goes from 02:00 to
		// 02:30 on 2026-10-04, so the hour 02:00 does not exist.
		{"Lord Howe forward", jobs.Hourly(0).In(lordHowe), true, "2026-10-03T14:30:00Z", "2026-10-03T16:00:00Z"},
		{"Lord Howe forward, Prev", jobs.Hourly(0).In(lordHowe), false, "2026-10-03T15:59:00Z", "2026-10-03T14:30:00Z"},
		// The clock goes from 02:00 back to 01:30 on 2026-04-05, so 01:45 occurs twice.
		{"Lord Howe back, the first 01:45", jobs.Hourly(45).In(lordHowe), true, "2026-04-04T14:00:00Z", "2026-04-04T14:45:00Z"},
		{"Lord Howe back, the second 01:45", jobs.Hourly(45).In(lordHowe), true, "2026-04-04T14:45:00Z", "2026-04-04T15:15:00Z"},
		{"Lord Howe back, 02:00 after the repeat", jobs.Hourly(0).In(lordHowe), true, "2026-04-04T14:00:00Z", "2026-04-04T15:30:00Z"},
		// Weekly across a change of the year.
		{"weekly in UTC, Prev across the year", jobs.Weekly(time.Wednesday, 9, 0), false, "2026-01-02T12:00:00Z", "2025-12-31T09:00:00Z"},
		{"weekly in UTC, Next across the year", jobs.Weekly(time.Wednesday, 9, 0), true, "2025-12-31T09:00:00Z", "2026-01-07T09:00:00Z"},
		{"weekly in Auckland, the local year is new", jobs.Weekly(time.Thursday, 8, 0).In(auckland), false, "2026-01-01T00:00:00Z", "2025-12-31T19:00:00Z"},
		{"weekly in Auckland, Next", jobs.Weekly(time.Thursday, 8, 0).In(auckland), true, "2025-12-31T19:00:00Z", "2026-01-07T19:00:00Z"},
		// A rule with no zone is in UTC. An occurrence at t is not after t.
		{"daily in UTC at an occurrence", jobs.Daily(8, 0), true, "2026-06-15T08:00:00Z", "2026-06-16T08:00:00Z"},
		{"daily in UTC at an occurrence, Prev", jobs.Daily(8, 0), false, "2026-06-15T08:00:00Z", "2026-06-15T08:00:00Z"},
		{"daily in UTC, a time with seconds", jobs.Daily(8, 0), false, "2026-06-15T07:59:59.999Z", "2026-06-14T08:00:00Z"},
	}
	for _, tc := range cases {
		at, want := utc(tc.at), utc(tc.want)
		var got time.Time
		if tc.next {
			got = tc.cal.Next(at)
		} else {
			got = tc.cal.Prev(at)
		}
		checkResult(t, tc.name, got)
		if !got.Equal(want) {
			t.Errorf("%s: got %s, want %s", tc.name, got.Format(time.RFC3339), tc.want)
		}
	}
}

func TestCalendarPanics(t *testing.T) {
	t.Parallel()
	for name, f := range map[string]func(){
		"Hourly(-1)":             func() { jobs.Hourly(-1) },
		"Hourly(60)":             func() { jobs.Hourly(60) },
		"Daily(-1, 0)":           func() { jobs.Daily(-1, 0) },
		"Daily(24, 0)":           func() { jobs.Daily(24, 0) },
		"Daily(0, -1)":           func() { jobs.Daily(0, -1) },
		"Daily(0, 60)":           func() { jobs.Daily(0, 60) },
		"Weekly(-1, 0, 0)":       func() { jobs.Weekly(-1, 0, 0) },
		"Weekly(7, 0, 0)":        func() { jobs.Weekly(7, 0, 0) },
		"Weekly(Monday, 24, 0)":  func() { jobs.Weekly(time.Monday, 24, 0) },
		"Weekly(Monday, 0, 60)":  func() { jobs.Weekly(time.Monday, 0, 60) },
		"Weekly(Monday, -1, 0)":  func() { jobs.Weekly(time.Monday, -1, 0) },
		"In(nil)":                func() { jobs.Daily(8, 0).In(nil) },
		"the zero Calendar Next": func() { jobs.Calendar{}.Next(time.Now()) },
		"the zero Calendar Prev": func() { jobs.Calendar{}.Prev(time.Now()) },
	} {
		mustPanic(t, name, f)
	}
}

// propertyZones is the fixed zone list of the property test. It has zones on
// each side of the date line (Pacific/Kiritimati, Pacific/Auckland,
// Pacific/Chatham; Pacific/Pago_Pago, Pacific/Honolulu), a zone with a clock
// change of 30 minutes (Australia/Lord_Howe), and offsets that are not a whole
// hour (Asia/Kolkata, Asia/Kathmandu, America/St_Johns, Pacific/Chatham).
var propertyZones = []string{
	"UTC",
	"America/New_York",
	"America/St_Johns",
	"America/Santiago",
	"Europe/Berlin",
	"Europe/London",
	"Asia/Kolkata",
	"Asia/Kathmandu",
	"Australia/Lord_Howe",
	"Pacific/Auckland",
	"Pacific/Chatham",
	"Pacific/Kiritimati",
	"Pacific/Apia",
	"Pacific/Pago_Pago",
	"Pacific/Honolulu",
}

// TestCalendarProperty is the property test of ADR 0051 section 7.4.
func TestCalendarProperty(t *testing.T) {
	t.Parallel()
	rules := map[string]jobs.Calendar{
		"Hourly(0)":              jobs.Hourly(0),
		"Hourly(45)":             jobs.Hourly(45),
		"Daily(0, 0)":            jobs.Daily(0, 0),
		"Daily(1, 30)":           jobs.Daily(1, 30),
		"Daily(2, 30)":           jobs.Daily(2, 30),
		"Daily(23, 59)":          jobs.Daily(23, 59),
		"Weekly(Sunday, 2, 30)":  jobs.Weekly(time.Sunday, 2, 30),
		"Weekly(Saturday, 0, 0)": jobs.Weekly(time.Saturday, 0, 0),
	}
	start := utc("2026-01-01T00:00:00Z")
	end := utc("2027-01-01T00:00:00Z")
	moments := []time.Duration{0, time.Hour + 47*time.Minute + 13*time.Second, 13*time.Hour + 30*time.Minute, 23*time.Hour + 59*time.Minute + 59*time.Second}
	for _, name := range propertyZones {
		loc := mustZone(t, name)
		for day := start; day.Before(end); day = day.AddDate(0, 0, 1) {
			if _, off := day.In(loc).Zone(); off%(15*60) != 0 {
				t.Errorf("%s: the offset on %s is %d seconds, not a multiple of 15 minutes", name, day.Format(time.DateOnly), off)
			}
			for rule, base := range rules {
				cal := base.In(loc)
				for _, m := range moments {
					at := day.Add(m)
					next, prev := cal.Next(at), cal.Prev(at)
					checkResult(t, rule+" Next", next)
					checkResult(t, rule+" Prev", prev)
					if !next.After(at) {
						t.Fatalf("%s %s: Next(%s) = %s is not after it", name, rule, at, next)
					}
					if prev.After(at) {
						t.Fatalf("%s %s: Prev(%s) = %s is after it", name, rule, at, prev)
					}
					if back := cal.Prev(next); !back.Equal(next) {
						t.Fatalf("%s %s: Prev(Next(%s)) = %s, want %s", name, rule, at, back, next)
					}
					if fwd := cal.Next(prev); !fwd.After(at) {
						t.Fatalf("%s %s: Next(Prev(%s)) = %s skips an occurrence", name, rule, at, fwd)
					}
				}
			}
		}
		// Each local date has exactly one occurrence of a Daily rule.
		for _, rule := range []string{"Daily(0, 0)", "Daily(1, 30)", "Daily(2, 30)", "Daily(23, 59)"} {
			cal := rules[rule].In(loc)
			seen := map[string]int{}
			for occ := cal.Next(start); occ.Before(end); occ = cal.Next(occ) {
				seen[occ.In(loc).Format(time.DateOnly)]++
			}
			first, last := start.In(loc), end.Add(-time.Nanosecond).In(loc)
			for d := time.Date(first.Year(), first.Month(), first.Day()+1, 0, 0, 0, 0, time.UTC); d.Before(time.Date(last.Year(), last.Month(), last.Day(), 0, 0, 0, 0, time.UTC)); d = d.AddDate(0, 0, 1) {
				if n := seen[d.Format(time.DateOnly)]; n != 1 {
					t.Errorf("%s %s: the local date %s has %d occurrences, want 1", name, rule, d.Format(time.DateOnly), n)
				}
			}
			for date, n := range seen {
				if n != 1 {
					t.Errorf("%s %s: the local date %s has %d occurrences, want 1", name, rule, date, n)
				}
			}
		}
	}
}

// TestCalendarRetention compares the constants of ADR 0051 section 4.8.
func TestCalendarRetention(t *testing.T) {
	t.Parallel()
	completed, cancelled, discarded := jobs.RetentionTimes()
	smallest := min(completed, cancelled, discarded)
	if smallest <= 0 {
		t.Fatalf("a retention time is not set: %s, %s, %s", completed, cancelled, discarded)
	}
	if jobs.CatchUpLimit+time.Hour > smallest {
		t.Fatalf("CatchUpLimit %s plus one hour is more than the smallest retention time %s", jobs.CatchUpLimit, smallest)
	}
}
