package postgres

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// Whatever a value holds, ErrorText leaves none of it in the text.
func FuzzPostgresErrorText(f *testing.F) {
	f.Add(`x"y'z`)
	f.Add(`a" is out of range "b`)
	f.Add(`\"`)
	templates := [][2]string{
		{"invalid input syntax for type bigint: ", ""},
		{"value ", " is out of range for type integer"},
		{`invalid value for parameter "TimeZone": `, ""},
	}
	f.Fuzz(func(t *testing.T, value string) {
		for _, tp := range templates {
			msg := tp[0] + `"` + value + "\x00SECRET\x00" + value + `"` + tp[1]
			got := ErrorText(&pgconn.PgError{Severity: "ERROR", Code: "22P02", Message: msg})
			if strings.Contains(got, "\x00SECRET\x00") {
				t.Fatalf("%q: %q", msg, got)
			}
		}
	})
}
