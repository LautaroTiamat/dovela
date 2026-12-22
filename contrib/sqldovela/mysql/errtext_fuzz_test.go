package mysql

import (
	"strings"
	"testing"

	driver "github.com/go-sql-driver/mysql"
)

// Whatever a value holds, ErrorText leaves none of it in the text.
func FuzzMySQLErrorText(f *testing.F) {
	f.Add(`bob"o'x`)
	f.Add(`a' for key 'b`)
	f.Add(`x\' for column 'n`)
	templates := [][2]string{
		{"Duplicate entry ", " for key 'users.email'"},
		{"Incorrect integer value: ", " for column 'n' at row 1"},
		{"Truncated incorrect DOUBLE value: ", ""},
		{"Incorrect datetime value: ", " for function str_to_date"},
	}
	f.Fuzz(func(t *testing.T, value string) {
		for _, tp := range templates {
			msg := tp[0] + "'" + value + "\x00SECRET\x00" + value + "'" + tp[1]
			got := ErrorText(&driver.MySQLError{Number: 1062, Message: msg})
			if strings.Contains(got, "\x00SECRET\x00") {
				t.Fatalf("%q: %q", msg, got)
			}
		}
	})
}
