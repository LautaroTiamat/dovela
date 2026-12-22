package postgres

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestConflict(t *testing.T) {
	for code, want := range map[string]bool{"40001": true, "40P01": true, "23505": false, "57P03": false, "08006": false} {
		if got := Conflict(fmt.Errorf("x: %w", &pgconn.PgError{Code: code})); got != want {
			t.Errorf("%s: %v", code, got)
		}
	}
	if Conflict(errors.New("deadlock detected")) || Conflict(nil) {
		t.Error("only server errors are conflicts")
	}
	src, err := Settings{Host: "db", Name: "shop", User: "app"}.Source("orders")
	if err != nil || src.Conflict == nil {
		t.Errorf("the source must report conflicts: %v", err)
	}
}
