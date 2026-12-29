package rt

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"
)

// A path under 1024 bytes is built as it always was.
func TestPathsAreUnchangedUnderTheLimit(t *testing.T) {
	for _, prefix := range []string{"", "a", "items[2]", strings.Repeat("a", maxPath-1), strings.Repeat("a", maxPath-4) + "…"} {
		want := prefix + ".name"
		if prefix == "" {
			want = "name"
		}
		if got := Field(prefix, "name"); got != want {
			t.Errorf("Field(%d bytes) = %q", len(prefix), got)
		}
		if got := Index(prefix, 12); got != prefix+"[12]" {
			t.Errorf("Index(%d bytes) = %q", len(prefix), got)
		}
		if got := Key(prefix, "eur"); got != prefix+"[eur]" {
			t.Errorf("Key(%d bytes) = %q", len(prefix), got)
		}
		if got := Key(prefix, 7); got != prefix+"[7]" {
			t.Errorf("Key(%d bytes) = %q", len(prefix), got)
		}
	}
}

// A path of 1024 bytes or more stands for everything under it: it is closed
// with "…" once, and then returned as it is, without another copy.
func TestPathStopsAtTheLimit(t *testing.T) {
	full := strings.Repeat("a", maxPath)
	closed := full + "…"
	for name, got := range map[string]string{
		"Field": Field(full, "name"), "Index": Index(full, 3), "Key": Key(full, "eur"), "Key of a number": Key(full, 7),
		"Field again": Field(closed, "name"), "Index again": Index(closed, 3), "Key again": Key(closed, "eur"),
		"over the limit": Field(full+"[1].b", "name"),
	} {
		want := closed
		if name == "over the limit" {
			want = full + "[1].b…"
		}
		if got != want {
			t.Errorf("%s: %d bytes ending in %q", name, len(got), got[len(got)-12:])
		}
	}
	if n := testing.AllocsPerRun(20, func() {
		_ = Field(closed, "name")
		_ = Index(closed, 3)
		_ = Key(closed, "eur")
		_ = Key(closed, netip.Addr{})
	}); n != 0 {
		t.Errorf("a closed path is copied: %v allocations", n)
	}
}

// The paths of a value that is 5 000 levels deep, as generated code builds
// them (the path of each level from the one above it), stay under the limit
// and cost what 5 000 short paths cost. Without the limit the last path of
// the first case has 330 000 bytes and all of them take 800 MB.
func TestPathsOfADeepValue(t *testing.T) {
	key := strings.Repeat("k", 64)
	for name, step := range map[string]func(p string, i int) string{
		"maps":   func(p string, i int) string { return Key(Field(p, "kids"), key) },
		"lists":  func(p string, i int) string { return Index(Field(p, "kids"), 0) },
		"fields": func(p string, i int) string { return Field(p, "next") },
		"grid":   func(p string, i int) string { return Index(p, i) },
	} {
		var last string
		got := allocated(func() {
			p := "tree"
			for i := range 5000 {
				p = step(p, i)
				_ = Field(p, "name") // the check of a field at this level
			}
			last = p
		})
		if len(last) > maxPath+128 || !strings.HasSuffix(last, "…") {
			t.Errorf("%s: the deepest path has %d bytes and ends in %q", name, len(last), last[len(last)-8:])
		}
		if got > 2<<20 {
			t.Errorf("%s: the paths of 5 000 levels allocate %d KB", name, got>>10)
		}
	}
}

// A key that writes itself is written once while generated code asks for the
// path of every element under it. The zone of an address is as long as the
// client wants: 10 000 elements under one megabyte of it took 20 GB.
func TestKeyThatWritesItselfIsWrittenOnce(t *testing.T) {
	short := netip.MustParseAddr("fe80::1%eth0")
	other := netip.MustParseAddr("192.0.2.1")
	for range 3 {
		if got := Key("m", short); got != "m[fe80::1%eth0]" {
			t.Fatal(got)
		}
		if got := Key("m", other); got != "m[192.0.2.1]" {
			t.Fatal(got)
		}
		if got := Key("m", [2]int{1, 2}); got != "m[[1 2]]" {
			t.Fatal(got)
		}
		if got := Key("m", struct{ A, B string }{"x", "y"}); got != "m[{x y}]" {
			t.Fatal(got)
		}
	}
	long := netip.MustParseAddr("fe80::1%" + strings.Repeat("z", 1<<20))
	if got, want := Key("m", long), "m[fe80::1%"+strings.Repeat("z", 56)+"…]"; got != want {
		t.Fatalf("%q", got)
	}
	if raceEnabled {
		t.Skip("with -race, sync.Pool drops items on purpose: the count says nothing")
	}
	var sink string
	got := allocated(func() {
		for i := range 10_000 {
			sink = Key(Key("m", long), "inner-"+fmt.Sprint(i))
		}
	})
	if got > 64<<20 || !strings.HasPrefix(sink, "m[fe80::1%zzz") {
		t.Errorf("10 000 paths under an address with a zone of a megabyte allocate %d MB (%.20q)", got>>20, sink)
	}
}
