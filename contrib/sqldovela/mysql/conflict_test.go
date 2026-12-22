package mysql

import (
	"errors"
	"fmt"
	"testing"

	driver "github.com/go-sql-driver/mysql"
)

func TestConflict(t *testing.T) {
	for n, want := range map[uint16]bool{1213: true, 1205: false, 1062: false, 1040: false} {
		if got := Conflict(fmt.Errorf("x: %w", &driver.MySQLError{Number: n})); got != want {
			t.Errorf("%d: %v", n, got)
		}
	}
	if Conflict(errors.New("Deadlock found")) || Conflict(nil) {
		t.Error("only server errors are conflicts")
	}
	src, err := Settings{Host: "db", Name: "shop", User: "app"}.Source("orders")
	if err != nil || src.Conflict == nil {
		t.Errorf("the source must report conflicts: %v", err)
	}
}
