package gormdovela

import (
	"database/sql"
	"database/sql/driver"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"

	"github.com/LautaroTiamat/dovela/trace"
)

// sampleRows is how many returned rows are kept for the trace; trace applies
// its own, equal or lower, limits.
const sampleRows = 500

var schemas sync.Map // schema cache for destination types

var (
	timeType    = reflect.TypeFor[time.Time]()
	valuerType  = reflect.TypeFor[driver.Valuer]()
	scannerType = reflect.TypeFor[sql.Scanner]()
	bytesType   = reflect.TypeFor[[]byte]()
)

// capture copies a sample of the rows a SELECT scanned into its destination
// (db.Statement.ReflectValue) into q, so the docs UI can show them as a table.
func capture(db *gorm.DB, q *trace.Query) {
	st := db.Statement
	rv := st.ReflectValue
	for rv.IsValid() && (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface) {
		if rv.IsNil() {
			return
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() {
		return
	}
	t := rv.Type()
	if !scalar(t) && (rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array) {
		n := rv.Len()
		rows := make([]reflect.Value, 0, min(n, sampleRows))
		for i := 0; i < n && i < sampleRows; i++ {
			rows = append(rows, rv.Index(i))
		}
		q.MoreRows = n > sampleRows
		fill(db, q, elem(t), rows)
		return
	}
	var rows []reflect.Value
	if db.RowsAffected > 0 {
		rows = []reflect.Value{rv}
	}
	fill(db, q, t, rows)
}

func elem(t reflect.Type) reflect.Type {
	t = t.Elem()
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// scalar reports whether t is stored in a single column.
func scalar(t reflect.Type) bool {
	if t == timeType || t == bytesType || t.Implements(valuerType) || reflect.PointerTo(t).Implements(scannerType) {
		return true
	}
	switch t.Kind() {
	case reflect.Struct, reflect.Map, reflect.Slice, reflect.Array:
		return false
	}
	return true
}

// fill sets q.Columns and q.Values from rows of type t.
func fill(db *gorm.DB, q *trace.Query, t reflect.Type, rows []reflect.Value) {
	st := db.Statement
	switch {
	case scalar(t):
		q.Columns = []string{scalarColumn(st)}
		for _, r := range rows {
			q.Values = append(q.Values, []any{value(r)})
		}
	case t.Kind() == reflect.Map && t.Key().Kind() == reflect.String:
		seen := map[string]bool{}
		for _, r := range rows {
			r = deref(r)
			if !r.IsValid() {
				continue
			}
			for _, k := range r.MapKeys() {
				if !seen[k.String()] {
					seen[k.String()] = true
					q.Columns = append(q.Columns, k.String())
				}
			}
		}
		slices.Sort(q.Columns)
		for _, r := range rows {
			r = deref(r)
			if !r.IsValid() {
				continue
			}
			row := make([]any, len(q.Columns))
			for i, c := range q.Columns {
				if v := r.MapIndex(reflect.ValueOf(c).Convert(t.Key())); v.IsValid() {
					row[i] = value(v)
				}
			}
			q.Values = append(q.Values, row)
		}
	case t.Kind() == reflect.Struct:
		sch, err := schema.Parse(reflect.New(t).Interface(), &schemas, db.NamingStrategy)
		if err != nil {
			return
		}
		fields := columns(sch, st)
		for _, f := range fields {
			q.Columns = append(q.Columns, f.DBName)
		}
		for _, r := range rows {
			r = deref(r)
			if !r.IsValid() {
				continue
			}
			row := make([]any, len(fields))
			for i, f := range fields {
				v, _ := f.ValueOf(st.Context, r)
				row[i] = v
			}
			q.Values = append(q.Values, row)
		}
	}
}

// columns returns the fields of sch that the statement read: the selected
// ones when it named them, all column fields otherwise.
func columns(sch *schema.Schema, st *gorm.Statement) []*schema.Field {
	want := map[string]bool{}
	for _, s := range st.Selects {
		s = strings.ToLower(strings.Trim(strings.TrimSpace(s), "`\"[]"))
		if i := strings.LastIndexByte(s, '.'); i >= 0 {
			s = s[i+1:]
		}
		want[s] = true
	}
	all := len(want) == 0 || want["*"]
	var out, picked []*schema.Field
	for _, name := range sch.DBNames {
		f := sch.FieldsByDBName[name]
		if f == nil || slices.Contains(st.Omits, f.Name) || slices.Contains(st.Omits, name) {
			continue
		}
		out = append(out, f)
		if want[strings.ToLower(name)] || want[strings.ToLower(f.Name)] {
			picked = append(picked, f)
		}
	}
	if all || len(picked) == 0 {
		return out
	}
	return picked
}

// selected matches the column list of a SELECT statement.
var selected = regexp.MustCompile(`(?is)^\s*select\s+(?:distinct\s+)?(?:top\s*\(?\s*\d+\s*\)?\s+)?(.+?)\s+from\s`)

// ident matches a plain, possibly qualified and quoted, column reference.
var ident = regexp.MustCompile(`^[\w"\x60\[\].]+$`)

// scalarColumn names the single column of a Count, Pluck or scalar scan:
// the expression the SQL selects when it is one, else what the clauses say.
func scalarColumn(st *gorm.Statement) string {
	if m := selected.FindStringSubmatch(st.SQL.String()); m != nil && !strings.Contains(m[1], ",") {
		col := strings.TrimSpace(m[1])
		if ident.MatchString(col) { // "items"."name" names the column name
			col = col[strings.LastIndexByte(col, '.')+1:]
		}
		return strings.Trim(col, "`\"[]")
	}
	if c, ok := st.Clauses["SELECT"]; ok {
		if sel, ok := c.Expression.(clause.Select); ok {
			if len(sel.Columns) == 1 && sel.Columns[0].Name != "" {
				return sel.Columns[0].Name
			}
			if e, ok := sel.Expression.(clause.Expr); ok && e.SQL != "" {
				return e.SQL
			}
		}
	}
	if len(st.Selects) == 1 {
		return st.Selects[0]
	}
	return "value"
}

func deref(v reflect.Value) reflect.Value {
	for v.IsValid() && (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) {
		if v.IsNil() {
			return reflect.Value{}
		}
		v = v.Elem()
	}
	return v
}

func value(v reflect.Value) any {
	if !v.IsValid() || !v.CanInterface() {
		return nil
	}
	return v.Interface()
}
