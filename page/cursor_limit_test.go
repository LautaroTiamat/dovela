package page

import (
	"strings"
	"testing"
)

// TestEveryCursorCanBeRead: EncodeCursor never makes a cursor that
// DecodeCursor refuses for its length.
func TestEveryCursorCanBeRead(t *testing.T) {
	var got string
	long := strings.Repeat("é", 2000)
	c, err := EncodeCursor("name", long)
	if err != nil {
		t.Fatal(err)
	}
	if err := DecodeCursor(c, "name", &got); err != nil || got != long {
		t.Errorf("a %d-byte cursor: %v", len(c), err)
	}
	if _, err := EncodeCursor("name", strings.Repeat("x", 7000)); err == nil {
		t.Error("a cursor over the limit was accepted")
	}
}
