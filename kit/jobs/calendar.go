package jobs

import (
	"fmt"
	"time"

	// The embedded zone database makes time.LoadLocation work in an image
	// with no zone files (ADR 0051 section 2.6).
	_ "time/tzdata"
)

// CatchUpLimit is the maximum age of an occurrence that a schedule inserts late.
//
// River deletes a finished job row 24 hours after it finished, and the row is
// the guard against a second insert. The limit stays one hour below that time.
const CatchUpLimit = 23 * time.Hour

// calendarForm is the form of a [Calendar] rule. The zero form is not valid.
type calendarForm uint8

const (
	formNone calendarForm = iota
	formHourly
	formDaily
	formWeekly
)

// Calendar is a rule that names instants by the wall clock of one time zone.
// The zero value is not valid. Make a value with Hourly, Daily, or Weekly.
//
// A Daily or Weekly rule gives one occurrence on each local date that it names:
// the first instant of that date whose wall clock is at or after hour:minute.
// At a clock change that skips hour:minute, the occurrence is the first instant
// after the change. At a clock change that repeats hour:minute, the occurrence
// is the first of the two instants. A local date that the zone does not have
// gives no occurrence.
//
// An Hourly rule gives each instant with second 0 whose wall-clock minute is
// minute. An hour that occurs two times runs two times, and an hour that does
// not exist does not run.
type Calendar struct {
	form   calendarForm
	day    time.Weekday
	hour   int
	minute int
	loc    *time.Location
}

// Hourly is the rule "each hour at this minute". It panics when minute is not in 0 to 59.
func Hourly(minute int) Calendar {
	if minute < 0 || minute > 59 {
		panic(fmt.Sprintf("jobs: Hourly(%d): the minute must be in 0 to 59", minute))
	}
	return Calendar{form: formHourly, minute: minute}
}

// Daily is the rule "each day at hour:minute". It panics when hour is not in 0 to 23 or minute is not in 0 to 59.
func Daily(hour, minute int) Calendar {
	if hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		panic(fmt.Sprintf("jobs: Daily(%d, %d): the hour must be in 0 to 23 and the minute in 0 to 59", hour, minute))
	}
	return Calendar{form: formDaily, hour: hour, minute: minute}
}

// Weekly is the rule "each week on day at hour:minute". It panics on a value out of range.
func Weekly(day time.Weekday, hour, minute int) Calendar {
	if day < time.Sunday || day > time.Saturday || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		panic(fmt.Sprintf("jobs: Weekly(%d, %d, %d): the day must be in time.Sunday to time.Saturday, the hour in 0 to 23, and the minute in 0 to 59", day, hour, minute))
	}
	return Calendar{form: formWeekly, day: day, hour: hour, minute: minute}
}

// In returns the rule in the zone loc. A rule with no zone is in UTC. It panics when loc is nil.
func (c Calendar) In(loc *time.Location) Calendar {
	if loc == nil {
		panic("jobs: Calendar.In(nil): the zone is nil. Pass a *time.Location from time.LoadLocation")
	}
	c.loc = loc
	return c
}

// Next returns the first occurrence after t. An occurrence at t is not after t.
//
// Next is a pure function. The result is in UTC and has no part below one minute.
// It panics on the zero Calendar.
func (c Calendar) Next(t time.Time) time.Time {
	c.mustBeValid()
	if c.form == formHourly {
		return c.hourly(t.Truncate(time.Minute).Add(time.Minute), time.Minute)
	}
	return c.nearest(t, true)
}

// Prev returns the last occurrence that is not after t.
//
// Prev is a pure function. The result is in UTC and has no part below one minute.
// It panics on the zero Calendar.
func (c Calendar) Prev(t time.Time) time.Time {
	c.mustBeValid()
	if c.form == formHourly {
		return c.hourly(t.Truncate(time.Minute), -time.Minute)
	}
	return c.nearest(t, false)
}

func (c Calendar) mustBeValid() {
	if c.form == formNone {
		panic("jobs: the Calendar is the zero value. Make it with jobs.Hourly, jobs.Daily, or jobs.Weekly")
	}
}

func (c Calendar) location() *time.Location {
	if c.loc == nil {
		return time.UTC
	}
	return c.loc
}

// hourlySearch bounds the search of an Hourly rule. Two occurrences are at most
// one hour plus the size of a clock change apart.
const hourlySearch = 24 * 60

// hourly steps from the whole minute x by step until the wall-clock minute in
// the zone is c.minute (ADR 0051 section 2.4).
func (c Calendar) hourly(x time.Time, step time.Duration) time.Time {
	loc := c.location()
	for range hourlySearch {
		if x.In(loc).Minute() == c.minute {
			return x.UTC()
		}
		x = x.Add(step)
	}
	panic(fmt.Sprintf("jobs: no occurrence of Hourly(%d) in one day of the zone %s", c.minute, loc))
}

// The windows of local dates that Next and Prev read. A zone can skip a whole
// date, so a Daily rule reads three dates on each side, and a Weekly rule reads
// fifteen.
const (
	dailyWindow  = 3
	weeklyWindow = 15
)

// nearest returns the first occurrence after t (after is true) or the last
// occurrence that is not after t, for a Daily or Weekly rule.
func (c Calendar) nearest(t time.Time, after bool) time.Time {
	loc := c.location()
	lt := t.In(loc)
	window := dailyWindow
	if c.form == formWeekly {
		window = weeklyWindow
	}
	var best time.Time
	for i := -window; i <= window; i++ {
		date := time.Date(lt.Year(), lt.Month(), lt.Day()+i, 0, 0, 0, 0, time.UTC)
		if c.form == formWeekly && date.Weekday() != c.day {
			continue
		}
		occ, ok := c.onDate(date)
		if !ok {
			continue
		}
		switch {
		case after && occ.After(t) && (best.IsZero() || occ.Before(best)):
			best = occ
		case !after && !occ.After(t) && (best.IsZero() || occ.After(best)):
			best = occ
		}
	}
	if best.IsZero() {
		panic(fmt.Sprintf("jobs: no occurrence of the calendar rule near %s in the zone %s", t.UTC().Format(time.RFC3339), loc))
	}
	return best
}

// zonePeriod is one period of a zone with one offset. A zero start or end has no bound.
type zonePeriod struct {
	start, end time.Time
	offset     time.Duration
}

func (p zonePeriod) contains(x time.Time) bool {
	return (p.start.IsZero() || !x.Before(p.start)) && (p.end.IsZero() || x.Before(p.end))
}

func periodAt(x time.Time) zonePeriod {
	_, off := x.Zone()
	start, end := x.ZoneBounds()
	return zonePeriod{start: start, end: end, offset: time.Duration(off) * time.Second}
}

// wallClock returns the wall clock of x in loc as a UTC reading.
func wallClock(x time.Time, loc *time.Location) time.Time {
	l := x.In(loc)
	return time.Date(l.Year(), l.Month(), l.Day(), l.Hour(), l.Minute(), l.Second(), l.Nanosecond(), time.UTC)
}

func sameDate(a, b time.Time) bool {
	return a.Year() == b.Year() && a.YearDay() == b.YearDay()
}

// onDate returns the occurrence of a Daily or Weekly rule on the local date of
// date (a UTC midnight). It does not trust time.Date at a clock change: it reads
// the periods of the zone around the date and checks the wall clock of each
// candidate (ADR 0051 sections 2.3 and 2.5).
func (c Calendar) onDate(date time.Time) (time.Time, bool) {
	loc := c.location()
	want := date.Add(time.Duration(c.hour)*time.Hour + time.Duration(c.minute)*time.Minute)
	guess := time.Date(date.Year(), date.Month(), date.Day(), c.hour, c.minute, 0, 0, loc)
	cur := periodAt(guess)
	periods := []zonePeriod{cur}
	if !cur.start.IsZero() {
		periods = append(periods, periodAt(cur.start.Add(-time.Nanosecond)))
	}
	if !cur.end.IsZero() {
		periods = append(periods, periodAt(cur.end))
	}

	// The wall clock reads hour:minute in each period whose offset puts that
	// reading inside the period. A repeated time gives two candidates.
	var best time.Time
	for _, p := range periods {
		x := want.Add(-p.offset)
		if !p.contains(x) || !wallClock(x, loc).Equal(want) {
			continue
		}
		if best.IsZero() || x.Before(best) {
			best = x
		}
	}
	if !best.IsZero() {
		return best.UTC(), true
	}

	// The wall clock skips hour:minute on this date. The occurrence is the
	// first instant after the jump, when that instant is still on the date.
	for _, p := range periods {
		b := p.start
		if b.IsZero() {
			continue
		}
		if !wallClock(b.Add(-time.Nanosecond), loc).Before(want) {
			continue
		}
		if r := b.Truncate(time.Minute); r.Before(b) {
			b = r.Add(time.Minute)
		}
		w := wallClock(b, loc)
		if w.Before(want) || !sameDate(w, date) {
			continue
		}
		if best.IsZero() || b.Before(best) {
			best = b
		}
	}
	if best.IsZero() {
		return time.Time{}, false
	}
	return best.UTC(), true
}
