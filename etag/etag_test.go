package etag_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/etag"
)

type version uint64

func TestVersion(t *testing.T) {
	for _, v := range []uint64{0, 1, 0x7d1, 1<<64 - 1} {
		if got, want := etag.Version(v), fmt.Sprintf(`"%016x"`, v); got != want {
			t.Errorf("Version(%d) = %s, want %s", v, got, want)
		}
	}
	if etag.Version(version(0x7d1)) != `"00000000000007d1"` {
		t.Error("named versions are formatted like uint64")
	}
}

func TestVersions(t *testing.T) {
	cases := map[string][]version{
		"":                                       nil,
		"  ":                                     nil,
		"*":                                      nil,
		`"00000000000007d1"`:                     {0x7d1},
		etag.Version(uint64(1<<64 - 1)):          {1<<64 - 1},
		`"00000000000007d1", "0000000000000001"`: {0x7d1, 1},
		`"00000000000007d1", W/"1", "junk`:       {0x7d1},
		`W/"00000000000007d1"`:                   {}, // weak: never matches
		`00000000000007d1`:                       {}, // no quotes
		`"zz"`:                                   {},
		`""`:                                     {},
		`"1ffffffffffffffff"`:                    {}, // does not fit in 64 bits
		`"7d1"`:                                  {}, // same version, written differently
		`"00000000000007D1"`:                     {}, // other letter case
		`"+0000000000007d1"`:                     {},
	}
	for in, want := range cases {
		got, conditional := etag.Versions[version](in)
		if conditional != (want != nil) || (got == nil) != (want == nil) || len(want) > 0 && !reflect.DeepEqual(got, want) || len(got) != len(want) {
			t.Errorf("If-Match %q → %#v %v, want %#v", in, got, conditional, want)
		}
	}
}

func TestMatches(t *testing.T) {
	const tag = `"00000000000007d1"`
	yes := []string{tag, "*", " * ", `W/"00000000000007d1"`, `"0000000000000001", "00000000000007d1"`, ` "00000000000007d1" `}
	no := []string{"", `"0000000000000001"`, `"7d1"`, `"00000000000007D1"`, `00000000000007d1`, `W/"7d1"`, "junk", `"00000000000007d1`}
	for _, h := range yes {
		if !etag.Matches(h, tag) || !etag.Matches(h, "W/"+tag) {
			t.Errorf("If-None-Match %q should match", h)
		}
	}
	for _, h := range no {
		if etag.Matches(h, tag) {
			t.Errorf("If-None-Match %q should not match", h)
		}
	}
	if etag.Matches("*", "") {
		t.Error("a response without a tag matches nothing")
	}
}

// FuzzVersions: any If-Match is read without panicking, and only names
// versions whose exact tag appears in the header.
func FuzzVersions(f *testing.F) {
	for _, s := range []string{"", "*", etag.Version(uint64(1)), etag.Version(uint64(1<<64 - 1)), `W/"0000000000000001"`, `"a", "b"`, `"`, `,,,`, "\"\x00\"", `"0000000000000001",*`} {
		f.Add(s, uint64(1))
	}
	f.Fuzz(func(t *testing.T, h string, n uint64) {
		versions, conditional := etag.Versions[uint64](h)
		if r := strings.TrimSpace(h); (r == "" || r == "*") == conditional || conditional == (versions == nil) {
			t.Fatalf("If-Match %q → %#v %v: unconditional only for an empty header or *", h, versions, conditional)
		}
		for _, v := range versions {
			if !strings.Contains(h, etag.Version(v)) {
				t.Fatalf("If-Match %q names %s, which does not appear in it", h, etag.Version(v))
			}
		}
		if got, _ := etag.Versions[uint64](" " + etag.Version(n) + ", " + h); len(got) == 0 || got[0] != n {
			t.Fatalf("a valid tag before %q should be read as %d: %v", h, n, got)
		}
	})
}
