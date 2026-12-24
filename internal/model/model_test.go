package model

import (
	"encoding/json"
	"testing"
)

// A float64 would round them, and the docs would show and send another ID.
func TestDecodeKeepsBigIntegers(t *testing.T) {
	m, err := Decode([]byte(`{"schema": 1, "schemas": [{"name": "Book", "properties": [{"name": "id", "schema": {"type": "integer", "example": 1234567890123456789}}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(m.Schemas[0].Properties[0].Schema.Example); string(got) != "1234567890123456789" {
		t.Errorf("the example is %s", got)
	}
}

func TestPackageName(t *testing.T) {
	for dir, want := range map[string]string{
		"dovelagen": "dovelagen", "dovela-gen": "dovelagen", "Gen2": "gen2", "1func": "func",
		"123": "dovelagen", "pkg": "dovelagen", "": "dovelagen", "café_x": "caf_x",
	} {
		if got := PackageName(dir); got != want {
			t.Errorf("PackageName(%q) = %q, want %q", dir, got, want)
		}
	}
}

// A header parameter named Cookie, in any letter case, reads every cookie of
// the host; other headers, and cookie parameters, are not that header.
func TestCookieHeader(t *testing.T) {
	for _, tc := range []struct {
		p           Param
		header, any bool
	}{
		{Param{Name: "Cookie", In: "header"}, true, true},
		{Param{Name: "cookie", In: "header"}, true, true},
		{Param{Name: " COOKIE ", In: "header"}, true, true},
		{Param{Name: "Cookies", In: "header"}, false, false},
		{Param{Name: "Set-Cookie", In: "header"}, false, false},
		{Param{Name: "Cookie", In: "query"}, false, false},
		{Param{Name: "sid", In: "cookie"}, false, true},
		{Param{Name: "Cookie", In: "cookie"}, false, true},
	} {
		if got := tc.p.CookieHeader(); got != tc.header {
			t.Errorf("%+v: CookieHeader %v", tc.p, got)
		}
		ep := &Endpoint{Params: []Param{{Name: "id", In: "path"}, tc.p}}
		if got := ep.ReadsCookies(); got != tc.any {
			t.Errorf("%+v: ReadsCookies %v", tc.p, got)
		}
	}
	if (&Endpoint{}).ReadsCookies() {
		t.Error("an endpoint without parameters reads cookies")
	}
}

// Replayable: stored responses can be replays; 5xx, 429 and errors answered
// before the key is claimed cannot.
func TestReplayable(t *testing.T) {
	for _, c := range []struct {
		r    Reply
		want bool
	}{
		{Reply{Status: 201}, true},
		{Reply{Status: 204}, true},
		{Reply{Status: 400, Problem: true, Codes: []string{"invalid_input", "invalid_idempotency_key"}}, true},
		{Reply{Status: 400, Problem: true, Codes: []string{"invalid_idempotency_key", "body_timeout"}}, false},
		{Reply{Status: 401, Problem: true, Codes: []string{"invalid_api_key"}}, false},
		{Reply{Status: 409, Problem: true, Codes: []string{"idempotency_in_progress"}}, false},
		{Reply{Status: 409, Problem: true, Codes: []string{"idempotency_in_progress", "note_locked"}}, true},
		{Reply{Status: 422, Problem: true, Codes: []string{"idempotency_key_reused"}}, false},
		{Reply{Status: 429, Problem: true, Codes: []string{"rate_limited"}}, false},
		{Reply{Status: 503, Problem: true, Codes: []string{"dependency_unavailable"}}, false},
	} {
		if got := c.r.Replayable(); got != c.want {
			t.Errorf("%+v: Replayable %v, want %v", c.r, got, c.want)
		}
	}
}
