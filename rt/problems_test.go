package rt

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestOneProblemForEachPath: Add keeps the first problem of a path, in the
// order in which they came, and a collector that was emptied starts again.
func TestOneProblemForEachPath(t *testing.T) {
	v := &Violations{}
	v.Add("a", "min", "first")
	v.Add("b", "max", "second")
	v.Add("a", "max", "again")
	v.Add("", "len", "third")
	v.Add("", "min", "again")
	if got := fmt.Sprint(v.fields); got != "[{a min first} {b max second} { len third}]" {
		t.Errorf("fields: %s", got)
	}
	// The collector of the elements of a list holds the problem of one
	// element at a time, always for the field "".
	e := &Violations{}
	for i, rule := range []string{"gt", "lt", "uuid"} {
		e.Add("", rule, rule)
		e.Add("", "other", "other")
		if e.Len() != 1 || e.fields[0].Rule != rule {
			t.Fatalf("the collector of element %d: %v", i, e.fields)
		}
		v.Add(Index("list", i), e.fields[0].Rule, e.fields[0].Message)
		e.fields = e.fields[:0]
	}
	if got := fmt.Sprint(v.fields[3:]); got != "[{list[0] gt gt} {list[1] lt lt} {list[2] uuid uuid}]" {
		t.Errorf("fields of the elements: %s", got)
	}
	for i := 0; v.Len() < maxViolations; i++ {
		v.Add(Index("x", i), "min", "m")
	}
	v.Add("one more", "min", "m")
	v.Add("a", "min", "m")
	if v.Len() != maxViolations || v.fields[maxViolations-1].Field != "x[93]" {
		t.Errorf("%d problems, the last one for %q", v.Len(), v.fields[maxViolations-1].Field)
	}
}

// TestRepeatedProblemsCostTheirPath: a problem for a path that already has
// one costs a reading of that path, whatever the other paths are. A request
// can send hundreds of thousands of them (the elements under a path that is
// not extended, the values of a map whose keys start with the same 64 bytes),
// next to 98 paths of the same length that differ at their end. When Add
// compared the texts, each problem read all 99 paths.
func TestRepeatedProblemsCostTheirPath(t *testing.T) {
	const length, problems = 16 << 10, 20_000
	stem := strings.Repeat("k", length-8)
	repeat := func(other func(i int) string) time.Duration {
		v := &Violations{}
		for i := range maxViolations - 2 {
			v.Add(other(i), "max", "m")
		}
		path := stem + "-repeat-"
		best := time.Duration(-1)
		for range 5 {
			start := time.Now()
			for range problems {
				v.Add(path, "max", "m")
			}
			if d := time.Since(start); best < 0 || d < best {
				best = d
			}
		}
		if v.Len() != maxViolations-1 {
			t.Fatalf("%d problems", v.Len())
		}
		return best
	}
	// The other paths have another length, so one look tells them apart.
	apart := repeat(func(i int) string { return fmt.Sprintf("x[%d]", i) })
	// The other paths have the length of the repeated one and differ at the end.
	alike := repeat(func(i int) string { return stem + fmt.Sprintf("%08d", i) })
	if alike > 4*apart+time.Millisecond {
		t.Errorf("%d repeated problems took %v next to paths like theirs, and %v next to other paths", problems, alike, apart)
	}
}
