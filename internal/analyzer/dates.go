package analyzer

import "time"

// dayLayout is a date without a time: midnight UTC of that day.
const dayLayout = "2006-01-02"

// parseDay reads the date of //dovela:deprecation and //dovela:sunset: a day
// (2027-01-01, midnight UTC), or an RFC 3339 time in whole seconds with Z or
// an offset (2027-01-01T09:00:00-03:00). The time it returns is in UTC, from
// 1970-01-01T00:00:00Z to 9999-12-31T23:59:59Z: what an HTTP date and a
// Deprecation header can carry.
func parseDay(args string) (time.Time, bool) {
	var (
		t   time.Time
		err error
	)
	switch {
	case len(args) == len(dayLayout):
		t, err = time.Parse(dayLayout, args)
	case len(args) == len("2006-01-02T15:04:05Z") || len(args) == len("2006-01-02T15:04:05+07:00"):
		// time.Parse reads more than RFC 3339 has: a fraction of a second
		// with a comma, an offset of more than a day. The shape is checked
		// here, and the calendar by time.Parse.
		if !secondsShape(args) {
			return time.Time{}, false
		}
		t, err = time.Parse(time.RFC3339, args)
	default:
		return time.Time{}, false
	}
	if err != nil {
		return time.Time{}, false
	}
	t = t.UTC()
	if t.Unix() < 0 || t.Year() > 9999 {
		return time.Time{}, false
	}
	return t, true
}

// secondsShape reports whether s is written as an RFC 3339 time in whole
// seconds: 2006-01-02T15:04:05 and then Z, or an offset of hours and minutes
// that is less than a day.
func secondsShape(s string) bool {
	const shape = "dddd-dd-ddTdd:dd:dd"
	if len(s) < len(shape) {
		return false
	}
	for i := range len(shape) {
		if c := s[i]; shape[i] == 'd' && (c < '0' || c > '9') || shape[i] != 'd' && c != shape[i] {
			return false
		}
	}
	zone := s[len(shape):]
	if zone == "Z" {
		return true
	}
	if len(zone) != len("+07:00") || zone[0] != '+' && zone[0] != '-' || zone[3] != ':' {
		return false
	}
	for _, i := range []int{1, 2, 4, 5} {
		if zone[i] < '0' || zone[i] > '9' {
			return false
		}
	}
	return zone[1:3] <= "23" && zone[4:] <= "59"
}
