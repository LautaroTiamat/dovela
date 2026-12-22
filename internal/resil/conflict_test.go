package resil

import (
	"context"
	"testing"

	"github.com/LautaroTiamat/dovela/fault"
)

// Transaction conflicts (deadlocks) are answers of a healthy database: they
// never open a breaker.
func TestConflictsAreNeutral(t *testing.T) {
	c := newClock()
	var changes []Change
	b := newSet(c, &changes).Get("Repo")
	conflict := fault.Unavailable("transaction_conflict", "conflict").Wrap(errDown)
	if got := classify(context.Background(), conflict); got != neutral {
		t.Fatalf("outcome %v", got)
	}
	for i := 0; i < 20; i++ {
		call(t, b, conflict)
	}
	if got := b.set.States()["Repo"]; got != Closed || len(changes) != 0 {
		t.Errorf("state %s, changes %+v", got, changes)
	}
}
