package lang

import (
	"context"
	"strings"
	"testing"
)

func TestEveryLanguageHasEveryMessage(t *testing.T) {
	for tag, msgs := range messages {
		for key, en := range messages[English] {
			m, ok := msgs[key]
			if !ok {
				t.Errorf("%s lacks %q", tag, key)
				continue
			}
			if strings.Count(m, "%") != strings.Count(en, "%") {
				t.Errorf("%s %q has different arguments than English", tag, key)
			}
		}
	}
	for code, m := range builtin {
		if m[English] == "" || m[Spanish] == "" {
			t.Errorf("built-in %s lacks a translation", code)
		}
	}
}

// Each built-in message names one code, so BuiltinMessage finds the right
// translation from the message alone.
func TestBuiltinMessagesDistinct(t *testing.T) {
	seen := map[string]string{}
	for code, m := range builtin {
		if other, dup := seen[m[English]]; dup {
			t.Errorf("%s and %s share the English message %q", code, other, m[English])
		}
		seen[m[English]] = code
	}
	if len(BuiltinEnglish()) != len(builtin) {
		t.Errorf("BuiltinEnglish lists %d messages, want %d", len(BuiltinEnglish()), len(builtin))
	}
	if got, ok := BuiltinMessage(Spanish, "Mensaje propio."); ok || got != "Mensaje propio." {
		t.Errorf("an application message was recognized as built-in: %q %v", got, ok)
	}
}

func TestBuiltinKeepsApplicationMessages(t *testing.T) {
	if got := Builtin(Spanish, "invalid_input", "The request input is not valid."); got == "The request input is not valid." {
		t.Error("a built-in message was not translated")
	}
	if got := Builtin(Spanish, "invalid_input", "Mensaje propio."); got != "Mensaje propio." {
		t.Errorf("an application message with a built-in code was replaced: %q", got)
	}
}

func TestContext(t *testing.T) {
	if From(context.Background()) != English || From(With(context.Background(), Spanish)) != Spanish {
		t.Error("language not carried by the context")
	}
	if Message(Spanish, MaxLen, 3) != "debe tener como máximo 3 caracteres" {
		t.Error(Message(Spanish, MaxLen, 3))
	}
	if Title(Spanish, 404) != "No encontrado" || Title(English, 404) != "Not Found" || Title(Spanish, 418) != "I'm a teapot" {
		t.Error("titles")
	}
}

// A 501 problem has a Spanish title, as the other problems do.
func TestTitleNotImplemented(t *testing.T) {
	if Title(Spanish, 501) != "No implementado" || StatusText(Spanish, 501) != "No implementado" || Title(English, 501) != "Not Implemented" {
		t.Errorf("titles of 501: %q %q %q", Title(Spanish, 501), StatusText(Spanish, 501), Title(English, 501))
	}
}
