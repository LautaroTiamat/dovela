package sqlserver

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	mssqldb "github.com/microsoft/go-mssqldb"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/outage"
)

type numbered int32

func (n numbered) Error() string         { return "sql error" }
func (n numbered) SQLErrorNumber() int32 { return int32(n) }

func TestDown(t *testing.T) {
	yes := []error{
		mssqldb.Error{Number: 4060},
		fmt.Errorf("query: %w", mssqldb.Error{Number: 40613}),
		mssqldb.Error{Number: 18456, All: []mssqldb.Error{{Number: 4060}, {Number: 18456}}},
		numbered(4063),
	}
	no := []error{
		mssqldb.Error{Number: 18456},
		mssqldb.Error{Number: 2627},
		numbered(547),
		errors.New("other"),
	}
	for _, err := range yes {
		if !down(err) {
			t.Errorf("%#v should be an outage", err)
		}
	}
	for _, err := range no {
		if down(err) {
			t.Errorf("%#v is not an outage", err)
		}
	}
}

// Logs and traces of GORM use the text of sqldovela/sqlserver, which leaves
// out the value of a failed conversion.
func TestErrorTextIsRegistered(t *testing.T) {
	err := mssqldb.Error{Number: 245, Message: "Conversion failed when converting the varchar value 'alice@example.com' to data type int."}
	if got := outage.Text("sqlserver", err); strings.Contains(got, "alice") {
		t.Errorf("text %q", got)
	}
}
