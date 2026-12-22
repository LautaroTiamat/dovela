//go:build go1.27

package sqldovela

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"testing"

	"github.com/LautaroTiamat/dovela/trace"
)

// scanConn returns rows that scan their columns themselves.
type scanConn struct{ newConn }

func (c *scanConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &scanRows{oldRows: oldRows{f: c.f}}, nil
}

type scanRows struct {
	oldRows
	row []driver.Value
}

func (r *scanRows) Next([]driver.Value) error { panic("database/sql must not call Next") }

func (r *scanRows) NextRow() error {
	if r.i >= len(r.f.data) {
		return io.EOF
	}
	if r.i > 0 && r.f.nextErr != nil {
		return r.f.nextErr
	}
	r.row = r.f.data[r.i]
	r.i++
	return nil
}

func (r *scanRows) ScanColumn(_ driver.ScanContext, i int, dest any) error {
	switch d := dest.(type) {
	case *string:
		s, ok := r.row[i].(string)
		if !ok {
			return errors.New("not a string")
		}
		*d = s
	case *[]byte:
		b, _ := r.row[i].([]byte)
		*d = b
	case *any:
		*d = r.row[i]
	}
	return nil
}

func TestRowsColumnScanner(t *testing.T) {
	f := &fake{valid: true}
	for i := range 502 {
		f.data = append(f.data, []driver.Value{"name", []byte{byte(i)}})
	}
	db, _ := openFake(t, f, func(f *fake) driver.Conn { return &scanConn{newConn{oldConn{f: f}}} }, Source{})
	rec := trace.NewRecorder()
	rows, err := db.QueryContext(trace.WithRecorder(context.Background(), rec), "SELECT name, blob FROM t")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for rows.Next() {
		var name string
		var blob []byte
		if err := rows.Scan(&name, &blob); err != nil {
			t.Fatal(err)
		}
		n++
	}
	_ = rows.Close()
	q := rec.Queries()[0]
	if n != 502 || q.Rows != 502 || q.Result == nil || !q.Result.Truncated || *q.Result.Rows[1][0] != "name" {
		t.Fatalf("n %d, query %+v", n, q)
	}

	// Errors of NextRow are translated; conversion errors are not.
	f.data = [][]driver.Value{{"a", nil}, {"b", nil}}
	f.nextErr = driver.ErrBadConn
	rows, _ = db.QueryContext(context.Background(), "SELECT name, blob FROM t")
	for rows.Next() {
	}
	if !errors.Is(rows.Err(), ErrUnavailable) {
		t.Errorf("next row: %v", rows.Err())
	}
	_ = rows.Close()
	f.nextErr = nil
	f.data = [][]driver.Value{{1, nil}}
	var name string
	if err := db.QueryRow("SELECT name FROM t").Scan(&name, new(any)); err == nil || errors.Is(err, ErrUnavailable) {
		t.Errorf("scan: %v", err)
	}
	if err := db.QueryRow("SELECT name FROM t").Scan(new(any), new(any)); err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("scan: %v", err)
	}
}
