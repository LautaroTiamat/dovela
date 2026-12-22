package analyzer_test

import (
	"slices"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// gormStore turns the in-memory store into a GORM adapter. body runs in Find,
// with ctx, id and s.db in scope; extra is added to the file.
func gormStore(t *testing.T, body, extra string) testmod.Files {
	t.Helper()
	f := testmod.Base()
	f.Replace(t, memory, "\"example.com/notes/internal/domain\"", "\"time\"\n\n\t\"example.com/notes/internal/domain\"\n\t\"github.com/LautaroTiamat/dovela/contrib/gormdovela\"\n\t\"gorm.io/gorm\"")
	f.Replace(t, memory, "notes map[int64]domain.Note\n}", "notes map[int64]domain.Note\n\tdb    *gorm.DB\n}")
	f.Replace(t, memory, "n, ok := s.notes[id]", body+"\n\tn, ok := s.notes[id]")
	f[memory] += "\nvar (\n\t_ = time.Second\n\t_ = gormdovela.Conn\n)\n" + extra
	for p, content := range gormStub {
		f["third_party/gorm/"+p] = content
	}
	for p, content := range gormDovelaStub {
		f["third_party/gormdovela/"+p] = content
	}
	return f
}

// Every way a GORM query can leave the request's transaction is DOV500, and
// marks the simulation unsafe; the ways that keep it are not.
func TestGormUnitOfWorkBypasses(t *testing.T) {
	t.Parallel()
	const extra = `
func countAll(db *gorm.DB) { db.First(nil) }

type session struct{ *gorm.DB }

func (s *Store) conn(ctx context.Context) *gorm.DB { return gormdovela.Conn(ctx, s.db).Where("live") }

func (s *Store) raw() *gorm.DB { return s.db }

func (s *Store) named() (db *gorm.DB) { db = s.db; return }
`
	unsafe := map[string]string{
		"helper":     `countAll(s.db)`,
		"generics":   `_ = gorm.G[domain.Note](s.db)`,
		"reassigned": "q := gormdovela.Conn(ctx, s.db)\n\tq = s.db\n\tq.First(&domain.Note{}, id)",
		"closure":    "run := func(db *gorm.DB) { db.First(&domain.Note{}, id) }\n\trun(s.db)",
		"background": `gormdovela.Conn(context.Background(), s.db).First(&domain.Note{}, id)`,
		"within":     `_ = gormdovela.WithinTx(context.TODO(), s.db, func(ctx context.Context) error { return nil })`,
		"shadowed":   "{\n\t\tctx := context.Background()\n\t\tgormdovela.Conn(ctx, s.db).First(&domain.Note{}, id)\n\t}",
		"embedded":   "e := session{s.db}\n\te.First(&domain.Note{}, id)",
		"branch":     "q := s.db\n\tif id > 0 {\n\t\tq = gormdovela.Conn(ctx, s.db)\n\t}\n\tq.First(&domain.Note{}, id)",
		"case":       "var q *gorm.DB\n\tswitch {\n\tcase id > 0:\n\t\tq = gormdovela.Conn(ctx, s.db)\n\tdefault:\n\t\tq = s.db\n\t}\n\tq.First(&domain.Note{}, id)",
		"loop":       "q := s.db\n\tfor range id {\n\t\tq = gormdovela.Conn(ctx, s.db)\n\t}\n\tq.First(&domain.Note{}, id)",
		"callback":   "q := s.db\n\tfunc() { q = gormdovela.Conn(ctx, s.db); return }()\n\tq.First(&domain.Note{}, id)",
		"method":     "s.raw().First(&domain.Note{}, id)",
		"bare":       "s.named().First(&domain.Note{}, id)",
		"replaced":   "ctx = context.Background()\n\tgormdovela.Conn(ctx, s.db).First(&domain.Note{}, id)",
	}
	for name, body := range unsafe {
		t.Run("unsafe/"+name, func(t *testing.T) {
			t.Parallel()
			res := runGorm(t, gormStore(t, body, extra))
			if got := rules(res); !slices.Contains(got, "DOV500") {
				t.Errorf("want DOV500, got %v", res.Diagnostics)
			}
			if res.Manifest != nil && res.Manifest.Simulation.Safe {
				t.Errorf("simulation must not be safe")
			}
		})
	}

	safe := map[string]string{
		"timeout":     "ctx, cancel := context.WithTimeout(ctx, time.Second)\n\tdefer cancel()\n\tgormdovela.Conn(ctx, s.db).First(&domain.Note{}, id)",
		"uncancelled": `gormdovela.Conn(context.WithoutCancel(ctx), s.db).First(&domain.Note{}, id)`,
		"transaction": `_ = gormdovela.Conn(ctx, s.db).Transaction(func(tx *gorm.DB) error { tx.First(&domain.Note{}, id); return nil })`,
		"helper":      `countAll(gormdovela.Conn(ctx, s.db))`,
		"closure":     "run := func(db *gorm.DB) { db.First(&domain.Note{}, id) }\n\trun(gormdovela.Conn(ctx, s.db))",
		"method":      "s.conn(ctx).First(&domain.Note{}, id)",
		"branches":    "var q *gorm.DB\n\tif id > 9 {\n\t\tq = gormdovela.Conn(ctx, s.db)\n\t} else if id > 0 {\n\t\tq = s.conn(ctx)\n\t} else {\n\t\tq = s.conn(ctx).Where(\"old\")\n\t}\n\tq.First(&domain.Note{}, id)",
		"one branch":  "q := gormdovela.Conn(ctx, s.db)\n\tif id > 0 {\n\t\tq = q.Where(\"id\", id)\n\t}\n\tq.First(&domain.Note{}, id)",
		"returns":     "q := s.conn(ctx)\n\tif id < 0 {\n\t\tq = s.db\n\t\t_ = q\n\t\treturn nil, nil\n\t}\n\tq.First(&domain.Note{}, id)",
		"within":      `_ = gormdovela.WithinTx(ctx, s.db, func(ctx context.Context) error { gormdovela.Conn(ctx, s.db).First(&domain.Note{}, id); return nil })`,
	}
	for name, body := range safe {
		t.Run("safe/"+name, func(t *testing.T) {
			t.Parallel()
			res := runGorm(t, gormStore(t, body, extra))
			for _, d := range res.Diagnostics {
				t.Errorf("unexpected diagnostic: %s", d)
			}
			if res.Manifest == nil || !res.Manifest.Simulation.Safe {
				t.Errorf("simulation must be safe")
			}
		})
	}
}

// The same for database/sql through sqldovela.
func TestSQLUnitOfWorkBypasses(t *testing.T) {
	t.Parallel()
	const extra = `
func purge(ctx context.Context, db *sql.DB) { _, _ = db.ExecContext(ctx, "DELETE FROM notes") }

func retry(fn func()) { fn() }

type session struct{ *sql.DB }
`
	unsafe := map[string]string{
		"helper":     `purge(ctx, s.db)`,
		"embedded":   `_, _ = session{s.db}.ExecContext(ctx, "DELETE FROM notes")`,
		"closure":    `retry(func() { _, _ = s.db.ExecContext(ctx, "DELETE FROM notes") })`,
		"background": `_ = sqldovela.Conn(context.Background(), s.db).QueryRowContext(ctx, "SELECT 1").Err()`,
		"within":     `_ = sqldovela.WithinTx(context.Background(), s.db, func(ctx context.Context) error { return nil })`,
	}
	for name, body := range unsafe {
		t.Run("unsafe/"+name, func(t *testing.T) {
			t.Parallel()
			res := runSQL(t, sqlNotes(t, body, extra, true))
			if got := rules(res); !slices.Contains(got, "DOV500") {
				t.Errorf("want DOV500, got %v", res.Diagnostics)
			}
			if res.Manifest != nil && res.Manifest.Simulation.Safe {
				t.Errorf("simulation must not be safe")
			}
		})
	}

	safe := map[string]string{
		"within":  `_ = sqldovela.WithinTx(ctx, s.db, func(ctx context.Context) error { return sqldovela.Conn(ctx, s.db).QueryRowContext(ctx, "SELECT 1").Err() })`,
		"closure": `retry(func() { _ = sqldovela.Conn(ctx, s.db).QueryRowContext(ctx, "SELECT 1").Err() })`,
	}
	for name, body := range safe {
		t.Run("safe/"+name, func(t *testing.T) {
			t.Parallel()
			res := runSQL(t, sqlNotes(t, body, extra, true))
			for _, d := range res.Diagnostics {
				t.Errorf("unexpected diagnostic: %s", d)
			}
			if res.Manifest == nil || !res.Manifest.Simulation.Safe {
				t.Errorf("simulation must be safe")
			}
		})
	}
}
