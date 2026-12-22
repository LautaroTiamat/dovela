// Package aftertest holds the checks of gormdovela.FindAfter and
// FindPageByKeys that run on
// every database: the unit tests on SQLite, and the integration tests (build
// tag integration) on PostgreSQL, MySQL and SQL Server. It lives apart from
// the tests of package gormdovela so that the database drivers of the
// integration tests stay out of the modules that use gormdovela.
package aftertest

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/page"
)

// Item is the model of the tests.
type Item struct {
	ID    int64     `gorm:"primaryKey"`
	Price int64     `gorm:"not null"`
	Name  string    `gorm:"size:50;not null"`
	Stamp time.Time `gorm:"not null"`
	Kind  string    `gorm:"size:10;not null"`
	Note  *string   `gorm:"size:10"`
}

// TableName names the table.
func (Item) TableName() string { return "after_items" }

// Seed recreates the table of Item with rows that tie on every key but the ID.
func Seed(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.Migrator().DropTable(&Item{}); err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&Item{}); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	var rows []Item
	for i := range 53 {
		kind := "a"
		if i%6 == 0 {
			kind = "b"
		}
		rows = append(rows, Item{
			Price: int64(i % 5 * 100), Name: fmt.Sprintf("n%02d", i%7),
			Stamp: base.Add(time.Duration(i%4) * time.Hour), Kind: kind,
		})
	}
	if err := db.CreateInBatches(rows, 20).Error; err != nil {
		t.Fatal(err)
	}
}

// Walk reads every page of the rows of kind a, sorted by keys, and checks they
// are the rows of one ordered query, each once.
func Walk(t *testing.T, db *gorm.DB, keys []gormdovela.Key, size int) {
	t.Helper()
	q := func() *gorm.DB { return db.Model(&Item{}).Where("kind = ?", "a") }
	full := q()
	for _, k := range keys {
		dir := ""
		if k.Desc {
			dir = " DESC"
		}
		full = full.Order(k.Column + dir)
	}
	var all []Item
	if err := full.Find(&all).Error; err != nil {
		t.Fatal(err)
	}
	var want, got []int64
	for _, r := range all {
		want = append(want, r.ID)
	}
	cursor, pages := "", 0
	for {
		var rows []Item
		next, err := gormdovela.FindAfter(q(), page.After{Cursor: cursor, Size: size}, &rows, keys)
		if err != nil {
			t.Fatalf("page %d: %v", pages+1, err)
		}
		if len(rows) > size || len(rows) == 0 && len(want) > 0 {
			t.Fatalf("page %d has %d rows", pages+1, len(rows))
		}
		for _, r := range rows {
			got = append(got, r.ID)
		}
		pages++
		if next == "" {
			break
		}
		if pages > len(want) {
			t.Fatal("the pages never end")
		}
		cursor = next
	}
	if !slices.Equal(got, want) {
		t.Errorf("keys %+v: pages give\n %v\nwant\n %v", keys, got, want)
	}
	if wantPages := max(1, (len(want)+size-1)/size); pages != wantPages {
		t.Errorf("keys %+v: %d pages, want %d (no empty page at the end)", keys, pages, wantPages)
	}
}

// Pages reads every numbered page of the rows of kind a with FindPageByKeys,
// and one past the end, and checks each against the same page of one ordered
// query, the total, and that the cursor of each page continues with FindAfter
// on the next one.
func Pages(t *testing.T, db *gorm.DB, keys []gormdovela.Key, size int) {
	t.Helper()
	q := func() *gorm.DB { return db.Model(&Item{}).Where("kind = ?", "a") }
	full := q()
	for _, k := range keys {
		dir := ""
		if k.Desc {
			dir = " DESC"
		}
		full = full.Order(k.Column + dir)
	}
	var all []Item
	if err := full.Find(&all).Error; err != nil {
		t.Fatal(err)
	}
	ids := func(rows []Item) []int64 {
		out := make([]int64, len(rows))
		for i, r := range rows {
			out[i] = r.ID
		}
		return out
	}
	pages := (len(all) + size - 1) / size
	for n := 1; n <= pages+1; n++ {
		var rows []Item
		p := page.Request{Number: n, Size: size}
		total, next, err := gormdovela.FindPageByKeys(q(), p, &rows, keys)
		if err != nil {
			t.Fatalf("keys %+v page %d: %v", keys, n, err)
		}
		lo, hi := min(p.Offset(), len(all)), min(p.Offset()+size, len(all))
		if want := ids(all[lo:hi]); total != int64(len(all)) || !slices.Equal(ids(rows), want) {
			t.Fatalf("keys %+v page %d of %d: total %d rows %v, want %d %v", keys, n, size, total, ids(rows), len(all), want)
		}
		if (next != "") != (hi < len(all)) {
			t.Fatalf("keys %+v page %d: next %q with %d rows after it", keys, n, next, len(all)-hi)
		}
		if next == "" {
			continue
		}
		var after []Item
		if _, err := gormdovela.FindAfter(q(), page.After{Cursor: next, Size: size}, &after, keys); err != nil {
			t.Fatal(err)
		}
		if want := ids(all[hi:min(hi+size, len(all))]); !slices.Equal(ids(after), want) {
			t.Fatalf("keys %+v: after page %d FindAfter gives %v, want %v", keys, n, ids(after), want)
		}
	}
}

// Orders are the orders walked on every database.
var Orders = [][]gormdovela.Key{
	{{Column: "id"}},
	{{Column: "id", Desc: true}},
	{{Column: "price"}, {Column: "id"}},
	{{Column: "price", Desc: true}, {Column: "id"}},
	{{Column: "stamp", Desc: true}, {Column: "name"}, {Column: "id", Desc: true}},
	{{Column: "Price"}, {Column: "Stamp"}, {Column: "ID"}}, // field names
}
