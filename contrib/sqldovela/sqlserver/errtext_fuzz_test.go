package sqlserver

import (
	"strings"
	"testing"

	mssql "github.com/microsoft/go-mssqldb"
)

// Whatever a value holds, ErrorText leaves none of it in the text.
func FuzzSQLServerErrorText(f *testing.F) {
	f.Add(`bob"o'x`)
	f.Add(`a). b`)
	f.Add(`a' to data type x`)
	f.Add("x The duplicate key value is (y")
	templates := [][3]string{
		{"Cannot insert duplicate key in object 'dbo.t'. The duplicate key value is ", "(", ")."},
		{"String or binary data would be truncated in table 'shop.dbo.t', column 'k'. Truncated value: ", "'", "'."},
		{"Conversion failed when converting the varchar value ", "'", "' to data type int."},
		{"The conversion of the nvarchar value ", "'", "' overflowed an int column."},
	}
	f.Fuzz(func(t *testing.T, value string) {
		for _, tp := range templates {
			msg := tp[0] + tp[1] + value + "\x00SECRET\x00" + value + tp[2]
			got := ErrorText(mssql.Error{Number: 245, Message: msg})
			if strings.Contains(got, "\x00SECRET\x00") {
				t.Fatalf("%q: %q", msg, got)
			}
		}
	})
}
