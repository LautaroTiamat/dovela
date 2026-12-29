package rt

import (
	"fmt"
	"net/netip"
	"runtime"
	"strings"
	"testing"
)

// plainKey is a named string type, as in map[Currency]T.
type plainKey string

// shoutKey is a named string type that writes itself.
type shoutKey string

// seen is the longest receiver that String of shoutKey got.
var shoutSeen int

func (k shoutKey) String() string {
	shoutSeen = max(shoutSeen, len(k))
	return strings.ToUpper(string(k))
}

// levelKey is a number that writes itself.
type levelKey int

func (k levelKey) String() string { return "level-" + fmt.Sprint(int(k)) }

// keyBefore is Key as it was up to v1.2.0: the whole key is formatted, and
// then cut.
func keyBefore[K comparable](prefix string, k K) string {
	return prefix + "[" + clipField(fmt.Sprint(k)) + "]"
}

// The path of a key is the one it always was, for every kind of key and at
// the lengths around the cut.
func TestKeyTextIsUnchanged(t *testing.T) {
	texts := []string{"", "eur", strings.Repeat("a", 63), strings.Repeat("a", 64), strings.Repeat("a", 65), strings.Repeat("a", 1000),
		strings.Repeat("ñ", 32), strings.Repeat("ñ", 33), "a" + strings.Repeat("ñ", 32), strings.Repeat("😀", 16), strings.Repeat("😀", 17),
		"abc" + strings.Repeat("😀", 16), strings.Repeat("a", 62) + "…", strings.Repeat("a", 61) + "…", strings.Repeat("a", 64) + "…",
		strings.Repeat("\xff", 70), strings.Repeat("a", 63) + "\xff\xfe", "with space and ] and [", strings.Repeat("…", 30)}
	for _, s := range texts {
		if got, want := Key("m", s), keyBefore("m", s); got != want {
			t.Errorf("Key(%q) = %q, want %q", s, got, want)
		}
		if got, want := Key("m", plainKey(s)), keyBefore("m", plainKey(s)); got != want {
			t.Errorf("Key of a named string %q = %q, want %q", s, got, want)
		}
		// A type that writes itself in a way that keeps the start of the
		// key gets the same path too.
		if got, want := Key("m", shoutKey(s)), keyBefore("m", shoutKey(s)); got != want {
			t.Errorf("Key of a string with String %q = %q, want %q", s, got, want)
		}
	}
	addr := netip.MustParseAddr("2001:db8::1")
	for got, want := range map[string]string{
		Key("", "eur"):                              "[eur]",
		Key("prices", "eur"):                        "prices[eur]",
		Key("m", strings.Repeat("a", 65)):           "m[" + strings.Repeat("a", 64) + "…]",
		Key("m", plainKey("eur")):                   "m[eur]",
		Key("m", shoutKey("eur")):                   "m[EUR]",
		Key("m", 7):                                 "m[7]",
		Key("m", int64(-7)):                         keyBefore("m", int64(-7)),
		Key("m", uint8(7)):                          "m[7]",
		Key("m", levelKey(3)):                       "m[level-3]",
		Key("m", addr):                              "m[2001:db8::1]",
		Key("m", addr.WithZone(texts[5])):           keyBefore("m", addr.WithZone(texts[5])),
		Key(Key("a", "b"), plainKey("c")):           "a[b][c]",
		Key("m", shoutKey(strings.Repeat("a", 70))): "m[" + strings.Repeat("A", 64) + "…]",
	} {
		if got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

// A method of a named string type never gets more than 64 bytes of a key.
func TestKeyGivesAMethodTheCutKey(t *testing.T) {
	shoutSeen = 0
	long := shoutKey(strings.Repeat("ñ", 1<<19))
	if got, want := Key("m", long), "m["+strings.Repeat("Ñ", 32)+"…]"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	if shoutSeen > maxFieldEcho {
		t.Errorf("String got a key of %d bytes", shoutSeen)
	}
	Key("m", shoutKey("short"))
	if shoutSeen > maxFieldEcho {
		t.Errorf("String got a key of %d bytes", shoutSeen)
	}
}

// allocated returns the bytes that run allocates.
func allocated(run func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	run()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// The cost of a path does not grow with the key. Generated code builds the
// path of the same outer key once for each element of an inner map or list,
// so a key of one megabyte that is formatted whole makes one request copy
// gigabytes: 10 000 elements under such a key took 20 GB up to v1.2.0.
func TestKeyOfALongKeyCopiesNothingOfIt(t *testing.T) {
	const megabyte, elements = 1 << 20, 10_000
	long := strings.Repeat("k", megabyte)
	inner := make([]string, elements)
	for i := range inner {
		inner[i] = "inner-" + fmt.Sprint(i)
	}
	var sink string
	for name, run := range map[string]func(){
		"string": func() {
			for _, k := range inner {
				sink = Key(Key("m", long), k)
			}
		},
		"named string": func() {
			for _, k := range inner {
				sink = Key(Key("m", plainKey(long)), k)
			}
		},
		"named string with a String method": func() {
			for _, k := range inner {
				sink = Key(Key("m", shoutKey(long)), k)
			}
		},
		"a list under the key": func() {
			for i := range inner {
				sink = Index(Key("m", long), i)
			}
		},
		"long inner keys": func() {
			for range inner {
				sink = Key(Key("m", "outer"), plainKey(long))
			}
		},
	} {
		// Each path has two keys of 67 bytes at most: well under a
		// kilobyte, where formatting the key takes megabytes.
		if got := allocated(run); got > elements*1024 {
			t.Errorf("%s: %d paths under a key of a megabyte allocate %d MB", name, elements, got>>20)
		}
	}
	if !strings.HasPrefix(sink, "m[") {
		t.Fatal(sink)
	}
}
