package trace

import (
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits of the result sample recorded for a statement.
const (
	maxResultRows    = 500
	maxResultColumns = 40
	maxResultCells   = 50000   // per recorder, across all statements
	maxResultBytes   = 4 << 20 // per recorder: text of all recorded values
)

// Redacted replaces the values of result columns whose names look like
// credentials (password, secret, token, API key…), so a simulation never
// shows them even to docs users.
const Redacted = "••••••"

// Result is a sample of the rows a statement returned. Cells are nil for SQL
// NULL. Truncated is true when rows or columns were left out.
type Result struct {
	Columns   []string    `json:"columns"`             // column names
	Rows      [][]*string `json:"rows"`                // cells as text; nil is NULL
	Truncated bool        `json:"truncated,omitempty"` // rows or columns were left out
}

// sensitive reports whether a column name looks like a credential.
func sensitive(column string) bool {
	n := strings.NewReplacer("_", "", "-", "", " ", "").Replace(strings.ToLower(column))
	for _, s := range []string{"password", "passwd", "secret", "token", "apikey", "privatekey", "credential", "salt", "cookie", "session"} {
		if strings.Contains(n, s) {
			return true
		}
	}
	return false
}

// buildResult turns the columns and values of a Query into a bounded,
// redacted sample. cells and bytes are what the recorder still allows; it
// returns what the sample used of each.
func buildResult(q Query, cells, bytes int) (res *Result, usedCells, usedBytes int) {
	if len(q.Columns) == 0 || cells <= 0 || bytes <= 0 {
		return nil, 0, 0
	}
	cols := q.Columns
	res = &Result{Truncated: q.MoreRows}
	if len(cols) > maxResultColumns {
		cols, res.Truncated = cols[:maxResultColumns], true
	}
	res.Columns = make([]string, len(cols))
	hide := make([]bool, len(cols))
	for i, c := range cols {
		res.Columns[i] = truncate(c)
		hide[i] = sensitive(c)
	}
	res.Rows = [][]*string{}
	for _, row := range q.Values {
		if len(res.Rows) >= maxResultRows || usedCells+len(cols) > cells {
			res.Truncated = true
			break
		}
		size := 0
		line := make([]*string, len(cols))
		for i := range cols {
			if i >= len(row) {
				continue
			}
			s, ok := display(row[i])
			if !ok {
				continue
			}
			if hide[i] {
				s = Redacted
			}
			line[i] = &s
			size += len(s)
		}
		if usedBytes+size > bytes {
			res.Truncated = true
			break
		}
		res.Rows = append(res.Rows, line)
		usedCells += len(cols)
		usedBytes += size
	}
	return res, usedCells, usedBytes
}

// display formats a column value for people; ok is false for NULL.
func display(v any) (s string, ok bool) {
	defer func() {
		if recover() != nil { // a Valuer or Stringer that panics
			s, ok = "?", true
		}
	}()
	for range 8 {
		if v == nil {
			return "", false
		}
		rv := reflect.ValueOf(v)
		if rv.Kind() == reflect.Pointer {
			if rv.IsNil() {
				return "", false
			}
			if _, valuer := v.(driver.Valuer); !valuer {
				v = rv.Elem().Interface()
				continue
			}
		}
		switch x := v.(type) {
		case time.Time:
			return x.Format(time.RFC3339Nano), true
		case []byte:
			if utf8.Valid(x) {
				return truncate(string(x)), true
			}
			if len(x) > maxValue/2 {
				return "0x" + hex.EncodeToString(x[:maxValue/2]) + "…", true
			}
			return "0x" + hex.EncodeToString(x), true
		case string:
			return truncate(x), true
		case driver.Valuer:
			dv, err := x.Value()
			if err != nil {
				return "?", true
			}
			v = dv
			continue
		case fmt.Stringer:
			return truncate(x.String()), true
		}
		switch rv.Kind() {
		case reflect.Struct, reflect.Map, reflect.Slice, reflect.Array:
			if b, err := json.Marshal(v); err == nil {
				return truncate(string(b)), true
			}
		}
		return truncate(fmt.Sprint(v)), true
	}
	return truncate(fmt.Sprint(v)), true
}
