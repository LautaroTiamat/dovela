package apicheck

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The tests of released contrib modules call these functions (see the package
// doc), so their signatures are frozen. This fails to compile if one changes.
var (
	_ func(string, ...string) ([]string, error)                = Snapshot
	_ func(string, []string, bool) ([]string, []string, error) = Check
	_ func(string, bool, string, ...string) (Result, error)    = Compare
)

// TestLineFormat pins the rendering of every kind of declaration. Recorded
// files of released modules hold these lines, so they must never change.
func TestLineFormat(t *testing.T) {
	got, err := Snapshot(".", "./testdata/fixture")
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "github.com/LautaroTiamat/dovela/internal/apicheck/testdata/fixture: "
	want := []string{
		"const KindA Kind = 1",
		"const Limit untyped int = 3",
		"const Name untyped string",
		"const SchemaVersion untyped int",
		"embedded (Reader) io.Reader",
		"field Box.Items []string",
		"field Box.Value T",
		"func Map[K comparable, V any](map[K]V, func(V) error)",
		"func Open(string, ...func(*Box[int])) (*Box[int], error)",
		"method (*Box) Get() T",
		"method (Reader) Name() string",
		"method (Reader) Read([]byte) (int, error)",
		"type Alias = Kind",
		"type Box[T any] struct",
		"type Kind int",
		"type Reader interface",
		"var Default *Box[int]",
	}
	for i := range want {
		want[i] = prefix + want[i]
	}
	if !slices.Equal(got, want) {
		t.Errorf("rendering changed:\n got  %s\n want %s", strings.Join(got, "\n      "), strings.Join(want, "\n      "))
	}
}

// TestCompare records the grown fixture without some lines, as an older
// release would have, and checks which of them Compare calls breaking.
func TestCompare(t *testing.T) {
	lines, err := Snapshot(".", "./testdata/grown")
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "github.com/LautaroTiamat/dovela/internal/apicheck/testdata/grown: "
	grown := []string{
		"method (Store) Put(string, string) error",
		"method (List) At(int) T",
		"embedded (Source) io.Reader",
		"embedded (Number) ~int | ~int64",
	}
	added := []string{
		"method (Sealed) Name() string", // sealed: nobody else implements it
		"method (Kind) String() string", // a method of a non-interface type
	}
	missing := map[string]bool{}
	for _, l := range append(slices.Clone(grown), added...) {
		missing[prefix+l] = true
	}
	var recorded []string
	for _, l := range lines {
		if !missing[l] {
			recorded = append(recorded, l)
		}
	}
	if len(recorded) != len(lines)-len(missing) {
		t.Fatalf("the fixture lacks some lines: %v", lines)
	}
	file := filepath.Join(t.TempDir(), "v1.txt")
	write := func(l []string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(strings.Join(l, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(recorded)
	res, err := Compare(file, true, ".", "./testdata/grown")
	if err != nil {
		t.Fatal(err)
	}
	strip := func(l []string) []string {
		out := make([]string, len(l))
		for i := range l {
			out[i] = strings.TrimPrefix(l[i], prefix)
		}
		slices.Sort(out)
		return out
	}
	slices.Sort(grown)
	slices.Sort(added)
	if got := strip(res.Grown); !slices.Equal(got, grown) {
		t.Errorf("grown:\n got  %v\n want %v", got, grown)
	}
	if got := strip(res.Added); !slices.Equal(got, added) {
		t.Errorf("added:\n got  %v\n want %v", got, added)
	}
	if len(res.Removed) != 0 {
		t.Errorf("removed: %v", res.Removed)
	}
	if data, _ := os.ReadFile(file); strings.Count(string(data), "\n") != len(recorded) {
		t.Error("update recorded a grown interface")
	}

	// Without the grown lines missing, update records the additions.
	var noGrowth []string
	for _, l := range lines {
		if !slices.Contains(added, strings.TrimPrefix(l, prefix)) {
			noGrowth = append(noGrowth, l)
		}
	}
	write(noGrowth)
	if res, err := Compare(file, true, ".", "./testdata/grown"); err != nil || len(res.Grown)+len(res.Added)+len(res.Removed) != 0 {
		t.Fatalf("update: %+v %v", res, err)
	}
	if res, err := Compare(file, false, ".", "./testdata/grown"); err != nil || len(res.Grown)+len(res.Added)+len(res.Removed) != 0 {
		t.Errorf("after update: %+v %v", res, err)
	}

	// An interface that gets an unexported method can no longer be
	// implemented, which breaks whoever did.
	var unsealed []string
	for _, l := range lines {
		if l != prefix+"sealed Sealed" {
			unsealed = append(unsealed, l)
		}
	}
	write(unsealed)
	if res, err := Compare(file, true, ".", "./testdata/grown"); err != nil || !slices.Equal(res.Grown, []string{prefix + "sealed Sealed"}) {
		t.Errorf("sealed: %+v %v", res, err)
	}

	// A removed method is reported as removed, not grown.
	write(append(slices.Clone(lines), prefix+"method (Store) Delete(string) error"))
	if res, err := Compare(file, false, ".", "./testdata/grown"); err != nil || len(res.Removed) != 1 || len(res.Grown) != 0 {
		t.Errorf("removal: %+v %v", res, err)
	}
}
