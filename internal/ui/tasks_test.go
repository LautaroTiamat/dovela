package ui

import (
	"errors"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/internal/reason"
)

// The texts that package schedule writes are shown in the reader's language,
// and what comes from the application as it is.
func TestTaskTexts(t *testing.T) {
	en, es := &page{Lang: lang.English}, &page{Lang: lang.Spanish}
	cause := errors.New("read: timed out: again")
	for _, c := range []struct{ outcome, text, es string }{
		{"lost", reason.Lost, "su réplica se detuvo, o perdió la base de datos"},
		{"lost", reason.Replaced, "otra réplica tomó su lugar"},
		{"failed", reason.Exited, "la tarea terminó su goroutine"},
		{"interrupted", reason.Because(reason.Stopped, cause), "el servidor se detuvo: read: timed out: again"},
		{"interrupted", reason.Because(reason.Unanswered, cause), "la base de datos no respondió durante demasiado tiempo: read: timed out: again"},
		{"timeout", reason.Because(reason.Timeout(90*time.Minute), cause), "tardó más de 1h30m0s: read: timed out: again"},
		// From the application, or from a later version.
		{"failed", "the server stopped: by itself", "the server stopped: by itself"},
		{"failed", "panic: nil map", "panic: nil map"},
		{"lost", "eaten by a grue: twice", "eaten by a grue: twice"},
	} {
		if got := en.Reason(c.outcome, c.text); got != c.text {
			t.Errorf("English: %q, want it as stored: %q", got, c.text)
		}
		if got := es.Reason(c.outcome, c.text); got != c.es {
			t.Errorf("Spanish of %q: %q, want %q", c.text, got, c.es)
		}
	}
	for text, want := range map[string]string{
		"every 1h": "cada 1h", "every 1h30m": "cada 1h30m", "custom": "personalizada",
		"0 3 * * *": "0 3 * * *", "@daily": "@daily", "every full moon": "every full moon",
	} {
		if got := es.Schedule(text); got != want {
			t.Errorf("Spanish of %q: %q, want %q", text, got, want)
		}
		if got := en.Schedule(text); got != text {
			t.Errorf("English of %q: %q", text, got)
		}
	}
}
