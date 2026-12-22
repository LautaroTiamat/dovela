package page

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"reflect"

	"github.com/LautaroTiamat/dovela/fault"
)

// After is the page a client asks for in cursor (keyset) pagination: the items
// that follow a cursor. Unlike Request, a page costs the same however deep it
// is, and rows added or removed between requests do not shift the pages. It
// has no page numbers and no total.
type After struct {
	// Cursor is the Next cursor of the previous page; empty for the first page.
	Cursor string
	// Size is the number of items per page.
	Size int
}

// Normalize applies the defaults and the limit: a size below 1 becomes
// defaultSize and a size above maxSize becomes maxSize (no limit when maxSize
// is 0 or less).
func (a After) Normalize(defaultSize, maxSize int) After {
	if a.Size < 1 {
		a.Size = defaultSize
	}
	if maxSize > 0 && a.Size > maxSize {
		a.Size = maxSize
	}
	return a
}

// Window is a page of cursor pagination.
type Window[T any] struct {
	// Items are the items of the page.
	Items []T
	// Next is the cursor of the following page; empty when this page is the
	// last one.
	Next string
}

// ErrInvalidCursor is returned for a cursor that cannot be read: malformed,
// longer than 8 KiB, made for another order, or holding values of other
// types. Clients get 400 with the code invalid_cursor.
var ErrInvalidCursor = fault.Invalid("invalid_cursor", "The pagination cursor is not valid. Start again from the first page.")

// maxCursor bounds the cursors DecodeCursor reads, so a client cannot make
// the server decode a large document, and the ones EncodeCursor makes.
const maxCursor = 8 << 10

// EncodeCursor returns the cursor of the page that follows a row: the values of
// the row's sort keys, in the order of the sort. order names the sort, for
// example "price,-id"; DecodeCursor rejects a cursor made for another order, so
// a client that changes the sort starts again instead of skipping rows.
//
// The values are encoded as JSON, so their types must survive a round trip
// (numbers, strings, time.Time…). A cursor is base64 text that clients can read
// and forge: sort only by columns that clients may see, and never by a secret.
// It fails when the cursor would be longer than 8 KiB, which DecodeCursor
// refuses: sort by a shorter column.
func EncodeCursor(order string, values ...any) (string, error) {
	parts := make([]any, 0, len(values)+1)
	parts = append(parts, orderTag(order))
	for i, v := range values {
		if v == nil {
			return "", fmt.Errorf("page: sort key %d is null: the keys of a cursor must not be nullable", i)
		}
		parts = append(parts, v)
	}
	b, err := json.Marshal(parts)
	if err != nil {
		return "", fmt.Errorf("page: encoding a cursor: %w", err)
	}
	if n := base64.RawURLEncoding.EncodedLen(len(b)); n > maxCursor {
		return "", fmt.Errorf("page: the cursor would take %d bytes, more than the %d that fit in a URL: sort by a shorter column", n, maxCursor)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// DecodeCursor reads a cursor made by EncodeCursor for the same order into dst:
// pointers to the sort keys' types, in the order of the sort. It returns
// ErrInvalidCursor when the cursor cannot be read.
func DecodeCursor(cursor, order string, dst ...any) error {
	for i, d := range dst {
		if rv := reflect.ValueOf(d); rv.Kind() != reflect.Pointer || rv.IsNil() {
			return fmt.Errorf("page: DecodeCursor needs non-nil pointers; argument %d is %T", i, d)
		}
	}
	if len(cursor) > maxCursor {
		return ErrInvalidCursor
	}
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return ErrInvalidCursor
	}
	var parts []json.RawMessage
	if err := json.Unmarshal(b, &parts); err != nil || len(parts) != len(dst)+1 {
		return ErrInvalidCursor
	}
	var tag string
	if err := json.Unmarshal(parts[0], &tag); err != nil || tag != orderTag(order) {
		return ErrInvalidCursor
	}
	for i, d := range dst {
		if string(parts[i+1]) == "null" {
			return ErrInvalidCursor
		}
		if err := json.Unmarshal(parts[i+1], d); err != nil {
			var bad *json.InvalidUnmarshalError
			if errors.As(err, &bad) {
				return fmt.Errorf("page: %w", err)
			}
			return ErrInvalidCursor
		}
	}
	return nil
}

// orderTag identifies an order in a cursor without spelling out its columns.
func orderTag(order string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(order)) // a hash.Hash never fails
	return fmt.Sprintf("%08x", h.Sum32())
}
