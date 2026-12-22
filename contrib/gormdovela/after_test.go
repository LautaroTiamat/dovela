package gormdovela_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/aftertest"
	"github.com/LautaroTiamat/dovela/page"
)

func openAfterDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gormdovela.Open(context.Background(), sqlite.Open(filepath.Join(t.TempDir(), "a.db")), gormdovela.Settings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { gormdovela.Close(db) })
	aftertest.Seed(t, db)
	return db
}

func TestFindAfterWalksEveryRow(t *testing.T) {
	db := openAfterDB(t)
	for _, keys := range aftertest.Orders {
		for _, size := range []int{1, 7, 45, 100} { // 45 rows of kind a: one exact page
			aftertest.Walk(t, db, keys, size)
		}
	}
}

// The conditions of a query with Or hold together: the cursor applies to all.
func TestKeysetWithOr(t *testing.T) {
	db := openAfterDB(t)
	q := func() *gorm.DB { return db.Model(&aftertest.Item{}).Where("kind = ?", "a").Or("kind = ?", "b") }
	var want, got []int64
	if err := q().Order("id").Pluck("id", &want).Error; err != nil || len(want) < 30 {
		t.Fatalf("%d rows: %v", len(want), err)
	}
	keys := []gormdovela.Key{{Column: "id"}}
	same := q() // a query used for every page must not change
	for cursor := ""; len(got) <= len(want); {
		var rows []aftertest.Item
		next, err := gormdovela.FindAfter(same.Session(&gorm.Session{}), page.After{Cursor: cursor, Size: 7}, &rows, keys)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			got = append(got, r.ID)
		}
		if cursor = next; next == "" {
			break
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("FindAfter read %v, want %v", got, want)
	}
	got = nil
	for n := 1; n <= (len(want)+6)/7; n++ {
		var rows []aftertest.Item
		if _, _, err := gormdovela.FindPageByKeys(q(), page.Request{Number: n, Size: 7}, &rows, keys); err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			got = append(got, r.ID)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("FindPageByKeys read %v, want %v", got, want)
	}
}

func TestFindPageByKeysMatchesOffset(t *testing.T) {
	db := openAfterDB(t)
	for _, keys := range aftertest.Orders {
		for _, size := range []int{1, 7, 45} {
			aftertest.Pages(t, db, keys, size)
		}
	}
}

// A deep page reads only the key columns of the row before it, then seeks.
func TestFindPageByKeysStatements(t *testing.T) {
	db := openAfterDB(t)
	var sqls []string
	dry := db.Session(&gorm.Session{DryRun: true})
	if err := dry.Callback().Query().After("gorm:query").Register("test:sql", func(tx *gorm.DB) {
		sqls = append(sqls, tx.Statement.SQL.String())
	}); err != nil {
		t.Fatal(err)
	}
	var rows []aftertest.Item
	keys := []gormdovela.Key{{Column: "price", Desc: true}, {Column: "id"}}
	if _, _, err := gormdovela.FindPageByKeys(dry.Model(&aftertest.Item{}).Where("kind = ?", "a"), page.Request{Number: 4, Size: 10}, &rows, keys); err != nil {
		t.Fatal(err)
	}
	if len(sqls) != 3 {
		t.Fatalf("%d statements: %q", len(sqls), sqls)
	}
	anchor, pageSQL := sqls[1], sqls[2]
	if !strings.HasPrefix(anchor, "SELECT `after_items`.`price`, `after_items`.`id` FROM") || !strings.Contains(anchor, "LIMIT 1 OFFSET 29") {
		t.Errorf("key query: %s", anchor)
	}
	if strings.Contains(pageSQL, "OFFSET") || !strings.Contains(pageSQL, "`after_items`.`price` < ?") || !strings.Contains(pageSQL, "LIMIT 11") {
		t.Errorf("page query: %s", pageSQL)
	}
	if _, _, err := gormdovela.FindPageByKeys(db.Model(&aftertest.Item{}), page.Request{}, &rows, keys); err == nil {
		t.Error("a page that was not normalized was accepted")
	}
}

// A page with fewer rows after it than before it is read from the end; the
// last page skips nothing.
func TestFindPageByKeysFromTheEnd(t *testing.T) {
	db := openAfterDB(t) // 44 rows of kind a
	var sqls []string
	if err := db.Callback().Query().After("gorm:query").Register("test:sql", func(tx *gorm.DB) {
		sqls = append(sqls, tx.Statement.SQL.String())
	}); err != nil {
		t.Fatal(err)
	}
	keys := []gormdovela.Key{{Column: "price", Desc: true}, {Column: "id"}}
	q := func() *gorm.DB { return db.Model(&aftertest.Item{}).Where("kind = ?", "a") }

	var rows []aftertest.Item
	total, next, err := gormdovela.FindPageByKeys(q(), page.Request{Number: 4, Size: 10}, &rows, keys)
	if err != nil || total != 44 || len(rows) != 10 || next == "" {
		t.Fatalf("page 4: total %d, %d rows, next %q, err %v", total, len(rows), next, err)
	}
	if len(sqls) != 3 {
		t.Fatalf("%d statements: %q", len(sqls), sqls)
	}
	anchor, pageSQL := sqls[1], sqls[2]
	if !strings.Contains(anchor, "ORDER BY `after_items`.`price`,`after_items`.`id` DESC LIMIT 1 OFFSET 3") {
		t.Errorf("key query: %s", anchor)
	}
	if strings.Contains(pageSQL, "OFFSET") || !strings.Contains(pageSQL, "`after_items`.`price` > ?") || !strings.Contains(pageSQL, "LIMIT 10") {
		t.Errorf("page query: %s", pageSQL)
	}

	sqls = nil
	total, next, err = gormdovela.FindPageByKeys(q(), page.Request{Number: 5, Size: 10}, &rows, keys)
	if err != nil || total != 44 || len(rows) != 4 || next != "" {
		t.Fatalf("page 5: total %d, %d rows, next %q, err %v", total, len(rows), next, err)
	}
	if len(sqls) != 2 || strings.Contains(sqls[1], "OFFSET") || !strings.Contains(sqls[1], "LIMIT 4") {
		t.Errorf("last page: %q", sqls)
	}
}

func TestFindAfterPointersAndEmpty(t *testing.T) {
	db := openAfterDB(t)
	var rows []*aftertest.Item
	next, err := gormdovela.FindAfter(db.Model(&aftertest.Item{}), page.After{Size: 3}, &rows, []gormdovela.Key{{Column: "id"}})
	if err != nil || len(rows) != 3 || next == "" {
		t.Fatalf("pointers: %d rows, next %q, %v", len(rows), next, err)
	}
	var more []*aftertest.Item
	if _, err := gormdovela.FindAfter(db.Model(&aftertest.Item{}), page.After{Cursor: next, Size: 3}, &more, []gormdovela.Key{{Column: "id"}}); err != nil || len(more) != 3 || more[0].ID != rows[2].ID+1 {
		t.Fatalf("second page: %+v, %v", more, err)
	}
	var none []aftertest.Item
	next, err = gormdovela.FindAfter(db.Model(&aftertest.Item{}).Where("kind = ?", "c"), page.After{Size: 3}, &none, []gormdovela.Key{{Column: "id"}})
	if err != nil || len(none) != 0 || next != "" {
		t.Errorf("no match: %v, next %q, %v", none, next, err)
	}
}

func TestFindAfterRejects(t *testing.T) {
	db := openAfterDB(t)
	byID := []gormdovela.Key{{Column: "id"}}
	var rows []aftertest.Item
	next, err := gormdovela.FindAfter(db.Model(&aftertest.Item{}), page.After{Size: 2}, &rows, byID)
	if err != nil || next == "" {
		t.Fatal(next, err)
	}

	var queries int
	counted := db.Session(&gorm.Session{})
	if err := counted.Callback().Query().Before("gorm:query").Register("test:count", func(*gorm.DB) { queries++ }); err != nil {
		t.Fatal(err)
	}
	for name, cursor := range map[string]string{"forged": "AAAA", "not base64": "%%"} {
		if _, err := gormdovela.FindAfter(counted.Model(&aftertest.Item{}), page.After{Cursor: cursor, Size: 2}, &rows, byID); !errors.Is(err, page.ErrInvalidCursor) {
			t.Errorf("%s: %v, want ErrInvalidCursor", name, err)
		}
	}
	if _, err := gormdovela.FindAfter(counted.Model(&aftertest.Item{}), page.After{Cursor: next, Size: 2}, &rows, []gormdovela.Key{{Column: "id", Desc: true}}); !errors.Is(err, page.ErrInvalidCursor) {
		t.Errorf("a cursor of another order: %v", err)
	}
	if _, err := gormdovela.FindAfter(counted.Model(&aftertest.Item{}), page.After{Cursor: next, Size: 2}, &rows, []gormdovela.Key{{Column: "price"}, {Column: "id"}}); !errors.Is(err, page.ErrInvalidCursor) {
		t.Errorf("a cursor of other keys: %v", err)
	}
	if queries != 0 {
		t.Errorf("a bad cursor ran %d queries", queries)
	}

	misuse := map[string]func() error{
		"no keys": func() error { _, err := gormdovela.FindAfter(db, page.After{Size: 2}, &rows, nil); return err },
		"no size": func() error { _, err := gormdovela.FindAfter(db, page.After{}, &rows, byID); return err },
		"not a slice": func() error {
			_, err := gormdovela.FindAfter(db, page.After{Size: 2}, &aftertest.Item{}, byID)
			return err
		},
		"not a pointer": func() error { _, err := gormdovela.FindAfter(db, page.After{Size: 2}, rows, byID); return err },
		"unknown column": func() error {
			_, err := gormdovela.FindAfter(db, page.After{Size: 2}, &rows, []gormdovela.Key{{Column: "nope"}})
			return err
		},
		"a NULL key": func() error {
			_, err := gormdovela.FindAfter(db.Model(&aftertest.Item{}), page.After{Size: 2}, &rows, []gormdovela.Key{{Column: "note"}, {Column: "id"}})
			return err
		},
	}
	for name, f := range misuse {
		if err := f(); err == nil || errors.Is(err, page.ErrInvalidCursor) {
			t.Errorf("%s: %v, want a programming error", name, err)
		}
	}
}

func TestFindAfterSQL(t *testing.T) {
	db := openAfterDB(t)
	var rows []aftertest.Item
	keys := []gormdovela.Key{{Column: "price", Desc: true}, {Column: "id"}}
	next, err := gormdovela.FindAfter(db.Model(&aftertest.Item{}), page.After{Size: 2}, &rows, keys)
	if err != nil {
		t.Fatal(err)
	}
	dry := db.Session(&gorm.Session{DryRun: true})
	var stmt string
	if err := dry.Callback().Query().After("*").Register("test:sql", func(tx *gorm.DB) { stmt = tx.Statement.SQL.String() }); err != nil {
		t.Fatal(err)
	}
	var none []aftertest.Item
	n, err := gormdovela.FindAfter(dry.Model(&aftertest.Item{}).Where("kind = ?", "a"), page.After{Cursor: next, Size: 2}, &none, keys)
	if err != nil || n != "" {
		t.Fatalf("dry run: %q %v", n, err)
	}
	for _, want := range []string{
		"WHERE kind = ? AND (`after_items`.`price` <= ? AND ((`after_items`.`price` < ?) OR (`after_items`.`price` = ? AND `after_items`.`id` > ?)))",
		"ORDER BY `after_items`.`price` DESC,`after_items`.`id`",
		"LIMIT 3",
	} {
		if !strings.Contains(stmt, want) {
			t.Errorf("statement lacks %s:\n%s", want, stmt)
		}
	}
}

// CursorAfter continues a numbered page: FindAfter from the cursor of its last
// row gives the next numbered page.
func TestCursorAfterHandsOver(t *testing.T) {
	db := openAfterDB(t)
	keys := []gormdovela.Key{{Column: "price", Desc: true}, {Column: "id", Desc: true}}
	sorted := func(q *gorm.DB) *gorm.DB { return q.Order("price DESC").Order("id DESC") }
	q := func() *gorm.DB { return db.Model(&aftertest.Item{}).Where("kind = ?", "a") }
	var first, second []aftertest.Item
	if _, err := gormdovela.FindPage(q(), page.Request{Number: 1, Size: 10}, &first, sorted); err != nil {
		t.Fatal(err)
	}
	if _, err := gormdovela.FindPage(q(), page.Request{Number: 2, Size: 10}, &second, sorted); err != nil {
		t.Fatal(err)
	}
	for _, row := range []any{first[9], &first[9]} {
		next, err := gormdovela.CursorAfter(q(), row, keys)
		if err != nil {
			t.Fatal(err)
		}
		var after []aftertest.Item
		if _, err := gormdovela.FindAfter(q(), page.After{Cursor: next, Size: 10}, &after, keys); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ids(after), ids(second)) {
			t.Errorf("%T: after page 1 come %v, want page 2 %v", row, ids(after), ids(second))
		}
	}
	for name, row := range map[string]any{"not a struct": 3, "a NULL key": aftertest.Item{ID: 1}} {
		keys := keys
		if name == "a NULL key" {
			keys = []gormdovela.Key{{Column: "note"}, {Column: "id"}}
		}
		if _, err := gormdovela.CursorAfter(db, row, keys); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := gormdovela.CursorAfter(db, first[0], nil); err == nil {
		t.Error("no keys: no error")
	}
}

func ids(rows []aftertest.Item) []int64 {
	out := make([]int64, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out
}
