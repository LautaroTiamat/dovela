package secretname

import (
	"slices"
	"strings"
	"testing"
)

// TestIs: the names that look like secrets, and look-alikes that do not.
func TestIs(t *testing.T) {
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
		// Header names.
		"X-API-Key": true, "X-Refresh-Token": true, "X-Auth-Token": true, "X-Client-Secret": true,
		"X-CSRF-Token": false, "X-Requested-With": false, "X-Request-Id": false, "User-Agent": false,
		"Accept-Language": false, "If-Match": false,
	} {
		if got := Is(name); got != want {
			t.Errorf("Is(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestWords(t *testing.T) {
	t.Parallel()
	for in, want := range map[string][]string{
		"APIKey":          {"api", "key"},
		"userID":          {"user", "id"},
		"card_last4":      {"card", "last4"},
		"x-api-key":       {"x", "api", "key"},
		"HTTPServerToken": {"http", "server", "token"},
		"__":              nil,
	} {
		if got := Words(in); !slices.Equal(got, want) {
			t.Errorf("Words(%q) = %v, want %v", in, got, want)
		}
	}
}

// FuzzIs: any name is split without panicking into non-empty, lower-case
// words.
func FuzzIs(f *testing.F) {
	for _, s := range []string{"APIKey", "password_hash", "x-api-key", "ÀÉÎ", "a\x00b", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		_ = Is(s)
		for _, w := range Words(s) {
			if w == "" || w != strings.ToLower(w) {
				t.Fatalf("Words(%q) has word %q", s, w)
			}
		}
	})
}
