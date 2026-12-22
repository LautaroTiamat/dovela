package schedule

import (
	"errors"
	"fmt"
	"hash/fnv"
	"math/bits"
	"strconv"
	"strings"
	"time"

	// A container image without the time zone database still knows the zones.
	_ "time/tzdata"
)

// Schedule says when a task runs.
type Schedule interface {
	// Next returns the first occurrence after after, or the zero time when
	// there are no more. It depends on nothing but after.
	Next(after time.Time) time.Time
}

// Cron is the schedule of a cron expression in a time zone. See ParseCron.
type Cron struct {
	minute, hour, dom, month, dow uint64 // bit n: the value n matches
	// anyDom and anyDow: the field starts with *, so it does not restrict
	// the days on its own.
	anyDom, anyDow bool
	loc            *time.Location
	expr           string
}

// field is one of the five fields of a cron expression.
type field struct {
	name     string
	min, max int
	names    []string // of min, min+1...
}

var fields = [5]field{
	{name: "minute", max: 59},
	{name: "hour", max: 23},
	{name: "day of the month", min: 1, max: 31},
	{name: "month", min: 1, max: 12, names: []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}},
	{name: "day of the week", max: 7, names: []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}},
}

var macros = map[string]string{
	"@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *",
	"@monthly": "0 0 1 * *",
	"@weekly":  "0 0 * * 0",
	"@daily":   "0 0 * * *", "@midnight": "0 0 * * *",
	"@hourly": "0 * * * *",
}

// allHours is the hour field that matches every hour.
const allHours = 1<<24 - 1

// ParseCron reads a cron expression with the classic five fields, whose
// times are in loc (UTC if nil):
//
//	minute (0-59)  hour (0-23)  day of the month (1-31)  month (1-12)  day of the week (0-7, 0 and 7 are Sunday)
//
// Each is *, a value, a range (1-5), a step (*/15, 10-50/5) or a list of
// them (1,15,30-40). Months and days of the week also take their names in
// English (jan, mon). @yearly, @monthly, @weekly, @daily and @hourly are
// accepted too. As in every cron, when both the day of the month and the day
// of the week are restricted, a day that matches either one counts.
//
// When the clocks go forward, an occurrence in the hour that does not exist
// happens at the moment of the change. When they go back, an occurrence in the
// hour that repeats happens once, the first time. An expression that matches
// every hour (*/10 * * * *) follows the real time instead: it keeps its pace
// through both changes.
func ParseCron(expr string, loc *time.Location) (*Cron, error) {
	if loc == nil {
		loc = time.UTC
	}
	expr = strings.Join(strings.Fields(expr), " ")
	c := &Cron{loc: loc, expr: expr}
	full := expr
	if strings.HasPrefix(expr, "@") {
		m, ok := macros[strings.ToLower(expr)]
		if !ok {
			return nil, fmt.Errorf("schedule: unknown cron expression %q: use @yearly, @monthly, @weekly, @daily, @hourly or five fields; for intervals, see Scheduler.Every", expr)
		}
		full = m
	}
	fs := strings.Fields(full)
	if len(fs) != len(fields) {
		return nil, fmt.Errorf("schedule: cron expression %q has %d fields, not 5 (minute, hour, day of the month, month, day of the week)", expr, len(fs))
	}
	for i, dst := range []*uint64{&c.minute, &c.hour, &c.dom, &c.month, &c.dow} {
		set, err := fields[i].parse(fs[i])
		if err != nil {
			return nil, fmt.Errorf("schedule: cron expression %q: %w", expr, err)
		}
		*dst = set
	}
	c.dow = c.dow&(1<<7-1) | c.dow>>7 // 7 is Sunday too
	c.anyDom, c.anyDow = fs[2][0] == '*', fs[4][0] == '*'
	if c.Next(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)).IsZero() {
		return nil, fmt.Errorf("schedule: cron expression %q never matches: no year has that date", expr)
	}
	return c, nil
}

// parse reads one field into the set of its values.
func (f field) parse(s string) (uint64, error) {
	var set uint64
	for part := range strings.SplitSeq(s, ",") {
		span, stepText, stepped := strings.Cut(part, "/")
		lo, hi := f.min, f.max
		if span != "*" {
			from, to, isRange := strings.Cut(span, "-")
			var err error
			if lo, err = f.value(from); err != nil {
				return 0, err
			}
			switch {
			case isRange:
				if hi, err = f.value(to); err != nil {
					return 0, err
				}
				if hi == 0 && lo > 0 && f.max == 7 {
					hi = 7 // sat-sun
				}
				if hi < lo {
					return 0, fmt.Errorf("%s: the range %q goes backwards", f.name, span)
				}
			case !stepped:
				hi = lo
			case f.max == 7:
				hi = 6
			}
		}
		step := 1
		if stepped {
			var err error
			if step, err = strconv.Atoi(stepText); err != nil || step < 1 {
				return 0, fmt.Errorf("%s: %q is not a step", f.name, stepText)
			}
			// */90 in the minutes would silently mean once an hour.
			if step > f.max {
				return 0, fmt.Errorf("%s: the step %d is larger than the field (%d-%d)", f.name, step, f.min, f.max)
			}
		}
		if f.max == 7 && span == "*" {
			hi = 6 // Sunday once, or */2 would match it as 0 and leave 7 out
		}
		for v := lo; v <= hi; v += step {
			set |= 1 << v
		}
	}
	return set, nil
}

func (f field) value(s string) (int, error) {
	for i, n := range f.names {
		if strings.EqualFold(s, n) {
			return f.min + i, nil
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < f.min || n > f.max || s[0] == '+' {
		return 0, fmt.Errorf("%s: %q is not a value from %d to %d", f.name, s, f.min, f.max)
	}
	return n, nil
}

// String is the expression with its time zone.
func (c *Cron) String() string { return c.expr + " (" + c.loc.String() + ")" }

// searchYears is how far Next looks: the longest wait is for a February 29
// across a century that is not a leap year, 8 years.
const searchYears = 9

// Next implements Schedule.
func (c *Cron) Next(after time.Time) time.Time {
	if c.hour == allHours {
		return c.nextReal(after)
	}
	return c.nextWall(after)
}

// nextWall looks for the occurrences by the date and time that the clocks of
// the zone show, then for the moment when they show it.
func (c *Cron) nextWall(after time.Time) time.Time {
	local := after.In(c.loc)
	y, mo, d := local.Date()
	h, mi := local.Hour(), local.Minute()+1
	for last := y + searchYears; y <= last; {
		if c.month&(1<<mo) == 0 {
			mo, d, h, mi = mo+1, 1, 0, 0
			if mo > 12 {
				y, mo = y+1, 1
			}
			continue
		}
		if d > daysIn(y, mo) {
			d, h, mi = 1, 0, 0
			if mo++; mo > 12 {
				y, mo = y+1, 1
			}
			continue
		}
		if c.day(y, mo, d) {
			for ; h < 24; h, mi = h+1, 0 {
				if c.hour&(1<<h) == 0 {
					continue
				}
				for m := nextBit(c.minute, mi); m < 60; m = nextBit(c.minute, m+1) {
					// Not after it: the hour that repeats, the second time.
					if t := moment(y, mo, d, h, m, c.loc); t.After(after) {
						return t
					}
				}
			}
		}
		d, h, mi = d+1, 0, 0
	}
	return time.Time{}
}

// nextReal looks for the occurrences minute by minute of real time.
func (c *Cron) nextReal(after time.Time) time.Time {
	local := after.In(c.loc)
	// To the start of the next minute that the clocks show.
	t := local.Add(time.Minute - time.Duration(local.Second())*time.Second - time.Duration(local.Nanosecond()))
	for last := local.Year() + searchYears; ; {
		y, mo, d := t.Date()
		if y > last {
			return time.Time{}
		}
		switch {
		case c.month&(1<<mo) == 0:
			t = laterOf(t, moment(y, mo+1, 1, 0, 0, c.loc))
		case !c.day(y, mo, d):
			t = laterOf(t, moment(y, mo, d+1, 0, 0, c.loc))
		default:
			m := nextBit(c.minute, t.Minute())
			if m == t.Minute() {
				return t
			}
			// At most to the end of the hour, where the clocks may change.
			t = t.Add(time.Duration(min(m, 60)-t.Minute()) * time.Minute)
		}
	}
}

// laterOf is next, or a minute after t if the clocks going back put it
// before.
func laterOf(t, next time.Time) time.Time {
	if next.After(t) {
		return next
	}
	return t.Add(time.Minute)
}

// day reports whether the date matches.
func (c *Cron) day(y int, mo time.Month, d int) bool {
	dom := c.dom&(1<<d) != 0
	dow := c.dow&(1<<time.Date(y, mo, d, 0, 0, 0, 0, time.UTC).Weekday()) != 0
	if c.anyDom || c.anyDow {
		return dom && dow
	}
	return dom || dow
}

// nextBit is the first value of set from from on, or 64.
func nextBit(set uint64, from int) int {
	return bits.TrailingZeros64(set >> from << from)
}

func daysIn(y int, mo time.Month) int { return time.Date(y, mo+1, 0, 0, 0, 0, 0, time.UTC).Day() }

// moment is when the clocks of loc show a date and time: the first time, if
// they show it twice, and the moment they skip it, if they never do.
// time.Date does not say which one it picks.
func moment(y int, mo time.Month, d, h, mi int, loc *time.Location) time.Time {
	t := time.Date(y, mo, d, h, mi, 0, 0, loc)
	wall := time.Date(y, mo, d, h, mi, 0, 0, time.UTC).Unix()
	start, end := t.ZoneBounds()
	_, offset := t.Zone()
	shown := t.Unix()+int64(offset) == wall
	if !start.IsZero() {
		_, before := start.Add(-time.Second).Zone()
		if at := wall - int64(before); at < start.Unix() {
			return time.Unix(at, 0).In(loc) // before the clocks went back
		}
		if !shown && wall < start.Unix()+int64(offset) {
			return start // skipped when this zone began
		}
	}
	if !shown && !end.IsZero() {
		return end // skipped when it ended
	}
	return t
}

// every is a schedule of intervals.
type every struct {
	d, phase time.Duration
}

// newEvery returns the schedule of the task called name, every d. The name
// decides the moment within the interval, so that restarts do not move it and
// the tasks of the same interval do not all start together.
func newEvery(name string, d time.Duration) (every, error) {
	if d < time.Second {
		return every{}, errors.New("the interval must be a second or longer")
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(name))
	phase := time.Duration(h.Sum64()%uint64(d)) / time.Second * time.Second
	return every{d: d, phase: phase}, nil
}

func (e every) Next(after time.Time) time.Time {
	since := after.Add(-e.phase).Sub(epoch)
	n := since / e.d
	if since < 0 && since%e.d != 0 {
		n--
	}
	return epoch.Add((n+1)*e.d + e.phase)
}

var epoch = time.Unix(0, 0).UTC()

func (e every) String() string {
	s := e.d.String()
	if strings.HasSuffix(s, "m0s") {
		s = s[:len(s)-2]
	}
	if strings.HasSuffix(s, "h0m") {
		s = s[:len(s)-2]
	}
	return "every " + s
}

// latest is the last occurrence of s up to now, given that next is one of
// them.
func latest(s Schedule, next, now time.Time) time.Time {
	due := func(after time.Time) (time.Time, bool) {
		n := following(s, after)
		return n, !n.IsZero() && !n.After(now)
	}
	if _, more := due(next); !more {
		return next
	}
	// An occurrence follows lo in time; none follows hi.
	lo, hi := next, now
	for hi.Sub(lo) > time.Second {
		mid := lo.Add(hi.Sub(lo) / 2)
		if _, ok := due(mid); ok {
			lo = mid
		} else {
			hi = mid
		}
	}
	last := next
	for n, ok := due(lo); ok; n, ok = due(n) {
		last = n
	}
	return last
}

// following is s.Next(after), or zero if a faulty schedule does not advance.
func following(s Schedule, after time.Time) time.Time {
	if n := s.Next(after); n.After(after) {
		return n
	}
	return time.Time{}
}
