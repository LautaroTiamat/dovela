package codegen

import (
	"go/token"
	"testing"
)

// A reason that two generated files give, for the same place, is reported
// once.
func TestRefusedOnce(t *testing.T) {
	g := &generator{}
	g.refuse(token.NoPos, "move it", "package %s is internal to another directory", "a")
	g.refuse(token.NoPos, "move it", "package %s is internal to another directory", "a")
	g.refuse(token.NoPos, "move it", "package %s is internal to another directory", "b")
	refused := g.refusal()
	if len(refused.Diagnostics) != 2 {
		t.Fatalf("%d diagnostics: %+v", len(refused.Diagnostics), refused.Diagnostics)
	}
	for i, pkg := range []string{"a", "b"} {
		d := refused.Diagnostics[i]
		if d.Rule != "DOV140" || d.Hint != "move it" || d.Message != "package "+pkg+" is internal to another directory" {
			t.Errorf("%+v", d)
		}
	}
	if got, want := refused.Error(), "cannot generate code:\n  package a is internal to another directory\n  package b is internal to another directory"; got != want {
		t.Errorf("Error() = %q", got)
	}
}
