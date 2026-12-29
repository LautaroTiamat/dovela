package sim

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/textclean"
)

func reasonOf(err error) string {
	var ie *InputError
	if errors.As(err, &ie) {
		return ie.Reason
	}
	if err != nil {
		return "other: " + err.Error()
	}
	return ""
}

// The caller to simulate as is bounded: its subject, its scopes and its
// claims.
func TestAsValidate(t *testing.T) {
	scopes := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "s:" + strings.Repeat("x", i%7+1)
		}
		return out
	}
	// {"k":"xxx…"} of exactly n bytes as compact JSON.
	claims := func(n int) map[string]any {
		return map[string]any{"k": strings.Repeat("x", n-len(`{"k":""}`))}
	}
	cases := []struct {
		name string
		as   As
		want string
	}{
		{"a subject", As{Subject: "user-42"}, ""},
		{"an issuer and a subject", As{Subject: "https://id.example.com/realms/a#0b1c2d3e"}, ""},
		{"a subject that is not ASCII", As{Subject: "usuario-ñ-日本"}, ""},
		{"a space inside", As{Subject: "John Smith"}, ""},
		{"512 bytes", As{Subject: strings.Repeat("a", MaxSubject)}, ""},
		{"513 bytes", As{Subject: strings.Repeat("a", MaxSubject+1)}, ReasonSubject},
		{"no subject", As{}, ReasonSubject},
		{"no subject with scopes", As{Scopes: []string{"a"}}, ReasonSubject},
		{"a line break", As{Subject: "user\nadmin"}, ReasonSubject},
		{"a carriage return", As{Subject: "user\rsubject=admin"}, ReasonSubject},
		{"a NUL", As{Subject: "user\x00"}, ReasonSubject},
		{"an escape", As{Subject: "user\x1b[31m"}, ReasonSubject},
		{"a DEL", As{Subject: "user\x7f"}, ReasonSubject},
		{"a right-to-left override", As{Subject: "user\u202egro"}, ReasonSubject},
		{"a zero-width space", As{Subject: "ad\u200bmin"}, ReasonSubject},
		{"a line separator", As{Subject: "a\u2028b"}, ReasonSubject},
		{"invalid UTF-8", As{Subject: "user\xff"}, ReasonSubject},
		{"a space before", As{Subject: " user"}, ReasonSubject},
		{"a space after", As{Subject: "user "}, ReasonSubject},
		{"only spaces", As{Subject: "   "}, ReasonSubject},
		{"scopes", As{Subject: "u", Scopes: []string{"notes:read", "notes:write"}}, ""},
		{"no scope at all", As{Subject: "u", Scopes: []string{}}, ""},
		{"50 scopes", As{Subject: "u", Scopes: scopes(MaxScopes)}, ""},
		{"51 scopes", As{Subject: "u", Scopes: scopes(MaxScopes + 1)}, ReasonScopes},
		{"an empty scope", As{Subject: "u", Scopes: []string{""}}, ReasonScopes},
		{"a scope with a space", As{Subject: "u", Scopes: []string{"a b"}}, ReasonScopes},
		{"a scope with a quote", As{Subject: "u", Scopes: []string{`a"b`}}, ReasonScopes},
		{"a scope with a backslash", As{Subject: "u", Scopes: []string{`a\b`}}, ReasonScopes},
		{"a scope with a line break", As{Subject: "u", Scopes: []string{"a\nb"}}, ReasonScopes},
		{"a scope that is not ASCII", As{Subject: "u", Scopes: []string{"ñ"}}, ReasonScopes},
		{"a scope of 129 bytes", As{Subject: "u", Scopes: []string{strings.Repeat("a", 129)}}, ReasonScopes},
		{"claims", As{Subject: "u", Claims: map[string]any{"tenant": "acme", "roles": []any{"admin"}, "n": 1.5}}, ""},
		{"empty claims", As{Subject: "u", Claims: map[string]any{}}, ""},
		{"claims of 16 KiB", As{Subject: "u", Claims: claims(MaxClaimsBytes)}, ""},
		{"claims of 16 KiB and a byte", As{Subject: "u", Claims: claims(MaxClaimsBytes + 1)}, ReasonClaims},
		{"claims of 17 KiB", As{Subject: "u", Claims: claims(17 << 10)}, ReasonClaims},
		{"claims that JSON cannot hold", As{Subject: "u", Claims: map[string]any{"f": func() {}}}, ReasonClaims},
	}
	for _, c := range cases {
		if got := reasonOf(c.as.Validate()); got != c.want {
			t.Errorf("%s: refused for %q, want %q", c.name, got, c.want)
		}
	}
}

// FuzzAsValidate: an accepted subject is valid UTF-8 within the limit that
// shows exactly as it is, and accepted scopes are scope tokens.
func FuzzAsValidate(f *testing.F) {
	for _, s := range []string{"user-42", "a\nb", "a\u202eb", "\xff", " a", strings.Repeat("é", 300), ""} {
		f.Add(s, "notes:read")
	}
	f.Fuzz(func(t *testing.T, subject, scope string) {
		a := As{Subject: subject, Scopes: []string{scope}}
		if a.Validate() != nil {
			return
		}
		if subject == "" || len(subject) > MaxSubject || !utf8.ValidString(subject) || strings.TrimSpace(subject) != subject {
			t.Fatalf("accepted the subject %q", subject)
		}
		for _, r := range subject {
			if textclean.Hidden(r) {
				t.Fatalf("the accepted subject %q holds %U", subject, r)
			}
		}
		if !model.ValidScope(scope) || strings.ContainsAny(scope, " \t\r\n\"\\") {
			t.Fatalf("accepted the scope %q", scope)
		}
	})
}

func okBegin(ctx context.Context) (context.Context, func() error, error) {
	return ctx, func() error { return nil }, nil
}

// The chosen caller exists only inside a simulation of an endpoint that has
// a caller: never in a real request, never outside a simulation, and never
// when it is out of bounds.
func TestIdentityOnlyInSimulation(t *testing.T) {
	t.Parallel()
	var seen []*As
	var simulating []bool
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, Identity(r.Context()))
		simulating = append(simulating, IsSimulation(r.Context()))
	})
	secured := &model.Endpoint{ID: "notes.get", Method: http.MethodGet, Path: "/notes", Security: "apikey", Simulable: true}
	public := &model.Endpoint{ID: "notes.list", Method: http.MethodGet, Path: "/list", Security: "none", Simulable: true}
	as := &As{Subject: "user-42", Scopes: []string{"a"}, Claims: map[string]any{"tenant": "acme"}}

	// A simulation of a secured endpoint carries it.
	res, err := Run(context.Background(), handler, okBegin, secured, Request{As: as})
	if err != nil || len(seen) != 1 || seen[0] != as || !simulating[0] {
		t.Fatalf("simulation: %v, saw %v", err, seen)
	}
	if slices.Contains(res.Warnings, WarnAsIgnored) {
		t.Error("a simulation that used the caller says it was ignored")
	}
	// A plain simulation carries none.
	if _, err := Run(context.Background(), handler, okBegin, secured, Request{}); err != nil || seen[1] != nil {
		t.Fatalf("plain simulation: %v, saw %v", err, seen[1])
	}
	// An endpoint without authentication has no caller: ignored, and said.
	res, err = Run(context.Background(), handler, okBegin, public, Request{As: as})
	if err != nil || seen[2] != nil || !slices.Contains(res.Warnings, WarnAsIgnored) {
		t.Fatalf("public endpoint: %v, saw %v, warnings %q", err, seen[2], res.Warnings)
	}
	if res, _ := Run(context.Background(), handler, okBegin, public, Request{}); slices.Contains(res.Warnings, WarnAsIgnored) {
		t.Error("a plain simulation of a public endpoint warns about a caller")
	}
	runs := len(seen)

	// A real request never does: it is refused before the handler.
	if _, err := Trace(context.Background(), handler, secured, Request{As: as}, "192.0.2.1:0"); reasonOf(err) != ReasonAsOnSend {
		t.Errorf("a traced request with a caller: %v", err)
	}
	// Out of bounds: refused before the transaction begins.
	began := false
	begin := func(ctx context.Context) (context.Context, func() error, error) {
		began = true
		return okBegin(ctx)
	}
	for _, bad := range []*As{{}, {Subject: "a\nb"}, {Subject: strings.Repeat("a", MaxSubject+1)}, {Subject: "u", Scopes: make([]string, MaxScopes+1)}} {
		if _, err := Run(context.Background(), handler, begin, secured, Request{As: bad}); reasonOf(err) == "" || strings.HasPrefix(reasonOf(err), "other") {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if len(seen) != runs || began {
		t.Errorf("a refused caller ran the handler (%d runs) or began the transaction (%v)", len(seen)-runs, began)
	}

	// Outside a simulation the value is not read, even if a context had it.
	forged := context.WithValue(context.Background(), asKey{}, as)
	if Identity(forged) != nil {
		t.Error("Identity answers outside a simulation")
	}
	if Identity(context.Background()) != nil || Identity(Mark(context.Background())) != nil {
		t.Error("Identity answers without a chosen caller")
	}
	// A real request whose context was derived from such a value has none
	// either: only Run marks a simulation.
	if _, err := Trace(forged, handler, secured, Request{}, "192.0.2.1:0"); err != nil || seen[len(seen)-1] != nil || simulating[len(simulating)-1] {
		t.Errorf("traced request: %v, saw %v", err, seen[len(seen)-1])
	}
}

func TestHasCaller(t *testing.T) {
	for sec, want := range map[string]bool{"": false, "none": false, "apikey": true, "bearer": true, "apikey bearer": true} {
		if got := HasCaller(&model.Endpoint{Security: sec}); got != want {
			t.Errorf("security %q: %v", sec, got)
		}
	}
}
