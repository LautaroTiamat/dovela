package gormdovela

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/LautaroTiamat/dovela/page"
)

// FindPage loads one page of the rows that q matches into dest, and returns
// how many rows match in all. It counts first and skips the second query when
// nothing matches or the page is past the end. scopes apply to the page query only: joins, preloads and
// the order, which the count does not need.
//
//	q := filter(gormdovela.Conn(ctx, r.db), f) // Model and Where
//	total, err := gormdovela.FindPage(q, f.Page, &rows, func(q *gorm.DB) *gorm.DB {
//		return q.Joins("Author").Order("title").Order("id") // a unique column last: a stable order
//	})
//
// Order by a unique column last, or rows can repeat or go missing between pages.
// In a dry run (DryRun) both statements are built. A deep page makes the
// database skip every row before it: see FindPageByKeys and FindAfter.
func FindPage(q *gorm.DB, p page.Request, dest any, scopes ...func(*gorm.DB) *gorm.DB) (total int64, err error) {
	if err := q.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		return 0, err
	}
	if total == 0 && !q.DryRun {
		return 0, nil
	}
	if !q.DryRun && int64(p.Offset()) >= total {
		// Past the end: skipping every row to find nothing is the most
		// expensive page there is, and any client can ask for it.
		if rows := reflect.ValueOf(dest); rows.Kind() == reflect.Pointer && !rows.IsNil() && rows.Elem().Kind() == reflect.Slice {
			rows.Elem().Set(reflect.MakeSlice(rows.Elem().Type(), 0, 0))
		}
		return total, nil
	}
	err = q.Session(&gorm.Session{}).Scopes(scopes...).Limit(p.Size).Offset(p.Offset()).Find(dest).Error
	return total, err
}

// FindPageByKeys loads page p of the rows that q matches, sorted by keys, into
// dest. It returns how many rows match in all, and the cursor with which
// FindAfter continues after the page: "" when the page is the last one.
//
//	q := filter(gormdovela.Conn(ctx, r.db), f) // Model and Where
//	total, next, err := gormdovela.FindPageByKeys(q, f.Page, &rows, []gormdovela.Key{
//		{Column: "price", Desc: true}, {Column: "id"}, // a unique column last
//	}, withAuthor)
//
// One query reads only the key columns of the row before the page; with an
// index on the keys that covers the conditions of q, it never touches the
// table. A second query loads the page after that row, like FindAfter. The
// rows are the same as FindPage's sorted by the keys.
//
// A page with fewer rows after it than before it is read from the end: the key
// query runs in the reverse order and skips the rows after the page, and the
// page query loads the page backwards, which is then reversed. The page in the
// middle is the most expensive one, and the last page costs about the same as
// the first.
//
// It still skips rows, so a deep page costs more than the first. What reading
// only the keys saves depends on the database: where OFFSET reads the skipped
// rows in full, as MySQL does, a lot (skipping 100,000 of 150,000 rows: 127 ms
// with FindPage, 9 ms here); where the database already skips over an index
// that covers the order, as PostgreSQL and SQL Server do, little or nothing.
// Only FindAfter makes a deep page cost the same as the first.
//
// The keys follow the rules of FindAfter: the last one unique, none nullable.
// The conditions of q must not depend on the joins of scopes, which apply to
// the page query only (the count and the key query run on q alone). A page
// past the end is empty. In a dry run (DryRun) the statements are built.
func FindPageByKeys(q *gorm.DB, p page.Request, dest any, keys []Key, scopes ...func(*gorm.DB) *gorm.DB) (total int64, next string, err error) {
	if p.Size < 1 || p.Number < 1 {
		return 0, "", errors.New("gormdovela: FindPageByKeys needs a page number and size; call page.Request.Normalize")
	}
	rows := reflect.ValueOf(dest)
	if rows.Kind() != reflect.Pointer || rows.IsNil() || rows.Elem().Kind() != reflect.Slice {
		return 0, "", fmt.Errorf("gormdovela: FindPageByKeys needs a pointer to a slice, not %T", dest)
	}
	ks, err := newKeyset(q, dest, keys)
	if err != nil {
		return 0, "", fmt.Errorf("gormdovela: FindPageByKeys: %w", err)
	}
	if err := q.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		return 0, "", err
	}
	list := rows.Elem()
	if !q.DryRun && int64(p.Offset()) >= total {
		list.Set(list.Slice(0, 0))
		return total, "", nil
	}
	// Rows after the page, as of the count: fewer than before it, and the page
	// is read from the end. A short last page leaves a negative number.
	if rest := total - int64(p.Offset()+p.Size); !q.DryRun && p.Offset() > 0 && rest < int64(p.Offset()) {
		next, err = ks.pageFromEnd(q, dest, p.Size, rest, scopes)
		if err != nil {
			return 0, "", err
		}
		return total, next, nil
	}
	tx := q.Session(&gorm.Session{}).Scopes(scopes...)
	if p.Offset() > 0 {
		values, found, err := ks.rowAt(q, dest, p.Offset()-1)
		if err != nil {
			return 0, "", err
		}
		if !found && !q.DryRun { // the rows changed since the count
			list.Set(list.Slice(0, 0))
			return total, "", nil
		}
		tx = ks.seek(tx, values)
	}
	for i, k := range keys {
		tx = tx.Order(clause.OrderByColumn{Column: ks.column(i), Desc: k.Desc})
	}
	if err := tx.Limit(p.Size + 1).Find(dest).Error; err != nil {
		return 0, "", err
	}
	if list.Len() <= p.Size {
		return total, "", nil
	}
	list.Set(list.Slice(0, p.Size))
	next, err = ks.cursor(q, list.Index(p.Size-1))
	if err != nil {
		return 0, "", fmt.Errorf("gormdovela: FindPageByKeys: %w", err)
	}
	return total, next, nil
}

// pageFromEnd loads into dest the size rows that leave rest rows of q after
// them, sorted by the keys, reading them in the reverse order; rest <= 0 is the
// last page, which holds size+rest rows. It returns the cursor after the page,
// or "" when it is the last one.
func (ks *keyset) pageFromEnd(q *gorm.DB, dest any, size int, rest int64, scopes []func(*gorm.DB) *gorm.DB) (string, error) {
	rev := ks.reversed()
	list := reflect.ValueOf(dest).Elem()
	tx := q.Session(&gorm.Session{}).Scopes(scopes...)
	limit := size
	if rest > 0 {
		values, found, err := rev.rowAt(q, dest, int(rest-1))
		if err != nil {
			return "", err
		}
		if !found { // the rows changed since the count
			list.Set(list.Slice(0, 0))
			return "", nil
		}
		tx = rev.seek(tx, values)
	} else {
		limit = size + int(rest)
	}
	for i, k := range rev.keys {
		tx = tx.Order(clause.OrderByColumn{Column: rev.column(i), Desc: k.Desc})
	}
	if err := tx.Limit(limit).Find(dest).Error; err != nil {
		return "", err
	}
	n := list.Len()
	swap := reflect.Swapper(list.Interface())
	for i, j := 0, n-1; i < j; i, j = i+1, j-1 {
		swap(i, j)
	}
	if rest <= 0 || n == 0 {
		return "", nil
	}
	next, err := ks.cursor(q, list.Index(n-1))
	if err != nil {
		return "", fmt.Errorf("gormdovela: FindPageByKeys: %w", err)
	}
	return next, nil
}

// reversed is the same keyset sorted the other way.
func (ks *keyset) reversed() *keyset {
	keys := make([]Key, len(ks.keys))
	for i, k := range ks.keys {
		k.Desc = !k.Desc
		keys[i] = k
	}
	return &keyset{keys: keys, fields: ks.fields, order: ks.order}
}

// rowAt reads the key values of the row at offset n of q sorted by the keys:
// only the key columns, so an index on them that covers q's conditions
// answers it alone. found is false when q has n rows or fewer.
func (ks *keyset) rowAt(q *gorm.DB, dest any, n int) (values []any, found bool, err error) {
	elem := reflect.TypeOf(dest).Elem().Elem() // dest is *[]T or *[]*T
	if elem.Kind() == reflect.Pointer {
		elem = elem.Elem()
	}
	row := reflect.New(elem)
	marks := make([]string, len(ks.keys))
	cols := make([]any, len(ks.keys))
	for i := range ks.keys {
		marks[i], cols[i] = "?", ks.column(i)
	}
	tx := q.Session(&gorm.Session{}).Select(strings.Join(marks, ", "), cols...)
	for i, k := range ks.keys {
		tx = tx.Order(clause.OrderByColumn{Column: ks.column(i), Desc: k.Desc})
	}
	res := tx.Offset(n).Limit(1).Find(row.Interface())
	if res.Error != nil {
		return nil, false, res.Error
	}
	values = make([]any, len(ks.fields))
	ctx := q.Statement.Context
	if ctx == nil {
		ctx = context.Background()
	}
	for i, f := range ks.fields {
		values[i], _ = f.ValueOf(ctx, row.Elem())
	}
	return values, res.RowsAffected > 0, nil
}
