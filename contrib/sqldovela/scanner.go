//go:build go1.27

package sqldovela

import (
	"database/sql/driver"
	"io"
	"reflect"
)

// Since Go 1.27, database/sql lets a driver scan each column into the
// caller's variable (driver.RowsColumnScanner) and then never calls Next.
// Rows of such a driver are wrapped by scannerRows, which counts and samples
// rows through NextRow and ScanColumn.
func init() {
	wrapScanner = func(r *rows) driver.Rows {
		if s, ok := r.base.(driver.RowsColumnScanner); ok {
			return &scannerRows{rows: r, scanner: s}
		}
		return nil
	}
}

type scannerRows struct {
	*rows
	scanner driver.RowsColumnScanner
	current []any // the sampled row being scanned
}

func (r *scannerRows) NextRow() error {
	err := r.scanner.NextRow()
	r.current = nil
	if err == nil {
		r.n++
		if r.keep {
			if len(r.values) < sampleRows {
				r.current = make([]any, len(r.columns))
				r.values = append(r.values, r.current)
			} else {
				r.more = true
			}
		}
		return nil
	}
	if err == io.EOF {
		return err
	}
	r.err = err
	return r.st.translate(err)
}

func (r *scannerRows) ScanColumn(ctx driver.ScanContext, index int, dest any) error {
	if err := r.scanner.ScanColumn(ctx, index, dest); err != nil {
		return err // a conversion error, reported by database/sql with the column
	}
	if r.current != nil && index >= 0 && index < len(r.current) {
		if v := reflect.ValueOf(dest); v.Kind() == reflect.Pointer && !v.IsNil() {
			r.current[index] = copyValue(v.Elem().Interface())
		}
	}
	return nil
}
