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
