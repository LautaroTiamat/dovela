package gormdovela_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/page"
)

type pageItem struct {
	ID   int64
	Name string
	Kind string
}

func TestFindPage(t *testing.T) {
	db, err := gormdovela.Open(context.Background(), sqlite.Open(filepath.Join(t.TempDir(), "p.db")), gormdovela.Settings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gormdovela.Close(db)
	if err := db.AutoMigrate(&pageItem{}); err != nil {
		t.Fatal(err)
	}
	for i := range 25 {
		kind := "a"
		if i%5 == 0 {
			kind = "b"
		}
		db.Create(&pageItem{Name: string(rune('z' - i)), Kind: kind})
	}
	byName := func(q *gorm.DB) *gorm.DB { return q.Order("name").Order("id") }
	q := db.Model(&pageItem{}).Where("kind = ?", "a")

	var rows []pageItem
	total, err := gormdovela.FindPage(q, page.Request{Number: 2, Size: 8}, &rows, byName)
	if err != nil || total != 20 || len(rows) != 8 {
		t.Fatalf("page 2: total %d, %d rows, %v", total, len(rows), err)
	}
	for i := 1; i < len(rows); i++ {
		if rows[i-1].Name >= rows[i].Name || rows[i].Kind != "a" {
			t.Errorf("rows out of order or unfiltered: %+v", rows)
		}
	}
	var last []pageItem
	if total, err := gormdovela.FindPage(q, page.Request{Number: 3, Size: 8}, &last, byName); err != nil || total != 20 || len(last) != 4 {
		t.Errorf("last page: total %d, %d rows, %v", total, len(last), err)
	}
	var none []pageItem
	if total, err := gormdovela.FindPage(db.Model(&pageItem{}).Where("kind = ?", "c"), page.Request{Number: 1, Size: 8}, &none); err != nil || total != 0 || none != nil {
		t.Errorf("no match: total %d, %v, %v", total, none, err)
	}
	// Past the end: no query skips every row to find nothing.
	queries := 0
	if err := db.Callback().Query().After("*").Register("test:count", func(*gorm.DB) { queries++ }); err != nil {
		t.Fatal(err)
	}
	past := []pageItem{{ID: 1}}
	if total, err := gormdovela.FindPage(q, page.Request{Number: 1000, Size: 8}, &past, byName); err != nil || total != 20 || past == nil || len(past) != 0 || queries != 1 {
		t.Errorf("past the end: total %d, %v, %d queries, %v", total, past, queries, err)
	}
	var stmts []string
	dry := db.Session(&gorm.Session{DryRun: true})
	dry.Callback().Query().After("*").Register("test:capture", func(tx *gorm.DB) { stmts = append(stmts, tx.Statement.SQL.String()) })
	var dryRows []pageItem
	if _, err := gormdovela.FindPage(dry.Model(&pageItem{}).Where("kind = ?", "a"), page.Request{Number: 1, Size: 5}, &dryRows, byName); err != nil || len(stmts) != 2 {
		t.Errorf("a dry run builds both statements: %v %q", err, stmts)
	}
}
