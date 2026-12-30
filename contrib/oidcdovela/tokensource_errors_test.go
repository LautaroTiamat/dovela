package oidcdovela

import (
	"encoding/base64"
	"net/url"
	"strings"
	"testing"
)

// The error code of a refusal is shown only when it has the form of a code
// and repeats nothing of what the request carried of the secret.
func TestTokenSourceErrorCode(t *testing.T) {
	const id, secret = "svc@id", "p@ss w+rd-0123456789abcdef"
	ts, err := NewTokenSource(Settings{}, ClientSettings{ClientID: id, ClientSecret: secret, TokenURL: "https://idp.example.com/token"})
	if err != nil {
		t.Fatal(err)
	}
	encoded := url.QueryEscape(secret) // p%40ss+w%2Brd-0123456789abcdef
	basic := base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(id) + ":" + encoded))
	// The pieces of the Basic value used below must have the form of a code,
	// or the test would not reach the rule it is for.
	code := func(s string) string {
		t.Helper()
		if strings.ContainsAny(s, "+/=") {
			t.Fatalf("the piece %q of the Basic value %q does not have the form of a code: choose another", s, basic)
		}
		return s
	}
	shown := []string{
		"invalid_client", "invalid_request", "invalid_grant", "unauthorized_client", "unsupported_grant_type", "invalid_scope",
		"access_denied", "server_error", "temporarily_unavailable", "invalid_target", "slow_down", "AADSTS7000215", "a.b-c_d", "E1", "x",
		strings.Repeat("a", maxErrorCode),
		"x_0123456_y", "bad.rd-0123.x", // seven bytes of the secret in a row are not eight
	}
	for _, c := range shown {
		if got := ts.errorCode(c); got != c {
			t.Errorf("errorCode(%q) = %q, want it shown", c, got)
		}
	}
	hidden := []string{
		"", " ", "invalid client", "invalid_client ", "invalid\nclient", `invalid"client`, `invalid\client`, "invalid:client", "a/b", "a+b", "a=b", "a%40b", "é", "invalid_client\x00",
		strings.Repeat("a", maxErrorCode+1),
		// Pieces of the secret.
		"rd-0123456789abcdef", "RD-0123456789ABCDEF", "x.rd-01234.y", "01234567", "89abcdef", "bad_9ABCDEF.0123456789",
		// Of its form-encoded value.
		"40ss", "2Brd-012", "bad.2brd-0123456",
		// Of the value of the Basic scheme.
		code(basic[:8]), code(basic[len(basic)-12 : len(basic)-4]), "x_" + code(basic[10:18]) + "_y", strings.ToUpper(code(basic[3:20])), strings.ToLower(code(basic[3:20])),
		// Each is a piece of the secret itself.
		"p", "ss", "w", "0123456", "rd-0123",
	}
	for _, c := range hidden {
		if got := ts.errorCode(c); got != "" {
			t.Errorf("errorCode(%q) = %q, want nothing", c, got)
		}
	}
	// A secret shorter than the window is still never repeated.
	short, err := NewTokenSource(Settings{}, ClientSettings{ClientID: "a", ClientSecret: "s3cr3t", TokenURL: "https://idp.example.com/token"})
	if err != nil {
		t.Fatal(err)
	}
	for c, want := range map[string]string{"s3cr3t": "", "bad_S3CR3T_x": "", "s3cr": "", "invalid_client": "invalid_client", "s3cr4t": "s3cr4t"} {
		if got := short.errorCode(c); got != want {
			t.Errorf("with a short secret, errorCode(%q) = %q, want %q", c, got, want)
		}
	}
}
