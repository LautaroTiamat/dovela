package kinds

import (
	"net/http"
	"testing"

	"github.com/LautaroTiamat/dovela/fault"
)

// TestEveryKindIsMapped: each kind has its own status and a constructor the
// analyzer recognizes, so a new kind cannot be half added.
func TestEveryKindIsMapped(t *testing.T) {
	byKind := map[fault.Kind]string{}
	for name, k := range Constructors {
		byKind[k] = name
	}
	seen := map[int]fault.Kind{}
	for k := fault.KindInternal; k.String() != "internal" || k == fault.KindInternal; k++ {
		if _, ok := byKind[k]; !ok {
			t.Errorf("kind %s has no constructor in Constructors", k)
		}
		st := Status(k)
		if prev, dup := seen[st]; dup {
			t.Errorf("kinds %s and %s share status %d", prev, k, st)
		}
		seen[st] = k
		if k != fault.KindInternal && st == http.StatusInternalServerError {
			t.Errorf("kind %s falls back to 500", k)
		}
	}
	if Status(fault.KindPreconditionFailed) != http.StatusPreconditionFailed {
		t.Error("precondition_failed is not 412")
	}
	if Status(fault.KindPreconditionRequired) != http.StatusPreconditionRequired {
		t.Error("precondition_required is not 428")
	}
	if Status(fault.KindNotImplemented) != http.StatusNotImplemented || Constructors["NotImplemented"] != fault.KindNotImplemented {
		t.Error("not_implemented is not 501")
	}
}
