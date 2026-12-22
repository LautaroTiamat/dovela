package dovela

import (
	"flag"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/apicheck"
)

var update = flag.Bool("update", false, "record additions to the public API in api/v1.txt")

// TestAPICompatibility enforces the compatibility promise of v1: every
// exported declaration of the public packages recorded in api/v1.txt must
// still exist with the same signature. Generated code of older Dovela
// versions calls these packages, so a removal would break applications on
// upgrade.
func TestAPICompatibility(t *testing.T) {
	res, err := apicheck.Compare("api/v1.txt", *update, ".", ".", "./env", "./etag", "./fault", "./live", "./page", "./rt", "./schedule", "./trace")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removed) > 0 {
		t.Errorf("breaking change: these recorded declarations were removed or changed:\n  %s", strings.Join(res.Removed, "\n  "))
	}
	if len(res.Grown) > 0 {
		t.Errorf("breaking change: these interfaces got new methods, and every implementation outside Dovela would stop compiling; add a separate interface instead (see docs/COMPATIBILITY.md):\n  %s", strings.Join(res.Grown, "\n  "))
	}
	if len(res.Added) > 0 {
		t.Errorf("new API is not recorded; review it and run `go test -run TestAPICompatibility -update`:\n  %s", strings.Join(res.Added, "\n  "))
	}
}
