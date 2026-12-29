package dovela

import (
	"slices"
	"testing"
)

// This file holds the one table of the caller of a simulation. It is shared
// by the two changes that touch it: the caller that a reader of the docs
// chooses (DOCS_SIMULATE_AS_ROLES), and the default scopes of a plain
// simulation, which simulationPrincipal builds.

// TestSimulationPrincipalScopes pins the scopes of the caller of a simulation:
// those that the endpoint requires, unless the reader chose others.
func TestSimulationPrincipalScopes(t *testing.T) {
	h, app, f := asServer(t, nil, []string{"docs-as"})
	c := readerOf(t, h, f, "reader-1", "docs-as")
	for _, tc := range []struct {
		name, as string
		subject  string
		scopes   []string
	}{
		{"a plain simulation", ``, "simulation", []string{"notes:read"}},
		{"a subject alone keeps them", `,"as":{"subject":"u"}`, "u", []string{"notes:read"}},
		{"null keeps them", `,"as":{"subject":"u","scopes":null}`, "u", []string{"notes:read"}},
		{"another scope replaces them", `,"as":{"subject":"u","scopes":["c"]}`, "u", []string{"c"}},
		{"more scopes", `,"as":{"subject":"u","scopes":["notes:read","c"]}`, "u", []string{"notes:read", "c"}},
		{"an empty list means none", `,"as":{"subject":"u","scopes":[]}`, "u", nil},
	} {
		a := consoleRun(t, c, "simulate", "notes.get", `{"path":{"id":"7"}`+tc.as+`}`)
		seen := app.runs()
		if a.Code != 200 || len(seen) != 1 || seen[0].Scheme != "simulation" || seen[0].Subject != tc.subject || !slices.Equal(seen[0].Scopes, tc.scopes) {
			t.Errorf("%s: %d, the handler saw %+v, want the scopes %q", tc.name, a.Code, seen, tc.scopes)
		}
	}
	// The scopes of the route are never changed by a simulation that chose
	// others.
	if a := consoleRun(t, c, "simulate", "notes.get", `{"path":{"id":"7"}}`); a.Code != 200 {
		t.Fatal(a.Raw)
	}
	if s := app.runs(); len(s) != 1 || !slices.Equal(s[0].Scopes, []string{"notes:read"}) {
		t.Errorf("after other simulations, a plain one saw %+v", s)
	}
	if p := simulationPrincipal(&routeAuth{scopes: []string{"a", "b"}}); p.Scheme != "simulation" || p.Subject != "simulation" || !slices.Equal(p.Scopes, []string{"a", "b"}) || p.Claims != nil {
		t.Errorf("simulationPrincipal = %+v", p)
	}
}
