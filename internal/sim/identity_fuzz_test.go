package sim

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/textclean"
)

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
