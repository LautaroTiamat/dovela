package fault_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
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
	for k := fault.KindInternal; k <= fault.KindPreconditionRequired; k++ {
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
