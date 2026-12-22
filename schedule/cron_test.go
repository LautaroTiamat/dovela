package schedule

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

func mustZone(t testing.TB, name string) *time.Location {
	t.Helper()
	loc, err := zone(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

const layout = "2006-01-02 15:04:05 -0700"

// nexts are the n occurrences of expr after from.
func nexts(t *testing.T, expr, zoneName, from string, n int) []string {
	t.Helper()
	c, err := ParseCron(expr, mustZone(t, zoneName))
	if err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse(layout, from)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for range n {
		at = c.Next(at)
		if at.IsZero() {
			return append(out, "never")
		}
		out = append(out, at.Format(layout))
	}
	return out
}

func TestCronNext(t *testing.T) {
	for _, c := range []struct {
		expr, zone, from string
		want             []string
	}{
		{"0 3 * * *", "America/Argentina/Buenos_Aires", "2026-12-18 02:59:59 -0300", []string{"2026-12-18 03:00:00 -0300", "2026-12-19 03:00:00 -0300"}},
		{"0 3 * * *", "UTC", "2026-12-18 03:00:00 +0000", []string{"2026-12-19 03:00:00 +0000"}},
		{"*/15 * * * *", "UTC", "2026-12-31 23:50:00 +0000", []string{"2027-01-01 00:00:00 +0000", "2027-01-01 00:15:00 +0000"}},
		{"30 9-11/2 * * mon-fri", "UTC", "2026-12-18 11:30:00 +0000", []string{"2026-12-21 09:30:00 +0000", "2026-12-21 11:30:00 +0000", "2026-12-22 09:30:00 +0000"}},
		// Either the day of the month or the day of the week.
		{"0 0 13 * FRI", "UTC", "2026-12-10 00:00:00 +0000", []string{"2026-12-11 00:00:00 +0000", "2026-12-13 00:00:00 +0000", "2026-12-18 00:00:00 +0000"}},
		// Both, when one starts with *.
		{"0 0 */2 * 1", "UTC", "2026-12-01 00:00:00 +0000", []string{"2026-12-07 00:00:00 +0000", "2026-12-21 00:00:00 +0000"}},
		{"0 0 * * 7", "UTC", "2026-12-18 00:00:00 +0000", []string{"2026-12-20 00:00:00 +0000"}},
		{"0 0 * * sat-sun", "UTC", "2026-12-18 00:00:00 +0000", []string{"2026-12-19 00:00:00 +0000", "2026-12-20 00:00:00 +0000", "2026-12-26 00:00:00 +0000"}},
		{"0 0 * * 1/2", "UTC", "2026-12-18 00:00:00 +0000", []string{"2026-12-21 00:00:00 +0000", "2026-12-23 00:00:00 +0000"}},
		{"0 0 31 * *", "UTC", "2026-12-31 00:00:00 +0000", []string{"2027-01-31 00:00:00 +0000", "2027-03-31 00:00:00 +0000"}},
		{"0 0 29 2 *", "UTC", "2096-03-01 00:00:00 +0000", []string{"2104-02-29 00:00:00 +0000"}},
		{"@daily", "UTC", "2026-12-18 10:00:00 +0000", []string{"2026-12-19 00:00:00 +0000"}},
		{"@Weekly", "UTC", "2026-12-18 10:00:00 +0000", []string{"2026-12-20 00:00:00 +0000"}},
		{"@yearly", "UTC", "2026-12-18 10:00:00 +0000", []string{"2027-01-01 00:00:00 +0000"}},
		{"0 12 1 jan,jul *", "UTC", "2026-12-18 10:00:00 +0000", []string{"2027-01-01 12:00:00 +0000", "2027-07-01 12:00:00 +0000"}},

		// Madrid, 2027-03-28: 02:00 becomes 03:00. The skipped hour happens at
		// the change, once.
		{"30 2 * * *", "Europe/Madrid", "2027-03-27 12:00:00 +0100", []string{"2027-03-28 03:00:00 +0200", "2027-03-29 02:30:00 +0200"}},
		{"0,15,30 2 * * *", "Europe/Madrid", "2027-03-28 01:00:00 +0100", []string{"2027-03-28 03:00:00 +0200", "2027-03-29 02:00:00 +0200"}},
		{"0 2,3 * * *", "Europe/Madrid", "2027-03-28 01:00:00 +0100", []string{"2027-03-28 03:00:00 +0200", "2027-03-29 02:00:00 +0200"}},
		// 2027-10-31: 03:00 becomes 02:00. The hour that repeats happens the
		// first time only, whenever it is asked.
		{"30 2 * * *", "Europe/Madrid", "2027-10-30 12:00:00 +0200", []string{"2027-10-31 02:30:00 +0200", "2027-11-01 02:30:00 +0100"}},
		{"30 2 * * *", "Europe/Madrid", "2027-10-31 02:10:00 +0100", []string{"2027-11-01 02:30:00 +0100"}},
		{"30 2 * * *", "Europe/Madrid", "2027-10-31 02:40:00 +0200", []string{"2027-11-01 02:30:00 +0100"}},
		// Every hour follows the real time through both.
		{"*/30 * * * *", "Europe/Madrid", "2027-03-28 01:15:00 +0100", []string{"2027-03-28 01:30:00 +0100", "2027-03-28 03:00:00 +0200", "2027-03-28 03:30:00 +0200"}},
		{"*/30 * * * *", "Europe/Madrid", "2027-10-31 02:15:00 +0200", []string{"2027-10-31 02:30:00 +0200", "2027-10-31 02:00:00 +0100", "2027-10-31 02:30:00 +0100", "2027-10-31 03:00:00 +0100"}},
		// New York, with a negative offset.
		{"30 2 * * *", "America/New_York", "2027-03-13 12:00:00 -0500", []string{"2027-03-14 03:00:00 -0400", "2027-03-15 02:30:00 -0400"}},
		{"30 1 * * *", "America/New_York", "2027-11-06 12:00:00 -0400", []string{"2027-11-07 01:30:00 -0400", "2027-11-08 01:30:00 -0500"}},
		// Half an hour, on Lord Howe: 02:00 becomes 02:30 on 2027-10-03, and
		// 02:00 becomes 01:30 on 2027-04-04.
		{"15 2 * * *", "Australia/Lord_Howe", "2027-10-02 12:00:00 +1030", []string{"2027-10-03 02:30:00 +1100", "2027-10-04 02:15:00 +1100"}},
		{"45 1 * * *", "Australia/Lord_Howe", "2027-04-03 12:00:00 +1100", []string{"2027-04-04 01:45:00 +1100", "2027-04-05 01:45:00 +1030"}},
		{"45 * * * *", "Australia/Lord_Howe", "2027-04-04 01:00:00 +1100", []string{"2027-04-04 01:45:00 +1100", "2027-04-04 01:45:00 +1030", "2027-04-04 02:45:00 +1030"}},
		// A midnight that does not exist: Beirut, 2026-03-29.
		{"0 0 * * *", "Asia/Beirut", "2026-03-28 12:00:00 +0200", []string{"2026-03-29 01:00:00 +0300", "2026-03-30 00:00:00 +0300"}},
		{"0 * 29 3 *", "Asia/Beirut", "2026-03-28 12:00:00 +0200", []string{"2026-03-29 01:00:00 +0300", "2026-03-29 02:00:00 +0300"}},
		// A day that does not exist: Samoa went from 2011-12-29 to 2011-12-31.
		{"0 12 * * *", "Pacific/Apia", "2011-12-29 12:00:00 -1000", []string{"2011-12-31 00:00:00 +1400", "2011-12-31 12:00:00 +1400"}},
	} {
		got := nexts(t, c.expr, c.zone, c.from, len(c.want))
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%q in %s after %s:\n got %v\nwant %v", c.expr, c.zone, c.from, got, c.want)
		}
	}
}

func TestParseCronErrors(t *testing.T) {
	for expr, want := range map[string]string{
		"":                    "0 fields",
		"* * * *":             "4 fields",
		"0 0 3 * * *":         "6 fields",
		"60 * * * *":          "minute",
		"* 24 * * *":          "hour",
		"* * 0 * *":           "day of the month",
		"* * * 13 *":          "month",
		"* * * * 8":           "day of the week",
		"* * * * mo":          "day of the week",
		"-1 * * * *":          "minute",
		"+1 * * * *":          "minute",
		"1,,2 * * * *":        "minute",
		"10-5 * * * *":        "backwards",
		"*/0 * * * *":         "step",
		"*/x * * * *":         "step",
		"*/90 * * * *":        "larger than the field",
		"0 0 31 2 *":          "never matches",
		"0 0 31 4,6 *":        "never matches",
		"@reboot":             "unknown",
		"@every 5m":           "Every",
		"1-2-3 * * * *":       "minute",
		"0 0 L * *":           "day of the month",
		"*5 * * * *":          "minute",
		"1\x00 * * * *":       "minute",
		"99999999999 * * * *": "minute",
	} {
		if _, err := ParseCron(expr, nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", expr, err, want)
		}
	}
	c, err := ParseCron("  0   3 * * * ", nil)
	if err != nil || c.String() != "0 3 * * * (UTC)" {
		t.Errorf("%v %v", c, err)
	}
}

// searched is how many minutes expected looks ahead.
const searched = 60 * 24 * 800

// expected is a slow Next for zones without clock changes: minute by minute.
func expected(c *Cron, after time.Time) time.Time {
	t := after.In(c.loc).Truncate(time.Minute)
	for range searched {
		t = t.Add(time.Minute)
		if c.minute&(1<<t.Minute()) != 0 && c.hour&(1<<t.Hour()) != 0 && c.month&(1<<t.Month()) != 0 && c.day(t.Year(), t.Month(), t.Day()) {
			return t
		}
	}
	return time.Time{}
}

// The two ways of looking agree with a plain search.
func TestCronAgainstSearch(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	pick := func(min, max int) string {
		switch rnd.IntN(5) {
		case 0:
			return "*"
		case 1:
			return fmt.Sprintf("*/%d", 1+rnd.IntN(max-min))
		case 2:
			a := min + rnd.IntN(max-min+1)
			return fmt.Sprintf("%d-%d", a, a+rnd.IntN(max-a+1))
		case 3:
			return fmt.Sprintf("%d,%d", min+rnd.IntN(max-min+1), min+rnd.IntN(max-min+1))
		}
		return fmt.Sprint(min + rnd.IntN(max-min+1))
	}
	for range 300 {
		expr := strings.Join([]string{pick(0, 59), pick(0, 23), pick(1, 28), pick(1, 12), pick(0, 6)}, " ")
		c, err := ParseCron(expr, time.UTC)
		if err != nil {
			t.Fatalf("%q: %v", expr, err)
		}
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(rnd.Int64N(int64(3 * 365 * 24 * time.Hour))))
		for range 5 {
			want, got := expected(c, at), c.Next(at)
			if want.IsZero() {
				if got.Sub(at) < (searched-1)*time.Minute {
					t.Fatalf("%q after %s: %s, not found", expr, at, got)
				}
			} else if !got.Equal(want) {
				t.Fatalf("%q after %s: %s, want %s", expr, at, got, want)
			}
			if real, wall := c.nextReal(at), c.nextWall(at); c.hour == allHours && !real.Equal(wall) {
				t.Fatalf("%q after %s: real %s, wall %s", expr, at, real, wall)
			}
			at = got
		}
	}
}

// Whatever the expression, the zone and the moment: Next advances, never
// skips an occurrence that a later question would find, and ends.
func FuzzCron(f *testing.F) {
	f.Add("30 2 * * *", uint8(0), int64(1806192000))
	f.Add("*/7 * 13 */2 5", uint8(1), int64(1800000000))
	f.Add("0 0 29 2 *", uint8(2), int64(4000000000))
	f.Add("@monthly", uint8(3), int64(-5000000000))
	zones := []string{"Europe/Madrid", "America/New_York", "Australia/Lord_Howe", "America/Argentina/Buenos_Aires", "Africa/Casablanca", "Pacific/Apia", "America/Havana"}
	f.Fuzz(func(t *testing.T, expr string, z uint8, unix int64) {
		c, err := ParseCron(expr, mustZone(t, zones[int(z)%len(zones)]))
		if err != nil {
			return
		}
		after := time.Unix(unix%(1<<33), 0)
		next := c.Next(after)
		if next.IsZero() {
			return
		}
		if !next.After(after) || next.Second() != 0 {
			t.Fatalf("%q after %s: %s", expr, after, next)
		}
		for _, mid := range []time.Time{after.Add(next.Sub(after) / 2), next.Add(-time.Second)} {
			if mid.After(after) && !c.Next(mid).Equal(next) {
				t.Fatalf("%q: after %s comes %s, but after %s comes %s", expr, after, next, mid, c.Next(mid))
			}
		}
		if got := latest(c, next, next.Add(30*24*time.Hour)); got.Before(next) || got.After(next.Add(30*24*time.Hour)) || !next.Add(30*24*time.Hour).Before(c.Next(got)) && !c.Next(got).IsZero() {
			t.Fatalf("%q: the latest in 30 days after %s is %s, followed by %s", expr, next, got, c.Next(got))
		}
	})
}

func TestEvery(t *testing.T) {
	if _, err := newEvery("a", time.Millisecond); err == nil {
		t.Error("an interval of 1ms was accepted")
	}
	for _, d := range []time.Duration{time.Second, 7 * time.Second, 10 * time.Minute, 24 * time.Hour} {
		e, err := newEvery("sync-stock", d)
		if err != nil {
			t.Fatal(err)
		}
		for _, from := range []time.Time{time.Unix(0, 0), time.Unix(-12345, 678), time.Now()} {
			first := e.Next(from)
			if wait := first.Sub(from); wait <= 0 || wait > d {
				t.Errorf("every %s after %s: %s", d, from, first)
			}
			if second := e.Next(first); second.Sub(first) != d {
				t.Errorf("every %s: %s then %s", d, first, second)
			}
			// The same moment, whoever asks and when.
			if again := e.Next(first.Add(-time.Nanosecond)); !again.Equal(first) {
				t.Errorf("every %s: %s, then %s", d, first, again)
			}
		}
	}
	for d, want := range map[time.Duration]string{10 * time.Minute: "every 10m", 2 * time.Hour: "every 2h", 90 * time.Second: "every 1m30s", 10 * time.Second: "every 10s", 60*time.Hour + 5*time.Minute: "every 60h5m"} {
		if e, _ := newEvery("a", d); e.String() != want {
			t.Errorf("%s, want %s", e, want)
		}
	}
}

func TestLatest(t *testing.T) {
	c, _ := ParseCron("0 3 * * *", nil)
	e, _ := newEvery("x", time.Second)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, s := range []Schedule{c, e, stuck{}} {
		next := s.Next(start)
		for _, gap := range []time.Duration{0, time.Second, time.Hour, 24 * time.Hour, 400 * 24 * time.Hour} {
			now := next.Add(gap)
			got := latest(s, next, now)
			if n := following(s, got); got.After(now) || got.Before(next) || !n.IsZero() && !n.After(now) {
				t.Errorf("%v: the latest up to %s is %s", s, now, got)
			}
		}
	}
}

// stuck is a faulty schedule: it always answers the same.
type stuck struct{}

func (stuck) Next(time.Time) time.Time { return time.Date(2026, 1, 1, 5, 0, 0, 0, time.UTC) }

func BenchmarkCronNext(b *testing.B) {
	for _, expr := range []string{"0 3 * * *", "*/5 * * * *", "0 0 29 2 *"} {
		b.Run(strings.ReplaceAll(expr, " ", "_"), func(b *testing.B) {
			c, _ := ParseCron(expr, mustZone(b, "Europe/Madrid"))
			at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
			b.ReportAllocs()
			for b.Loop() {
				c.Next(at)
			}
		})
	}
}
