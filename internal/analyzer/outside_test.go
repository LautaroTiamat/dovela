package analyzer_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// gormUseCase is the GORM application of gormStore whose use case holds the
// handle as well (s.db): extra is added to the file of the use case.
func gormUseCase(t *testing.T, extra string) testmod.Files {
	t.Helper()
	f := gormStore(t, "", "")
	f.Replace(t, app, "\t\"example.com/notes/internal/ports\"\n", "\t\"example.com/notes/internal/ports\"\n\t\"github.com/LautaroTiamat/dovela/contrib/gormdovela\"\n\t\"gorm.io/gorm\"\n")
	f.Replace(t, app, "\tstore ports.NoteStore\n}", "\tstore ports.NoteStore\n\tdb    *gorm.DB\n}")
	f[app] += "\nvar _ = gormdovela.Conn\n" + extra
	return f
}

// sqlUseCase is the database/sql application of sqlNotes whose use case and
// handler hold the handle as well (s.db, h.db).
func sqlUseCase(t *testing.T) testmod.Files {
	t.Helper()
	f := sqlNotes(t, "", "", true)
	const imports = "\t\"database/sql\"\n\n\t\"example.com/notes/internal/ports\"\n\t\"github.com/LautaroTiamat/dovela/contrib/sqldovela\"\n"
	f.Replace(t, app, "\t\"example.com/notes/internal/ports\"\n", imports)
	f.Replace(t, app, "\tstore ports.NoteStore\n}", "\tstore ports.NoteStore\n\tdb    *sql.DB\n}")
	f[app] += "\nvar _ = sqldovela.Conn\n"
	f.Replace(t, rest, "\t\"example.com/notes/internal/ports\"\n", imports)
	f.Replace(t, rest, "\tnotes ports.Notes\n}", "\tnotes ports.Notes\n\tdb    *sql.DB\n}")
	f[rest] += "\nvar _ = sqldovela.Conn\n"
	return f
}

const (
	outsideMessage = "queries the database outside the outbound layer, without the request context's transaction"
	outsideHint    = "move the query to an outbound adapter behind a port and start it with gormdovela.Conn(ctx, db) (or sqldovela.Conn), so it joins the request's unit of work; a simulation does not roll back what this code writes"
)

// TestGormOutsideTheOutboundLayer: the GORM access that is an error in an
// adapter (DOV500) is a warning in a use case (DOV501), at the same place.
func TestGormOutsideTheOutboundLayer(t *testing.T) {
	t.Parallel()
	const extra = `
func countAll(db *gorm.DB) { db.First(nil) }

func (s *Service) conn(ctx context.Context) *gorm.DB { return gormdovela.Conn(ctx, s.db).Where("live") }

func (s *Service) raw() *gorm.DB { return s.db }

type session struct{ *gorm.DB }
`
	cases := []stmtCase{
		// Reported.
		{"raw handle", `s.db.First(&domain.Note{}, id)`, 1, outsideMessage, outsideHint},
		{"raw handle in a chain", `s.db.Where("id > ?", 0).First(&domain.Note{}, id)`, 1, "", outsideHint},
		{"background context", `gormdovela.Conn(context.Background(), s.db).First(&domain.Note{}, id)`, 1, outsideMessage, "pass the request's ctx (or a context derived from it) to gormdovela.Conn"},
		{"WithinTx with another context", `_ = gormdovela.WithinTx(context.TODO(), s.db, func(ctx context.Context) error { return nil })`, 1, "", "to gormdovela.WithinTx"},
		{"passed to a helper", `countAll(s.db)`, 1, "", outsideHint},
		{"in a closure", `func() { s.db.First(&domain.Note{}, id) }()`, 1, "", ""},
		{"returned by a method", `s.raw().First(&domain.Note{}, id)`, 1, "", ""},
		{"embedded handle", "e := session{s.db}\n\te.First(&domain.Note{}, id)", 1, "", ""},
		{"reassigned", "q := gormdovela.Conn(ctx, s.db)\n\tq = s.db\n\tq.First(&domain.Note{}, id)", 1, "", ""},
		{"generics API", `_ = gorm.G[domain.Note](s.db)`, 1, "", ""},
		// Not reported: the query joins the unit of work.
		{"Conn", `gormdovela.Conn(ctx, s.db).First(&domain.Note{}, id)`, 0, "", ""},
		{"Conn in a chain", `gormdovela.Conn(ctx, s.db).Where("id > ?", 0).First(&domain.Note{}, id)`, 0, "", ""},
		{"WithinTx", `_ = gormdovela.WithinTx(ctx, s.db, func(ctx context.Context) error { gormdovela.Conn(ctx, s.db).First(&domain.Note{}, id); return nil })`, 0, "", ""},
		{"derived context", "ctx, cancel := context.WithTimeout(ctx, time.Second)\n\tdefer cancel()\n\tgormdovela.Conn(ctx, s.db).First(&domain.Note{}, id)", 0, "", ""},
		{"context without cancel", `gormdovela.Conn(context.WithoutCancel(ctx), s.db).First(&domain.Note{}, id)`, 0, "", ""},
		{"Conn passed to a helper", `countAll(gormdovela.Conn(ctx, s.db))`, 0, "", ""},
		{"transaction of Conn", `_ = gormdovela.Conn(ctx, s.db).Transaction(func(tx *gorm.DB) error { tx.First(&domain.Note{}, id); return nil })`, 0, "", ""},
		{"method that starts at Conn", `s.conn(ctx).First(&domain.Note{}, id)`, 0, "", ""},
		{"variable that starts at Conn", "q := gormdovela.Conn(ctx, s.db)\n\tif id > 0 {\n\t\tq = q.Where(\"id\", id)\n\t}\n\tq.First(&domain.Note{}, id)", 0, "", ""},
		// Not reported: the handle is the caller's, or nothing runs.
		{"parameter of a function", `db.First(&domain.Note{}, id)`, 0, "", ""},
		{"parameter passed on", `countAll(db)`, 0, "", ""},
		{"compared", `_ = s.db == nil`, 0, "", ""},
		{"kept in a variable", "q := s.db\n\t_ = q", 0, "", ""},
	}
	at := map[string]string{
		"raw handle":                    "s.db.First",
		"raw handle in a chain":         "s.db.Where",
		"background context":            "gormdovela.Conn",
		"WithinTx with another context": "gormdovela.WithinTx",
		"passed to a helper":            "s.db",
		"in a closure":                  "s.db.First",
		"returned by a method":          "s.raw()",
		"embedded handle":               "e.First",
		"reassigned":                    "q.First",
	}
	f := gormUseCase(t, extra)
	f.Replace(t, app, "import (\n\t\"context\"\n", "import (\n\t\"context\"\n\t\"time\"\n")
	f[app] += "\nvar _ = time.Second\n"
	// A hook of a model gets the handle of the statement that runs it.
	f.Replace(t, domain, "import \"github.com/LautaroTiamat/dovela/fault\"", "import (\n\t\"github.com/LautaroTiamat/dovela/fault\"\n\t\"gorm.io/gorm\"\n)")
	f[domain] += "\n// BeforeCreate checks the note.\nfunc (n *Note) BeforeCreate(tx *gorm.DB) error {\n\ttx.First(&Note{}, n.ID)\n\treturn nil\n}\n"
	// Code that the analyzer does not read.
	f["internal/app/service_test.go"] = "package app\n\nfunc (s *Service) all() { s.db.First(nil) }\n"
	f["internal/tools/tools.go"] = "// Package tools is in no layer.\npackage tools\n\nimport \"gorm.io/gorm\"\n\n// Count counts.\nfunc Count(db *gorm.DB) { db.First(nil) }\n\ntype job struct{ db *gorm.DB }\n\nfunc (j *job) run() { j.db.First(nil) }\n"
	res := runStmtsAt(t, f, app, "ctx context.Context, s *Service, id int64, db *gorm.DB", "DOV501", cases, at,
		"require gorm.io/gorm v1.0.0", "replace gorm.io/gorm => ./third_party/gorm",
		"require github.com/LautaroTiamat/dovela/contrib/gormdovela v1.0.0",
		"replace github.com/LautaroTiamat/dovela/contrib/gormdovela => ./third_party/gormdovela")
	want := 0
	for _, c := range cases {
		want += c.want
	}
	got := diagnosticsOf(res, "DOV501")
	if len(got) != want {
		t.Errorf("%d DOV501 diagnostics in the application, want %d: %v", len(got), want, got)
	}
	for _, d := range got {
		if d.Severity != analyzer.Warning || d.Pos.Filename != app {
			t.Errorf("DOV501: %s", d)
		}
	}
	if n := len(diagnosticsOf(res, "DOV500")); n != 0 {
		t.Errorf("%d DOV500 diagnostics: the adapter is clean", n)
	}
	if !res.Manifest.Simulation.Safe || len(res.Manifest.Simulation.Reasons) != 0 || !endpoint(res.Manifest, "notes.get").Simulable {
		t.Errorf("DOV501 turned simulations off: %+v", res.Manifest.Simulation)
	}
	if len(res.Manifest.Simulation.Warnings) != want {
		t.Errorf("simulation.warnings has %d entries, want %d: %v", len(res.Manifest.Simulation.Warnings), want, res.Manifest.Simulation.Warnings)
	}
}

// TestSQLOutsideTheOutboundLayer: the same for database/sql, in a handler.
func TestSQLOutsideTheOutboundLayer(t *testing.T) {
	t.Parallel()
	const extra = `
func purge(ctx context.Context, db *sql.DB) { _, _ = db.ExecContext(ctx, "DELETE FROM notes") }

type dbtx interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type queries struct{ db dbtx }

func newQueries(db dbtx) *queries { return &queries{db: db} }
`
	cases := []stmtCase{
		// Reported.
		{"statement", `_, _ = h.db.ExecContext(ctx, "DELETE FROM notes")`, 1, outsideMessage, outsideHint},
		{"transaction of the handle", `_, _ = h.db.BeginTx(ctx, nil)`, 1, "", outsideHint},
		{"handed to generated queries", `_ = newQueries(h.db)`, 1, "", outsideHint},
		{"passed to a helper", `purge(ctx, h.db)`, 1, "", ""},
		{"background context", `_ = sqldovela.Conn(context.Background(), h.db).QueryRowContext(ctx, "SELECT 1").Err()`, 1, outsideMessage, "pass the request's ctx (or a context derived from it) to sqldovela.Conn"},
		{"WithinTx with another context", `_ = sqldovela.WithinTx(context.Background(), h.db, func(ctx context.Context) error { return nil })`, 1, "", "to sqldovela.WithinTx"},
		{"in a closure", `func() { _, _ = h.db.ExecContext(ctx, "DELETE FROM notes") }()`, 1, "", ""},
		// Not reported.
		{"Conn", `_ = sqldovela.Conn(ctx, h.db).QueryRowContext(ctx, "SELECT 1").Err()`, 0, "", ""},
		{"WithinTx", `_ = sqldovela.WithinTx(ctx, h.db, func(ctx context.Context) error { return sqldovela.Conn(ctx, h.db).QueryRowContext(ctx, "SELECT 1").Err() })`, 0, "", ""},
		{"Conn handed to generated queries", `_ = newQueries(sqldovela.Conn(ctx, h.db))`, 0, "", ""},
		{"parameter of a function", `_, _ = db.ExecContext(ctx, "DELETE FROM notes")`, 0, "", ""},
		{"parameter passed on", `purge(ctx, db)`, 0, "", ""},
		{"Ping", `_ = h.db.Ping()`, 0, "", ""},
		{"PingContext", `_ = h.db.PingContext(ctx)`, 0, "", ""},
		{"Stats", `_ = h.db.Stats()`, 0, "", ""},
		{"settings of the pool", `h.db.SetMaxOpenConns(4)`, 0, "", ""},
		{"Close", `_ = h.db.Close()`, 0, "", ""},
		{"compared", `_ = h.db == nil`, 0, "", ""},
	}
	at := map[string]string{
		"statement":                     "h.db.ExecContext",
		"transaction of the handle":     "h.db.BeginTx",
		"handed to generated queries":   "h.db",
		"passed to a helper":            "h.db",
		"background context":            "sqldovela.Conn",
		"WithinTx with another context": "sqldovela.WithinTx",
		"in a closure":                  "h.db.ExecContext",
	}
	f := sqlUseCase(t)
	f[rest] += extra
	res := runStmtsAt(t, f, rest, "ctx context.Context, h *NoteHandler, db *sql.DB", "DOV501", cases, at,
		"require github.com/LautaroTiamat/dovela/contrib/sqldovela v1.0.0",
		"replace github.com/LautaroTiamat/dovela/contrib/sqldovela => ./third_party/sqldovela")
	want := 0
	for _, c := range cases {
		want += c.want
	}
	got := diagnosticsOf(res, "DOV501")
	if len(got) != want {
		t.Errorf("%d DOV501 diagnostics in the application, want %d: %v", len(got), want, got)
	}
	for _, d := range got {
		if d.Severity != analyzer.Warning {
			t.Errorf("DOV501 is not a warning: %s", d)
		}
	}
	if !res.Manifest.Simulation.Safe || len(diagnosticsOf(res, "DOV500")) != 0 {
		t.Errorf("simulation %+v, DOV500 %v", res.Manifest.Simulation, diagnosticsOf(res, "DOV500"))
	}
}

// The rules of the unit of work are off with simulation.disabled, and need
// the integration: gorm without gormdovela offers no unit of work to leave.
func TestOutsideNeedsAUnitOfWork(t *testing.T) {
	t.Parallel()
	off := func(f testmod.Files) testmod.Files {
		f.Replace(t, cfg, `"security":`, `"simulation": {"disabled": true},
  "security":`)
		return f
	}
	for name, c := range map[string]struct {
		f     testmod.Files
		extra []string
	}{
		"gorm, simulation.disabled": {off(func() testmod.Files {
			f := gormUseCase(t, "")
			f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\ts.db.First(&domain.Note{}, id)\n\treturn s.store.Find(ctx, id)")
			return f
		}()), []string{"require gorm.io/gorm v1.0.0", "replace gorm.io/gorm => ./third_party/gorm",
			"require github.com/LautaroTiamat/dovela/contrib/gormdovela v1.0.0",
			"replace github.com/LautaroTiamat/dovela/contrib/gormdovela => ./third_party/gormdovela"}},
		"database/sql, simulation.disabled": {off(func() testmod.Files {
			f := sqlUseCase(t)
			f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\t_, _ = s.db.ExecContext(ctx, \"DELETE FROM notes\")\n\treturn s.store.Find(ctx, id)")
			return f
		}()), []string{"require github.com/LautaroTiamat/dovela/contrib/sqldovela v1.0.0",
			"replace github.com/LautaroTiamat/dovela/contrib/sqldovela => ./third_party/sqldovela"}},
		"database/sql without sqldovela": {func() testmod.Files {
			f := sqlNotes(t, "", "", false)
			f.Replace(t, app, "\t\"example.com/notes/internal/ports\"\n", "\t\"database/sql\"\n\n\t\"example.com/notes/internal/ports\"\n")
			f.Replace(t, app, "\tstore ports.NoteStore\n}", "\tstore ports.NoteStore\n\tdb    *sql.DB\n}")
			f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\t_, _ = s.db.ExecContext(ctx, \"DELETE FROM notes\")\n\treturn s.store.Find(ctx, id)")
			return f
		}(), nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := run(t, c.f, c.extra...)
			for _, d := range res.Diagnostics {
				t.Errorf("unexpected diagnostic: %s", d)
			}
			data, err := json.Marshal(res.Manifest)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), `"simulation_warnings"`) || len(res.Manifest.Simulation.Warnings) != 0 {
				t.Errorf("the manifest names places although the rules are off")
			}
		})
	}
}

// noticeApp is a database/sql application with two endpoints. The use case
// of the first (Note) runs body, with ctx, id and s.db in scope; the second
// (Titles) touches no database. more is added to the file of the use case.
func noticeApp(t *testing.T, body, more string) testmod.Files {
	t.Helper()
	f := sqlUseCase(t)
	f.Replace(t, ports, "\tNote(ctx context.Context, id int64) (*domain.Note, error)\n", "\tNote(ctx context.Context, id int64) (*domain.Note, error)\n\t// Titles lists the titles.\n\tTitles(ctx context.Context) ([]string, error)\n")
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)", body+"\n\treturn s.store.Find(ctx, id)")
	f[app] += "\n// Titles lists the titles.\nfunc (s *Service) Titles(ctx context.Context) ([]string, error) { return nil, nil }\n" + more
	f[rest] += "\n// ListTitles lists the titles.\n//\n//dovela:route GET /titles\nfunc (h *NoteHandler) ListTitles(ctx context.Context) ([]string, error) {\n\treturn h.notes.Titles(ctx)\n}\n"
	return f
}

// entries returns the manifest entries of the DOV501 and DOV502 diagnostics
// of res, as "file:line Func (rule)", sorted.
func entries(res *analyzer.Result, funcOf func(analyzer.Diagnostic) string) []string {
	var out []string
	for _, d := range res.Diagnostics {
		if d.Rule == "DOV501" || d.Rule == "DOV502" {
			out = append(out, fmt.Sprintf("%s:%d %s (%s)", d.Pos.Filename, d.Pos.Line, funcOf(d), d.Rule))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// TestSimulationNoticeFields: the manifest names the places that DOV501
// reports: all of them in simulation.warnings, and on each simulable endpoint
// those that it reaches, through ports too. Nothing else changes.
func TestSimulationNoticeFields(t *testing.T) {
	t.Parallel()
	const exec = "\t_, _ = s.db.ExecContext(ctx, \"UPDATE notes SET seen = 1\")"
	const purge = "\n// Purge removes old notes; a scheduled task runs it.\nfunc (s *Service) Purge(ctx context.Context) {\n\t_, _ = s.db.ExecContext(ctx, \"DELETE FROM notes\")\n}\n"
	res := runSQL(t, noticeApp(t, exec, purge))
	if analyzer.HasErrors(res.Diagnostics) || len(diagnosticsOf(res, "DOV501")) != 2 || len(res.Diagnostics) != 2 {
		t.Fatalf("diagnostics: %v, want the two warnings of DOV501", res.Diagnostics)
	}
	m := res.Manifest
	all := entries(res, func(d analyzer.Diagnostic) string {
		if strings.Contains(d.Message, ".Purge ") {
			return "Purge"
		}
		return "Note"
	})
	if len(all) != 2 || !strings.HasSuffix(all[0], " Note (DOV501)") || !strings.HasSuffix(all[1], " Purge (DOV501)") || !strings.HasPrefix(all[0], app+":") {
		t.Fatalf("entries %q", all)
	}
	if !m.Simulation.Safe || len(m.Simulation.Reasons) != 0 {
		t.Errorf("simulation %+v, want safe and without reasons", m.Simulation)
	}
	if !slices.Equal(m.Simulation.Warnings, all) {
		t.Errorf("simulation.warnings = %q, want %q", m.Simulation.Warnings, all)
	}
	get, list := endpoint(m, "notes.get"), endpoint(m, "notes.list_titles")
	if get == nil || list == nil {
		t.Fatalf("endpoints: %+v", m.Endpoints)
	}
	if !get.Simulable || !list.Simulable {
		t.Errorf("simulable: %v and %v, want both", get.Simulable, list.Simulable)
	}
	// The handler reaches the use case through the port; Purge is reached
	// by no endpoint.
	if !slices.Equal(get.SimulationWarnings, all[:1]) {
		t.Errorf("simulation_warnings of the endpoint that reaches the place = %q, want %q", get.SimulationWarnings, all[:1])
	}
	if list.SimulationWarnings != nil {
		t.Errorf("simulation_warnings of the other endpoint = %q, want none", list.SimulationWarnings)
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), `"simulation_warnings":`); n != 1 {
		t.Errorf("simulation_warnings is written %d times, want once", n)
	}
	if !strings.Contains(string(data), `"simulation":{"safe":true,"warnings":[`) {
		t.Errorf("simulation is not written as {safe, warnings}: %s", data[strings.Index(string(data), `"simulation":`):][:120])
	}
}

// An endpoint lists at most ten places, and then how many more there are;
// simulation.warnings lists them all.
func TestSimulationNoticeBound(t *testing.T) {
	t.Parallel()
	body := strings.TrimSuffix(strings.Repeat("\t_, _ = s.db.ExecContext(ctx, \"UPDATE notes SET seen = 1\")\n", 12), "\n")
	res := runSQL(t, noticeApp(t, body, ""))
	all := entries(res, func(analyzer.Diagnostic) string { return "Note" })
	if len(all) != 12 || len(diagnosticsOf(res, "DOV501")) != 12 {
		t.Fatalf("%d entries for %d diagnostics, want 12", len(all), len(diagnosticsOf(res, "DOV501")))
	}
	if !slices.Equal(res.Manifest.Simulation.Warnings, all) {
		t.Errorf("simulation.warnings = %q", res.Manifest.Simulation.Warnings)
	}
	got := endpoint(res.Manifest, "notes.get").SimulationWarnings
	if want := append(slices.Clone(all[:10]), "and 2 more"); !slices.Equal(got, want) {
		t.Errorf("simulation_warnings = %q, want %q", got, want)
	}
	// Ten places are listed in full, and eleven as ten and one more.
	for n, last := range map[int]string{10: "", 11: "and 1 more"} {
		body := strings.TrimSuffix(strings.Repeat("\t_, _ = s.db.ExecContext(ctx, \"UPDATE notes SET seen = 1\")\n", n), "\n")
		got := endpoint(runSQL(t, noticeApp(t, body, "")).Manifest, "notes.get").SimulationWarnings
		if len(got) != 10+len(strings.Fields(last))/3 || last != "" && got[len(got)-1] != last || last == "" && strings.HasPrefix(got[len(got)-1], "and ") {
			t.Errorf("%d places: simulation_warnings = %q", n, got)
		}
	}
}

// With an access that turns simulations off (DOV500), the manifest is the
// one of v1.2.0: the reasons, and neither of the new fields.
func TestSimulationNoticeNotWithDOV500(t *testing.T) {
	t.Parallel()
	f := noticeApp(t, "\t_, _ = s.db.ExecContext(ctx, \"UPDATE notes SET seen = 1\")", "")
	f.Replace(t, memory, "\tn, ok := s.notes[id]", "\t_, _ = s.db.ExecContext(ctx, \"DELETE FROM notes\")\n\tn, ok := s.notes[id]")
	res := runSQL(t, f)
	if len(diagnosticsOf(res, "DOV500")) != 1 || len(diagnosticsOf(res, "DOV501")) != 1 {
		t.Fatalf("diagnostics: %v, want one DOV500 and one DOV501", res.Diagnostics)
	}
	m := res.Manifest
	if m == nil {
		t.Skip("no manifest with an error")
	}
	line := strings.Count(f[memory][:strings.Index(f[memory], "_, _ = s.db.ExecContext")], "\n") + 1
	want := []string{"Some outbound adapters bypass the request's unit of work:", fmt.Sprintf("%s:%d Find", memory, line)}
	if m.Simulation.Safe || !slices.Equal(m.Simulation.Reasons, want) {
		t.Errorf("simulation %+v, want unsafe with the reasons %q", m.Simulation, want)
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if m.Simulation.Warnings != nil || strings.Contains(string(data), `"simulation_warnings"`) || strings.Contains(string(data), `"warnings"`) {
		t.Errorf("the manifest has a field of the notice although simulations are off")
	}
	for _, ep := range m.Endpoints {
		if ep.Simulable {
			t.Errorf("%s is simulable", ep.ID)
		}
	}
}

// An application without such places gets the manifest it got before:
// neither field is written.
func TestSimulationNoticeAbsent(t *testing.T) {
	t.Parallel()
	for name, build := range map[string]func() *analyzer.Result{
		"base": func() *analyzer.Result { return run(t, testmod.Base()) },
		"gorm": func() *analyzer.Result { return runGorm(t, gormNotes(t, "gormdovela.Conn(ctx, s.db)")) },
		"database/sql": func() *analyzer.Result {
			return runSQL(t, sqlNotes(t, `_ = sqldovela.Conn(ctx, s.db).QueryRowContext(ctx, "SELECT 1").Err()`, "", true))
		},
		"use case with Conn": func() *analyzer.Result {
			return runSQL(t, noticeApp(t, "\t_ = sqldovela.Conn(ctx, s.db).QueryRowContext(ctx, \"SELECT 1\").Err()", ""))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := build()
			for _, d := range res.Diagnostics {
				t.Errorf("unexpected diagnostic: %s", d)
			}
			data, err := json.Marshal(res.Manifest)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), `"simulation_warnings"`) || strings.Contains(string(data), `"warnings"`) {
				t.Errorf("the manifest has a field of the notice")
			}
			if name != "base" && !strings.Contains(string(data), `"simulation":{"safe":true}`) {
				t.Errorf("simulation is not written as before")
			}
		})
	}
}
