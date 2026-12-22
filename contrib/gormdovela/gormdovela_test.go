package gormdovela_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/trace"
)

type item struct {
	ID   int64
	Name string
}

func open(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "t.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&item{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func count(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	if err := db.Model(&item{}).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func TestWithinTx(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	if gormdovela.InTx(ctx, db) {
		t.Fatal("InTx outside a transaction")
	}
	err := gormdovela.WithinTx(ctx, db, func(ctx context.Context) error {
		if !gormdovela.InTx(ctx, db) {
			t.Error("InTx is false inside WithinTx")
		}
		if err := gormdovela.Conn(ctx, db).Create(&item{Name: "a"}).Error; err != nil {
			return err
		}
		// A nested call joins the outer transaction.
		return gormdovela.NewTxManager(db).WithinTx(ctx, func(ctx context.Context) error {
			return gormdovela.Conn(ctx, db).Create(&item{Name: "b"}).Error
		})
	})
	if err != nil || count(t, db) != 2 {
		t.Fatalf("commit: %v, %d rows", err, count(t, db))
	}
	boom := errors.New("boom")
	err = gormdovela.WithinTx(ctx, db, func(ctx context.Context) error {
		gormdovela.Conn(ctx, db).Create(&item{Name: "c"})
		return gormdovela.WithinTx(ctx, db, func(context.Context) error { return boom })
	})
	if !errors.Is(err, boom) || count(t, db) != 2 {
		t.Errorf("rollback: %v, %d rows", err, count(t, db))
	}
	if gormdovela.WithinTx(ctx, nil, func(context.Context) error { return nil }) == nil {
		t.Error("a nil database was accepted")
	}
}

func TestSimulatorAlwaysRollsBack(t *testing.T) {
	db := open(t)
	ctx, rollback, err := gormdovela.Simulator(db).BeginSimulation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Code under simulation commits its own unit of work: it must join the
	// simulation's transaction instead.
	if err := gormdovela.WithinTx(ctx, db, func(ctx context.Context) error {
		return gormdovela.Conn(ctx, db).Create(&item{Name: "simulated"}).Error
	}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, gormdovela.Conn(ctx, db)); n != 1 {
		t.Errorf("inside the simulation: %d rows", n)
	}
	if err := rollback(); err != nil {
		t.Fatal(err)
	}
	rollback() // idempotent
	if n := count(t, db); n != 0 {
		t.Errorf("the simulation wrote %d rows", n)
	}
}

func TestInstrument(t *testing.T) {
	db := open(t)
	if err := gormdovela.Instrument(db); err != nil {
		t.Fatal(err)
	}
	rec := trace.NewRecorder()
	ctx := trace.WithRecorder(context.Background(), rec)
	ctx, span := trace.Start(ctx, trace.LayerOutbound, "Repo.Save")
	gormdovela.Conn(ctx, db).Create(&item{Name: "a"})
	var it item
	err := gormdovela.Conn(ctx, db).First(&it, 999).Error
	span.End(nil)
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("First: %v", err)
	}
	qs := rec.Queries()
	if len(qs) != 2 {
		t.Fatalf("queries = %+v", qs)
	}
	if qs[0].Operation != "insert" || qs[1].Operation != "select" || qs[0].Tables[0] != "items" {
		t.Errorf("operations %q %q tables %v", qs[0].Operation, qs[1].Operation, qs[0].Tables)
	}
	if qs[1].Error != "" {
		t.Errorf("record-not-found was recorded as a failure: %q", qs[1].Error)
	}
	if qs[0].Span != 1 {
		t.Errorf("query not attached to the span: %d", qs[0].Span)
	}
	// Without a recorder nothing is recorded and nothing breaks.
	if err := gormdovela.Conn(context.Background(), db).Create(&item{Name: "b"}).Error; err != nil {
		t.Error(err)
	}
}

// A subquery is built by running the query callbacks of a dry-run session,
// and so is ToSQL: neither statement is sent, so neither is recorded. A dry
// run the caller asked for is still recorded, without its subquery.
func TestInstrumentSkipsRenderedSQL(t *testing.T) {
	db := open(t)
	if err := gormdovela.Instrument(db); err != nil {
		t.Fatal(err)
	}
	db.Create(&[]item{{Name: "a"}, {Name: "b"}})
	rec := trace.NewRecorder()
	ctx := trace.WithRecorder(context.Background(), rec)
	conn := gormdovela.Conn(ctx, db)

	var items []item
	sub := conn.Model(&item{}).Select("id").Where("name = ?", "a")
	if err := conn.Where("id IN (?)", sub).Find(&items).Error; err != nil || len(items) != 1 {
		t.Fatalf("query with a subquery: %v %+v", err, items)
	}
	qs := rec.Queries()
	if len(qs) != 1 || !strings.Contains(qs[0].SQL, "IN (SELECT") || qs[0].Rows != 1 {
		t.Fatalf("want only the statement that ran: %+v", qs)
	}

	sql := db.ToSQL(func(tx *gorm.DB) *gorm.DB { return tx.WithContext(ctx).Where("id IN (?)", sub).Find(&items) })
	if !strings.Contains(sql, "IN (SELECT") || len(rec.Queries()) != 1 {
		t.Fatalf("ToSQL was recorded: %q %+v", sql, rec.Queries())
	}

	dry := conn.Session(&gorm.Session{DryRun: true})
	dry.Where("id IN (?)", dry.Model(&item{}).Select("id")).Find(&items)
	if qs := rec.Queries(); len(qs) != 2 || !strings.Contains(qs[1].SQL, "IN (SELECT") {
		t.Fatalf("a dry run must be recorded once: %+v", qs)
	}
}

type account struct {
	ID       int64
	Email    string
	Password string
	Note     *string
}

func TestInstrumentRecordsRows(t *testing.T) {
	db := open(t)
	if err := db.AutoMigrate(&account{}); err != nil {
		t.Fatal(err)
	}
	if err := gormdovela.Instrument(db); err != nil {
		t.Fatal(err)
	}
	note := "vip"
	db.Create(&[]account{{Email: "a@x.io", Password: "hunter2", Note: &note}, {Email: "b@x.io", Password: "s3cret"}})
	var many []item
	for i := range 520 {
		many = append(many, item{Name: string(rune('a' + i%26))})
	}
	db.CreateInBatches(many, 100)

	rec := trace.NewRecorder()
	ctx := trace.WithRecorder(context.Background(), rec)
	var accounts []account
	gormdovela.Conn(ctx, db).Order("id").Find(&accounts)
	var one item
	gormdovela.Conn(ctx, db).First(&one)
	var none item
	gormdovela.Conn(ctx, db).First(&none, 999)
	var items []item
	gormdovela.Conn(ctx, db).Find(&items)
	var n int64
	gormdovela.Conn(ctx, db).Model(&item{}).Count(&n)
	var names []string
	gormdovela.Conn(ctx, db).Model(&item{}).Limit(2).Pluck("name", &names)
	var partial []account
	gormdovela.Conn(ctx, db).Select("id", "email").Find(&partial)
	gormdovela.Conn(ctx, db).Create(&item{Name: "z"})

	qs := rec.Queries()
	if len(qs) != 8 {
		t.Fatalf("queries = %d", len(qs))
	}
	r := qs[0].Result
	if r == nil || len(r.Columns) != 4 || r.Columns[1] != "email" || len(r.Rows) != 2 {
		t.Fatalf("accounts result = %+v", r)
	}
	if *r.Rows[0][1] != "a@x.io" || *r.Rows[0][2] != trace.Redacted || *r.Rows[0][3] != "vip" || r.Rows[1][3] != nil {
		t.Errorf("accounts row values: %q %q %q %v", *r.Rows[0][1], *r.Rows[0][2], *r.Rows[0][3], r.Rows[1][3])
	}
	if r := qs[1].Result; r == nil || len(r.Rows) != 1 || *r.Rows[0][0] != "1" {
		t.Errorf("First result = %+v", r)
	}
	if r := qs[2].Result; r == nil || len(r.Columns) != 2 || len(r.Rows) != 0 {
		t.Errorf("not-found result = %+v", r)
	}
	if r := qs[3].Result; r == nil || len(r.Rows) != 500 || !r.Truncated {
		t.Errorf("large result: rows %d truncated %v", len(r.Rows), r.Truncated)
	}
	if r := qs[4].Result; r == nil || len(r.Rows) != 1 || *r.Rows[0][0] != "520" || r.Columns[0] != "count(*)" {
		t.Errorf("Count result = %+v", r)
	}
	if r := qs[5].Result; r == nil || r.Columns[0] != "name" || len(r.Rows) != 2 {
		t.Errorf("Pluck result = %+v", r)
	}
	if r := qs[6].Result; r == nil || len(r.Columns) != 2 || r.Columns[1] != "email" {
		t.Errorf("Select result = %+v", r)
	}
	if qs[7].Result != nil {
		t.Errorf("an insert recorded rows: %+v", qs[7].Result)
	}
}
