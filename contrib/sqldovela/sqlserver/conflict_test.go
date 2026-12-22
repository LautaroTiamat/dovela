package sqlserver

import (
	"errors"
	"fmt"
	"testing"

	mssql "github.com/microsoft/go-mssqldb"
)

func TestConflict(t *testing.T) {
	for n, want := range map[int32]bool{1205: true, 3960: true, 2627: false, 4060: false, 1222: false} {
		if got := Conflict(fmt.Errorf("x: %w", mssql.Error{Number: n})); got != want {
			t.Errorf("%d: %v", n, got)
		}
	}
	if !Conflict(numbered(1205)) || Conflict(numbered(1)) || Conflict(errors.New("deadlocked")) || Conflict(nil) {
		t.Error("SQLErrorNumber")
	}
	src, err := Settings{Host: "db", Port: 1433, Name: "shop", User: "app", Password: "x"}.Source("orders")
	if err != nil || src.Conflict == nil {
		t.Errorf("the source must report conflicts: %v", err)
	}
}
