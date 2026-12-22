package gormdovela

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"

	"github.com/LautaroTiamat/dovela/page"
)

// Key is a column of the order of FindAfter.
type Key struct {
	// Column is the column, of the table of the query's model. A field name
	// is accepted too.
	Column string
	// Desc sorts the column in descending order.
	Desc bool
}

// FindAfter loads into dest the page of the rows that q matches that follows
// p.Cursor, sorted by keys, and returns the cursor of the next page: "" when
// this page is the last one. This is cursor (keyset) pagination: with an index
// on the keys, every page costs the same however deep it is.
//
//	q := filter(gormdovela.Conn(ctx, r.db), f) // Model and Where
//	next, err := gormdovela.FindAfter(q, f.After, &rows, []gormdovela.Key{
//		{Column: "price", Desc: true}, {Column: "id"}, // a unique column last
//	})
//
// The keys must identify a row: the last one unique (usually the primary key),
// and none of them nullable. dest is a pointer to a slice of the model, or of
// pointers to it, whose fields hold the key columns. FindAfter sets the order
// and the limit itself: scopes may add joins and preloads, not an order.
//
// A cursor that cannot be read, or that was made for other keys, returns
// page.ErrInvalidCursor (400 invalid_cursor) without querying. The cursor holds
// the key values of the last row: sort only by columns that clients may see.
func FindAfter(q *gorm.DB, p page.After, dest any, keys []Key, scopes ...func(*gorm.DB) *gorm.DB) (next string, err error) {
	if p.Size < 1 {
		return "", errors.New("gormdovela: FindAfter needs a page size; call page.After.Normalize")
	}
	rows := reflect.ValueOf(dest)
	if rows.Kind() != reflect.Pointer || rows.IsNil() || rows.Elem().Kind() != reflect.Slice {
		return "", fmt.Errorf("gormdovela: FindAfter needs a pointer to a slice, not %T", dest)
	}
	ks, err := newKeyset(q, dest, keys)
	if err != nil {
		return "", fmt.Errorf("gormdovela: FindAfter: %w", err)
	}
	tx := q.Session(&gorm.Session{}).Scopes(scopes...)
	if p.Cursor != "" {
		values := make([]any, len(keys))
		ptrs := make([]any, len(keys))
		for i, f := range ks.fields {
			ptrs[i] = reflect.New(f.FieldType).Interface()
		}
		if err := page.DecodeCursor(p.Cursor, ks.order, ptrs...); err != nil {
			return "", err
		}
		for i, ptr := range ptrs {
			values[i] = reflect.ValueOf(ptr).Elem().Interface()
		}
		tx = ks.seek(tx, values)
	}
	for i, k := range keys {
		tx = tx.Order(clause.OrderByColumn{Column: ks.column(i), Desc: k.Desc})
	}
	if err := tx.Limit(p.Size + 1).Find(dest).Error; err != nil {
		return "", err
	}
	list := rows.Elem()
	if list.Len() <= p.Size {
		return "", nil
	}
	list.Set(list.Slice(0, p.Size))
	next, err = ks.cursor(q, list.Index(p.Size-1))
	if err != nil {
		return "", fmt.Errorf("gormdovela: FindAfter: %w", err)
	}
	return next, nil
}

// CursorAfter returns the cursor with which FindAfter, given the same keys,
// continues after row: a model value, or a pointer to one. It lets a numbered
// page (FindPage) hand over to cursor pagination, so a client can go deeper
// at the cost of a first page. The page must be sorted by the same keys:
//
//	total, err := gormdovela.FindPage(q, p, &rows, sortedByKeys)
//	if len(rows) > 0 && int64(p.Offset()+len(rows)) < total {
//		next, err = gormdovela.CursorAfter(q, rows[len(rows)-1], keys)
//	}
//
// It reads the row only; it does not query the database.
func CursorAfter(q *gorm.DB, row any, keys []Key) (string, error) {
	ks, err := newKeyset(q, row, keys)
	if err != nil {
		return "", fmt.Errorf("gormdovela: CursorAfter: %w", err)
	}
	next, err := ks.cursor(q, reflect.ValueOf(row))
	if err != nil {
		return "", fmt.Errorf("gormdovela: CursorAfter: %w", err)
	}
	return next, nil
}

// keyset is the order of FindAfter, resolved against the model of a query.
type keyset struct {
	keys   []Key
	fields []*schema.Field
	order  string // the order tag of the cursor: "price,-id"
}

// newKeyset resolves keys against the model of value (a model, a slice of it,
// or pointers to either).
func newKeyset(q *gorm.DB, value any, keys []Key) (*keyset, error) {
	if len(keys) == 0 {
		return nil, errors.New("needs at least one key")
	}
	stmt := &gorm.Statement{DB: q}
	if err := stmt.Parse(value); err != nil {
		return nil, err
	}
	ks := &keyset{keys: keys, fields: make([]*schema.Field, len(keys))}
	names := make([]string, len(keys))
	for i, k := range keys {
		f := stmt.Schema.LookUpField(k.Column)
		if f == nil || f.DBName == "" {
			return nil, fmt.Errorf("%s has no column %q", stmt.Schema.Name, k.Column)
		}
		ks.fields[i], names[i] = f, f.DBName
		if k.Desc {
			names[i] = "-" + f.DBName
		}
	}
	ks.order = strings.Join(names, ",")
	return ks, nil
}

// column is the i-th key, qualified with the table of the query.
func (ks *keyset) column(i int) clause.Column {
	return clause.Column{Table: clause.CurrentTable, Name: ks.fields[i].DBName}
}

// cursor encodes the key values of row.
func (ks *keyset) cursor(q *gorm.DB, row reflect.Value) (string, error) {
	row = reflect.Indirect(row)
	if row.Kind() != reflect.Struct {
		return "", fmt.Errorf("a row is a struct, not %s", row.Kind())
	}
	ctx := q.Statement.Context
	if ctx == nil {
		ctx = context.Background()
	}
	values := make([]any, len(ks.fields))
	for i, f := range ks.fields {
		v, _ := f.ValueOf(ctx, row)
		if rv := reflect.ValueOf(v); v == nil || rv.Kind() == reflect.Pointer && rv.IsNil() {
			return "", fmt.Errorf("column %s is NULL in a row; the keys must not be nullable", f.DBName)
		}
		values[i] = v
	}
	return page.EncodeCursor(ks.order, values...)
}

// seek adds the condition of the rows that follow values to tx, a chained
// instance whose statement is its own. The conditions of a query with Or are
// put in parentheses first: GORM writes the new one after them, as in
// a OR b AND cursor, where the cursor would bind to b alone.
func (ks *keyset) seek(tx *gorm.DB, values []any) *gorm.DB {
	if c, ok := tx.Statement.Clauses["WHERE"]; ok {
		if where, ok := c.Expression.(clause.Where); ok && slices.ContainsFunc(where.Exprs, isOr) {
			c.Expression = clause.Where{Exprs: []clause.Expression{clause.And(where.Exprs...)}}
			tx.Statement.Clauses["WHERE"] = c
		}
	}
	return tx.Where(ks.after(values))
}

func isOr(e clause.Expression) bool {
	_, ok := e.(clause.OrConditions)
	return ok
}

// after is the condition of the rows that follow values in the order of the
// keys: k1 >= v1 AND ((k1 > v1) OR (k1 = v1 AND k2 > v2) OR …), with < for
// descending keys. It is spelled out because SQL Server has no row-value
// comparison. The first condition adds nothing to the others, but it is the
// one that databases turn into a seek: without it they read the index from its
// start and drop the rows before the cursor. GORM puts the whole in
// parentheses when it joins it to other conditions.
func (ks *keyset) after(values []any) clause.Expr {
	var sql strings.Builder
	var vars []any
	col := ks.column
	keys := ks.keys
	for i := range keys {
		if i > 0 {
			sql.WriteString(" OR ")
		}
		sql.WriteString("(")
		for j := 0; j < i; j++ {
			sql.WriteString("? = ? AND ")
			vars = append(vars, col(j), values[j])
		}
		op := ">"
		if keys[i].Desc {
			op = "<"
		}
		sql.WriteString("? " + op + " ?)")
		vars = append(vars, col(i), values[i])
	}
	if len(keys) == 1 {
		return clause.Expr{SQL: sql.String(), Vars: vars}
	}
	op := ">="
	if keys[0].Desc {
		op = "<="
	}
	return clause.Expr{SQL: "? " + op + " ? AND (" + sql.String() + ")", Vars: append([]any{col(0), values[0]}, vars...)}
}
