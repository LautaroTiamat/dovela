package oteldovela

import "testing"

func TestDBSystem(t *testing.T) {
	for in, want := range map[string]string{
		"sqlserver": "microsoft.sql_server", "mssql": "microsoft.sql_server",
		"postgres": "postgresql", "pgx": "postgresql", "pgx/v5": "postgresql",
		"mysql": "mysql", "sqlite": "sqlite", "sqlite3": "sqlite", "": "other_sql",
	} {
		if got := dbSystem(in); got != want {
			t.Errorf("dbSystem(%q) = %q, want %q", in, got, want)
		}
	}
}
