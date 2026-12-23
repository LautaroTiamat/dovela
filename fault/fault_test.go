package fault_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/internal/faultinfo"
)

var errMissing = fault.NotFound("item_missing", "The item does not exist.")

func TestCopiesStillMatch(t *testing.T) {
	for name, err := range map[string]error{
		"detail":  errMissing.WithDetail("item 4"),
		"field":   errMissing.WithField("id", "is unknown"),
		"wrapped": errMissing.Wrap(errors.New("sql: no rows")),
		"chained": fmt.Errorf("loading: %w", errMissing.WithDetail("x")),
	} {
		if !errors.Is(err, errMissing) {
			t.Errorf("%s: errors.Is is false", name)
		}
		if fault.CodeOf(err) != "item_missing" || fault.KindOf(err) != fault.KindNotFound {
			t.Errorf("%s: code %q kind %v", name, fault.CodeOf(err), fault.KindOf(err))
		}
	}
	if errors.Is(errMissing, fault.NotFound("other", "Other.")) {
		t.Error("errors with different codes match")
	}
}

func TestCopiesDoNotShareState(t *testing.T) {
	a := errMissing.WithField("a", "bad")
	b := a.WithField("b", "bad")
	if len(a.Fields()) != 1 || len(b.Fields()) != 2 || len(errMissing.Fields()) != 0 {
		t.Errorf("fields leaked between copies: %d %d %d", len(a.Fields()), len(b.Fields()), len(errMissing.Fields()))
	}
	f := b.Fields()
	f[0].Message = "changed"
	if b.Fields()[0].Message != "bad" {
		t.Error("Fields returned the internal slice")
	}
	if errMissing.Detail() != "" {
		t.Error("WithDetail changed the original")
	}
}

func TestErrorString(t *testing.T) {
	err := errMissing.WithDetail("item 4").Wrap(errors.New("cause"))
	if got, want := err.Error(), "item_missing: The item does not exist. (item 4): cause"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if !errors.Is(err, err.Unwrap()) || err.Unwrap().Error() != "cause" {
		t.Error("Unwrap does not return the cause")
	}
}

func TestUnknownErrorsAreInternal(t *testing.T) {
	if fault.KindOf(errors.New("x")) != fault.KindInternal || fault.CodeOf(errors.New("x")) != "" {
		t.Error("a plain error is not internal")
	}
	if _, ok := fault.As(nil); ok {
		t.Error("As(nil) found an error")
	}
}

func TestKindNames(t *testing.T) {
	for k := fault.KindInternal; k <= fault.KindNotImplemented; k++ {
		got, ok := fault.ParseKind(k.String())
		if !ok || got != k {
			t.Errorf("ParseKind(%q) = %v, %v", k.String(), got, ok)
		}
	}
	if _, ok := fault.ParseKind("nope"); ok {
		t.Error("an unknown kind parsed")
	}
}

func TestRetryAfter(t *testing.T) {
	base := fault.Unavailable("db_down", "The database is down.")
	e := base.WithRetryAfter(5 * time.Second)
	if base.RetryAfter() != 0 || e.RetryAfter() != 5*time.Second {
		t.Fatalf("base %v, copy %v", base.RetryAfter(), e.RetryAfter())
	}
	if w := e.Wrap(errors.New("dial")); w.RetryAfter() != 5*time.Second || !errors.Is(w, base) {
		t.Error("Wrap lost the delay or the identity")
	}
	if e.WithRetryAfter(-time.Second).RetryAfter() != 0 {
		t.Error("a negative delay was kept")
	}
}

func TestNotImplemented(t *testing.T) {
	err := fault.NotImplemented("capacity_unavailable", "Capacity planning is not offered here.")
	if err.Kind() != fault.KindNotImplemented || err.Code() != "capacity_unavailable" || err.Message() != "Capacity planning is not offered here." {
		t.Fatalf("got %v %q %q", err.Kind(), err.Code(), err.Message())
	}
	if fault.KindOf(fmt.Errorf("x: %w", err)) != fault.KindNotImplemented {
		t.Error("KindOf lost the kind")
	}
	if fault.KindNotImplemented != 12 || fault.KindNotImplemented.String() != "not_implemented" {
		t.Errorf("kind %d named %q", fault.KindNotImplemented, fault.KindNotImplemented.String())
	}
	if k, ok := fault.ParseKind("not_implemented"); !ok || k != fault.KindNotImplemented {
		t.Errorf("ParseKind = %v, %v", k, ok)
	}
	if (fault.KindNotImplemented + 1).String() != "internal" {
		t.Error("an unknown kind is not named internal")
	}
}

var errRule = fault.Unprocessable("rule_failed", "A business rule failed.")

func TestExtensions(t *testing.T) {
	e := errRule.WithExtension("legacy_code", "204")
	if got := e.Extensions(); len(got) != 1 || got["legacy_code"] != "204" {
		t.Fatalf("Extensions() = %v", got)
	}
	if errRule.Extensions() != nil {
		t.Fatal("WithExtension changed the original")
	}
	if got := e.WithExtension("legacy_code", "205").Extensions()["legacy_code"]; got != "205" {
		t.Errorf("setting a name again gave %q", got)
	}
	if !errors.Is(e, errRule) || e.Error() != errRule.Error() {
		t.Error("an extension changed the identity or the text of the error")
	}

	long := strings.Repeat("a", 60)
	if got := errRule.WithExtension(long, "v").Extensions(); got[long] != "v" {
		t.Error("a name of 60 bytes was left out")
	}
	for _, name := range []string{"", "Legacy-Code", "legacyCode", "1a", "_a", "a-b", "a b", "ñ", long + "a"} {
		if got := e.WithExtension(name, "v").Extensions(); len(got) != 1 {
			t.Errorf("name %q was kept: %v", name, got)
		}
	}
	for _, value := range []string{strings.Repeat("x", 257), "\xff", "a\xc3"} {
		if got := e.WithExtension("other", value).Extensions(); len(got) != 1 {
			t.Errorf("value %q was kept", value)
		}
	}
	if got := errRule.WithExtension("v", strings.Repeat("é", 128)).Extensions(); len(got) != 1 {
		t.Error("a value of 256 bytes was left out")
	}
	if got := errRule.WithExtension("empty", "").Extensions(); len(got) != 1 || got["empty"] != "" {
		t.Errorf("an empty value was left out: %v", got)
	}

	// A name left out and then set with a valid value is sent, and no
	// longer listed as left out; other names left out stay listed.
	fixed := errRule.WithExtension("legacy_code", strings.Repeat("x", 257)).
		WithExtension("Bad", "v").
		WithExtension("legacy_code", "204")
	if got := fixed.Extensions(); len(got) != 1 || got["legacy_code"] != "204" {
		t.Errorf("Extensions() = %v", got)
	}
	if dropped := faultinfo.DroppedExtensions(fixed); !slices.Equal(dropped, []string{"Bad"}) {
		t.Errorf("dropped %q, want [Bad]", dropped)
	}
	replaced := e.WithExtension("legacy_code", "\xff").WithExtension("legacy_code", "205")
	if dropped := faultinfo.DroppedExtensions(replaced); dropped != nil {
		t.Errorf("dropped %q after a valid replacement", dropped)
	}
}

func TestExtensionLimit(t *testing.T) {
	e := errRule
	for i := range 16 {
		e = e.WithExtension(fmt.Sprintf("x%d", i), "v")
	}
	if len(e.Extensions()) != 16 {
		t.Fatalf("%d extensions", len(e.Extensions()))
	}
	if got := e.WithExtension("x16", "v").Extensions(); len(got) != 16 || got["x16"] != "" {
		t.Error("a 17th extension was kept")
	}
	if got := e.WithExtension("x15", "new").Extensions(); got["x15"] != "new" {
		t.Error("the 16th extension cannot be replaced")
	}
	if dropped := faultinfo.DroppedExtensions(e.WithExtension("x16", "v").WithExtension("Bad", "v")); !slices.Equal(dropped, []string{"x16", "Bad"}) {
		t.Errorf("dropped %q", dropped)
	}
	bad := errRule
	for range 40 {
		bad = bad.WithExtension("Bad", "v")
	}
	if n := len(faultinfo.DroppedExtensions(bad)); n != 16 {
		t.Errorf("%d dropped names were kept", n)
	}
	if faultinfo.DroppedExtensions(errRule) != nil || faultinfo.DroppedExtensions(errors.New("x")) != nil {
		t.Error("an error without dropped extensions reports some")
	}
}

func TestExtensionCopies(t *testing.T) {
	e := errRule.WithExtension("a", "1")
	m := e.Extensions()
	m["a"] = "changed"
	m["b"] = "added"
	if got := e.Extensions(); len(got) != 1 || got["a"] != "1" {
		t.Fatalf("Extensions returned the internal state: %v", got)
	}
	// Every copy keeps the extensions, and none shares them with its parent.
	for name, c := range map[string]*fault.Error{
		"detail": e.WithDetail("d"),
		"field":  e.WithField("f", "bad"),
		"fields": e.WithFieldErrors(fault.FieldError{Field: "f"}),
		"wrap":   e.Wrap(errors.New("cause")),
		"retry":  e.WithRetryAfter(time.Second),
	} {
		if c.Extensions()["a"] != "1" {
			t.Errorf("%s lost the extension", name)
		}
		c.WithExtension("a", "2").WithExtension("b", "3")
		if got := e.Extensions(); len(got) != 1 || got["a"] != "1" {
			t.Errorf("%s: a copy changed its parent: %v", name, got)
		}
	}
	x := e.WithExtension("b", "2")
	y := e.WithExtension("b", "3")
	if x.Extensions()["b"] != "2" || y.Extensions()["b"] != "3" {
		t.Error("two copies of one parent share their extensions")
	}
}

var sink error

func TestCopiesWithoutExtensionsAllocateAsBefore(t *testing.T) {
	// One allocation, the copy itself: an error without extensions pays
	// nothing for them.
	if n := testing.AllocsPerRun(100, func() { sink = errMissing.WithDetail("d") }); n != 1 {
		t.Errorf("WithDetail allocates %v times", n)
	}
}
