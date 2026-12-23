package analyzer

import (
	"slices"
	"strings"
	"testing"
)

// TestSecretName: the names that look like secrets, and look-alikes that do
// not.
func TestSecretName(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"password": true, "Password": true, "hashed_password": true, "PasswordHash": true, "pwd": true,
		"APIKey": true, "api_key": true, "x-api-key": true, "ClientSecret": true, "PrivateKey": true,
		"token": true, "AccessToken": true, "refresh_token": true, "user.password": true,
		"SSN": true, "userPIN": true, "card_number": true, "CVV": true, "otp": true, "salt": true,
		"PasswordChangedAt": false, "TokenType": false, "next_page_token": false, "csrfToken": false,
		"Tokens": false, "pinned": false, "shipping": false, "ID": false, "PublicKey": false, "": false,
		"api_key_id": false, "secretQuestion": false, "ñandú": false,
		"SessionCookie": true, "cookie": true, "Set-Cookie": true, "set_cookie": true, "setcookie": true,
		"CookieName": false, "CookiePath": false, "Cookies": false,
	} {
		if got := secretName(name); got != want {
			t.Errorf("secretName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestNameWords(t *testing.T) {
	t.Parallel()
	for in, want := range map[string][]string{
		"APIKey":          {"api", "key"},
		"userID":          {"user", "id"},
		"card_last4":      {"card", "last4"},
		"x-api-key":       {"x", "api", "key"},
		"HTTPServerToken": {"http", "server", "token"},
		"__":              nil,
	} {
		if got := nameWords(in); !slices.Equal(got, want) {
			t.Errorf("nameWords(%q) = %v, want %v", in, got, want)
		}
	}
}

// FuzzSecretName: any name is split without panicking into non-empty,
// lower-case words.
func FuzzSecretName(f *testing.F) {
	for _, s := range []string{"APIKey", "password_hash", "x-api-key", "ÀÉÎ", "a\x00b", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		_ = secretName(s)
		for _, w := range nameWords(s) {
			if w == "" || w != strings.ToLower(w) {
				t.Fatalf("nameWords(%q) has word %q", s, w)
			}
		}
	})
}
