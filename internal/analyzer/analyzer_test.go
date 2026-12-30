package analyzer_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

func run(t *testing.T, f testmod.Files, gomodExtra ...string) *analyzer.Result {
	t.Helper()
	dir := testmod.Write(t, f, gomodExtra...)
	res, err := analyzer.Run(analyzer.Options{Dir: dir, Version: "test"})
	if err != nil {
		t.Fatalf("analyzer.Run: %v", err)
	}
	keptFromV120(t, f, gomodExtra, res)
	return res
}

func TestBaseIsClean(t *testing.T) {
	t.Parallel()
	res := run(t, testmod.Base())
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected diagnostic: %s", d)
	}
	m := res.Manifest
	if m == nil {
		t.Fatal("no manifest")
	}
	if len(m.Endpoints) != 1 {
		t.Fatalf("endpoints = %d, want 1", len(m.Endpoints))
	}
	ep := m.Endpoints[0]
	if ep.ID != "notes.get" || ep.Method != "GET" || ep.Path != "/notes/{id}" {
		t.Errorf("endpoint = %s %s %s, want notes.get GET /notes/{id}", ep.ID, ep.Method, ep.Path)
	}
	if len(m.Errors) == 0 {
		t.Error("the domain error was not collected")
	}
	var found bool
	for _, e := range m.Errors {
		if e.Code == "note_not_found" {
			found = true
		}
	}
	if !found {
		t.Error("note_not_found missing from the error catalog")
	}
}

const (
	rest   = "internal/rest/notes.go"
	ports  = "internal/ports/ports.go"
	app    = "internal/app/service.go"
	memory = "internal/memory/store.go"
	domain = "internal/domain/note.go"
	cfg    = "dovela.json"
)

// gormStub is a stand-in for gorm.io/gorm: the analyzer recognizes *gorm.DB
// by package path and type name, so the real module is not needed.
var gormStub = testmod.Files{
	"go.mod": "module gorm.io/gorm\n\ngo 1.26.0\n",
	"gorm.go": `// Package gorm is a test stub.
package gorm

// DB is a stub database handle.
type DB struct{}

// First is a stub query.
func (db *DB) First(dest any, conds ...any) *DB { return db }

// Where is a stub condition.
func (db *DB) Where(query any, args ...any) *DB { return db }

// Transaction is a stub transaction.
func (db *DB) Transaction(fc func(tx *DB) error) error { return fc(db) }

// G is a stub of the generics API.
func G[T any](db *DB) *DB { return db }
`,
}

// ruleCases provoke each rule with one change to the base application. A
// mutation returns extra go.mod lines when it needs them.
var ruleCases = []struct {
	rule   string
	mutate func(t *testing.T, f testmod.Files) []string
}{
	{"DOV001", func(t *testing.T, f testmod.Files) []string {
		f[cfg] = "{"
		return nil
	}},
	{"DOV002", func(t *testing.T, f testmod.Files) []string {
		f["internal/domain/bad.go"] = "package domain\n\nvar broken int = \"text\"\n"
		return nil
	}},
	{"DOV003", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, cfg, `"outbound": ["internal/memory"]`, `"outbound": ["internal/memory", "internal/nothing"]`)
		return nil
	}},
	{"DOV004", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, cfg, `"inbound": ["internal/rest"]`, `"inbound": ["internal/rest", "internal/memory"]`)
		return nil
	}},
	{"DOV005", func(t *testing.T, f testmod.Files) []string {
		f["internal/domain/extra.go"] = "//go:build dovela_never\n\npackage domain\n"
		return nil
	}},
	{"DOV010", func(t *testing.T, f testmod.Files) []string {
		f["internal/app/bad.go"] = "package app\n\nimport _ \"example.com/notes/internal/memory\"\n"
		return nil
	}},
	{"DOV100", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, rest, "//dovela:route GET", "//dovela:bogus\n//dovela:route GET")
		return nil
	}},
	{"DOV101", func(t *testing.T, f testmod.Files) []string {
		f[rest] += "\n// Bad has a wrong signature.\n//\n//dovela:route GET /bad\nfunc (h *NoteHandler) Bad(id int) error { return nil }\n"
		return nil
	}},
	{"DOV102", func(t *testing.T, f testmod.Files) []string {
		f[rest] += "\n// Extra looks like a handler.\nfunc (h *NoteHandler) Extra(ctx context.Context) error { return nil }\n"
		return nil
	}},
	{"DOV103", func(t *testing.T, f testmod.Files) []string {
		f[rest] += "\n// Again returns one note.\n//\n//dovela:route GET /notes/{id}\nfunc (h *NoteHandler) Again(ctx context.Context, in GetNoteInput) (Note, error) { return Note{}, nil }\n"
		return nil
	}},
	{"DOV112", func(t *testing.T, f testmod.Files) []string {
		f[rest] += "\n// Health shadows the runtime.\n//\n//dovela:route GET /healthz\nfunc (h *NoteHandler) Health(ctx context.Context) error { return nil }\n"
		return nil
	}},
	{"DOV113", func(t *testing.T, f testmod.Files) []string {
		f["internal/rest/export.go"] = restSource("", "// Export exports the notes.\n//\n//dovela:route GET /export\nfunc (h *NoteHandler) Export(ctx context.Context) (dovela.File, error) { return dovela.File{}, nil }\n")
		return nil
	}},
	{"DOV114", func(t *testing.T, f testmod.Files) []string {
		f["internal/rest/export.go"] = restSource("\t\"io\"\n\t\"strings\"\n", "// Export exports the notes.\n//\n//dovela:route GET /export\nfunc (h *NoteHandler) Export(ctx context.Context) (io.Reader, error) { return strings.NewReader(\"\"), nil }\n")
		return nil
	}},
	{"DOV115", func(t *testing.T, f testmod.Files) []string {
		f["internal/rest/export.go"] = restSource("", "// Export exports the notes.\n//\n//dovela:route GET /export\n//dovela:header Content-Type The type.\nfunc (h *NoteHandler) Export(ctx context.Context) (dovela.Response[Note], error) { return dovela.Response[Note]{}, nil }\n")
		return nil
	}},
	{"DOV117", func(t *testing.T, f testmod.Files) []string {
		f["internal/rest/import.go"] = restSource("", "// ImportInput is the input of Import.\ntype ImportInput struct {\n\tFile dovela.Upload `body:\"\"`\n}\n\n// Import imports notes.\n//\n//dovela:route POST /import\nfunc (h *NoteHandler) Import(ctx context.Context, in ImportInput) error { return nil }\n")
		return nil
	}},
	{"DOV118", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, rest, "//dovela:route GET", "//dovela:timeout 2h\n//dovela:route GET")
		return nil
	}},
	{"DOV119", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, rest, "//dovela:route GET", "//dovela:ratelimit 5/day\n//dovela:route GET")
		return nil
	}},
	{"DOV140", func(t *testing.T, f testmod.Files) []string {
		f[rest] = strings.ReplaceAll(f[rest], "GetNoteInput", "getNoteInput")
		return nil
	}},
	{"DOV141", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, "dovela.json", `"version": 1,`, `"version": 1, "schemas": {"responseRequired": true},`)
		f["internal/rest/import.go"] = restSource("", importHandler("", "\t// Body is the note.\n\tBody Note `body:\"\"`"))
		return nil
	}},
	{"DOV142", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, rest, "//dovela:route GET", "//dovela:anyscope orders:read\n//dovela:route GET")
		return nil
	}},
	{"DOV116", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, rest, "\tID int64 `path:", "\tRaw string `header:\"Cookie\"`\n\tID int64 `path:")
		return nil
	}},
	{"DOV104", func(t *testing.T, f testmod.Files) []string {
		f[rest] += "\n// Other returns one note.\n//\n//dovela:route GET /other/{id}\n//dovela:id notes.get\nfunc (h *NoteHandler) Other(ctx context.Context, in GetNoteInput) (Note, error) { return Note{}, nil }\n"
		return nil
	}},
	{"DOV105", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, rest, "/notes/{id}", "/notes/{nid}")
		return nil
	}},
	{"DOV106", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, rest, "\tID int64 `path:", "\tExtra string\n\tID int64 `path:")
		return nil
	}},
	{"DOV107", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, rest, `validate:"min=1"`, `validate:"bogus"`)
		return nil
	}},
	{"DOV108", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, rest, "// GetNote returns one note.\n//\n", "")
		return nil
	}},
	{"DOV109", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, rest, "\tID int64 `path:", "\tBody Note `body:\"\"`\n\tID int64 `path:")
		return nil
	}},
	{"DOV111", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, rest, "\tText string `json", "\tC chan int `json:\"c\"`\n\tText string `json")
		return nil
	}},
	{"DOV200", func(t *testing.T, f testmod.Files) []string {
		f[ports] += "\n// Mailer sends mail.\ntype Mailer interface {\n\t// Send sends a message.\n\tSend(ctx context.Context, to string) error\n}\n"
		f.Replace(t, app, "store ports.NoteStore\n}", "store ports.NoteStore\n\tmail  ports.Mailer\n}")
		f.Replace(t, app, "func NewService(store ports.NoteStore) *Service {\n\treturn &Service{store: store}", "func NewService(store ports.NoteStore, mail ports.Mailer) *Service {\n\treturn &Service{store: store, mail: mail}")
		return nil
	}},
	{"DOV201", func(t *testing.T, f testmod.Files) []string {
		f[app] += "\n// Other also implements Notes.\ntype Other struct{}\n\n// NewOther returns Other.\nfunc NewOther() *Other { return &Other{} }\n\n// Note returns one note.\nfunc (o *Other) Note(ctx context.Context, id int64) (*domain.Note, error) { return nil, nil }\n"
		return nil
	}},
	{"DOV202", func(t *testing.T, f testmod.Files) []string {
		f[ports] += "\n// Getter is generic.\ntype Getter[T any] interface {\n\t// Get returns a value.\n\tGet(ctx context.Context) (T, error)\n}\n"
		return nil
	}},
	{"DOV300", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, memory, "// NewStore returns a store with one note.\nfunc NewStore() *Store {", "func newStore() *Store {")
		return nil
	}},
	{"DOV301", func(t *testing.T, f testmod.Files) []string {
		f[memory] += "\n// Store2 is another store.\ntype Store2 struct{}\n\n// NewStore2 returns Store2.\nfunc NewStore2() *Store2 { return &Store2{} }\n\n// Find loads a note.\nfunc (s *Store2) Find(ctx context.Context, id int64) (*domain.Note, error) { return nil, nil }\n"
		return nil
	}},
	{"DOV302", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, memory, "\"example.com/notes/internal/domain\"", "\"example.com/notes/internal/domain\"\n\t\"example.com/notes/internal/ports\"")
		f.Replace(t, memory, "notes map[int64]domain.Note\n}", "notes map[int64]domain.Note\n\tuc    ports.Notes\n}")
		f.Replace(t, memory, "func NewStore() *Store {\n\treturn &Store{", "func NewStore(uc ports.Notes) *Store {\n\treturn &Store{uc: uc, ")
		return nil
	}},
	{"DOV303", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, memory, "func NewStore() *Store {\n\treturn &Store{notes: map[int64]domain.Note{1: {ID: 1, Text: \"hello\"}}}", "func NewStore() (*Store, int) {\n\treturn &Store{}, 0")
		return nil
	}},
	{"DOV304", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, memory, "func NewStore() *Store {", "func NewStore(hook func()) *Store {")
		return nil
	}},
	{"DOV305", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\t\"time\"\n")
		f.Replace(t, memory, "func NewStore() *Store {", "func NewStore(ttl time.Duration) *Store {")
		f.Replace(t, app, "\t\"context\"\n", "\t\"context\"\n\t\"time\"\n")
		f.Replace(t, app, "func NewService(store ports.NoteStore) *Service {", "func NewService(store ports.NoteStore, timeout time.Duration) *Service {")
		return nil
	}},
	{"DOV400", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, domain, `fault.NotFound("note_not_found",`, `fault.NotFound(code,`)
		f[domain] += "\nvar code = \"note_not_found\"\n"
		return nil
	}},
	{"DOV401", func(t *testing.T, f testmod.Files) []string {
		f[domain] += "\n// ErrGone repeats a code.\nvar ErrGone = fault.NotFound(\"note_not_found\", \"Gone.\")\n"
		return nil
	}},
	{"DOV402", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\t\"strconv\"\n\n\t\"github.com/LautaroTiamat/dovela/fault\"\n")
		f.Replace(t, memory, "n, ok := s.notes[id]", "if id < 0 {\n\t\treturn nil, fault.Invalid(\"note_\"+strconv.FormatInt(-id, 10), \"Bad.\")\n\t}\n\tn, ok := s.notes[id]")
		return nil
	}},
	{"DOV403", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, app, "store ports.NoteStore\n}", "store ports.NoteStore\n\t// OnRead runs before each read; main sets it.\n\tOnRead func(ctx context.Context) error\n}")
		f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\tif err := s.OnRead(ctx); err != nil {\n\t\treturn nil, err\n\t}\n\treturn s.store.Find(ctx, id)")
		return nil
	}},
	{"DOV404", func(t *testing.T, f testmod.Files) []string {
		f[domain] += "\n// ErrArchived is returned for archived notes.\nvar ErrArchived = fault.Conflict(\"note_archived\", \"The note is archived.\")\n"
		f[memory] += "\n// Purge removes archived notes; a scheduled task runs it.\nfunc (s *Store) Purge(ctx context.Context) error { return domain.ErrArchived }\n"
		return nil
	}},
	{"DOV405", func(t *testing.T, f testmod.Files) []string {
		f[domain] += "\n// ErrLegacy carries the code of the legacy system.\nvar ErrLegacy = ErrNoteNotFound.WithExtension(\"Legacy-Code\", \"204\")\n"
		return nil
	}},
	{"DOV500", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, memory, "\"example.com/notes/internal/domain\"", "\"example.com/notes/internal/domain\"\n\t\"gorm.io/gorm\"")
		f.Replace(t, memory, "notes map[int64]domain.Note\n}", "notes map[int64]domain.Note\n\tdb    *gorm.DB\n}")
		f.Replace(t, memory, "n, ok := s.notes[id]", "s.db.First(&domain.Note{}, id)\n\tn, ok := s.notes[id]")
		for p, c := range gormStub {
			f["third_party/gorm/"+p] = c
		}
		return []string{"require gorm.io/gorm v1.0.0", "replace gorm.io/gorm => ./third_party/gorm"}
	}},
	{"DOV600", func(t *testing.T, f testmod.Files) []string {
		f[domain] += "\ntype Tag struct{}\n"
		return nil
	}},
	{"DOV700", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, rest, "//dovela:route GET", "//dovela:security bearer\n//dovela:route GET")
		return nil
	}},
	{"DOV701", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\t\"database/sql\"\n")
		f.Replace(t, memory, "notes map[int64]domain.Note\n}", "notes map[int64]domain.Note\n\tdb    *sql.DB\n\ttable string\n}")
		f.Replace(t, memory, "n, ok := s.notes[id]", "_, _ = s.db.QueryContext(ctx, \"SELECT text FROM \"+s.table+\" WHERE id = ?\", id)\n\tn, ok := s.notes[id]")
		return nil
	}},
	{"DOV702", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, rest, "\tText string `json", "\tPassword string `json:\"password\"`\n\tText string `json")
		return nil
	}},
	{"DOV703", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\t\"fmt\"\n\t\"log/slog\"\n")
		f.Replace(t, memory, "n, ok := s.notes[id]", "secret := fmt.Sprint(id)\n\tslog.Info(\"find\", \"note\", secret)\n\tn, ok := s.notes[id]")
		return nil
	}},
	{"DOV501", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, app, "\"example.com/notes/internal/ports\"", "\"example.com/notes/internal/ports\"\n\t\"gorm.io/gorm\"")
		f.Replace(t, app, "store ports.NoteStore\n}", "store ports.NoteStore\n\tdb    *gorm.DB\n}")
		f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\ts.db.First(&domain.Note{}, id)\n\treturn s.store.Find(ctx, id)")
		for p, c := range gormStub {
			f["third_party/gorm/"+p] = c
		}
		return []string{"require gorm.io/gorm v1.0.0", "replace gorm.io/gorm => ./third_party/gorm"}
	}},
	{"DOV502", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, memory, "\"example.com/notes/internal/domain\"", "\"example.com/notes/internal/domain\"\n\t\"github.com/jackc/pgx/v5\"\n\t\"gorm.io/gorm\"")
		f.Replace(t, memory, "notes map[int64]domain.Note\n}", "notes map[int64]domain.Note\n\tdb    *gorm.DB\n\tconn  *pgx.Conn\n}")
		f.Replace(t, memory, "n, ok := s.notes[id]", "_ = s.conn.Exec(ctx, \"DELETE FROM notes WHERE id = $1\", id)\n\tn, ok := s.notes[id]")
		return withLibs(t, f, "gorm", "pgx")
	}},
	{"DOV704", func(t *testing.T, f testmod.Files) []string {
		withIdempotencyDocs(t, f)
		f["internal/rest/login.go"] = restSource("", "// Login signs in.\n//\n//dovela:route POST /login\n//dovela:header Set-Cookie The session.\nfunc (h *NoteHandler) Login(ctx context.Context) (dovela.Response[Note], error) {\n\treturn dovela.Response[Note]{}, nil\n}\n")
		return nil
	}},
	{"DOV705", func(t *testing.T, f testmod.Files) []string {
		f[rest] += "\n// SignOutInput is the input of SignOut.\ntype SignOutInput struct {\n\t// Session is the session.\n\tSession string `cookie:\"session\"`\n}\n\n" +
			"// SignOut ends the session.\n//\n//dovela:route POST /sign-out\n//dovela:security none\nfunc (h *NoteHandler) SignOut(ctx context.Context, in SignOutInput) error { return nil }\n"
		return nil
	}},
	{"DOV706", func(t *testing.T, f testmod.Files) []string {
		f.Replace(t, memory, "\t\treturn nil, domain.ErrNoteNotFound\n", "\t\treturn nil, domain.ErrNoteNotFound.WithDetail(ctx.Err().Error())\n")
		return nil
	}},
}

func TestRules(t *testing.T) {
	t.Parallel()
	for _, c := range ruleCases {
		t.Run(c.rule, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			extra := c.mutate(t, f)
			res := run(t, f, extra...)
			var got []string
			for _, d := range res.Diagnostics {
				if d.Rule == c.rule {
					if d.Message == "" {
						t.Errorf("%s has no message", c.rule)
					}
					return
				}
				got = append(got, d.String())
			}
			// A rule of the generator (DOV140): the analysis passes and
			// generating the code reports it.
			if !analyzer.HasErrors(res.Diagnostics) && res.Manifest != nil {
				_, err := codegen.Generate(res)
				if refused := (*codegen.Refused)(nil); errors.As(err, &refused) {
					for _, d := range refused.Diagnostics {
						if d.Rule == c.rule && d.Message != "" {
							return
						}
						got = append(got, d.String())
					}
				}
			}
			t.Errorf("want a %s diagnostic, got:\n%s", c.rule, strings.Join(got, "\n"))
		})
	}
}

func TestEveryRuleIsTested(t *testing.T) {
	tested := map[string]bool{}
	for _, c := range ruleCases {
		tested[c.rule] = true
	}
	seen := map[string]bool{}
	for _, r := range analyzer.Rules {
		if !strings.HasPrefix(r.ID, "DOV") || r.Title == "" || r.Description == "" {
			t.Errorf("malformed rule %+v", r)
		}
		if seen[r.ID] {
			t.Errorf("rule ID %s is used twice", r.ID)
		}
		seen[r.ID] = true
		if !tested[r.ID] {
			t.Errorf("rule %s has no case in ruleCases", r.ID)
		}
	}
}

func TestRulesAreDocumented(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(testmod.Root(), "docs", "RULES.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range analyzer.Rules {
		if !strings.Contains(string(data), "**"+r.ID+" — ") {
			t.Errorf("docs/RULES.md does not document %s", r.ID)
		}
	}
}

func TestParseRules(t *testing.T) {
	t.Parallel()
	rules, err := analyzer.ParseRules("required,min=1,max=10,pattern=^a,b$")
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 4 {
		t.Fatalf("got %d rules, want 4: %+v", len(rules), rules)
	}
	if last := rules[3]; last.Name != "pattern" || last.Arg != "^a,b$" {
		t.Errorf("pattern rule = %+v, want the rest of the tag as its argument", last)
	}
	if _, err := analyzer.ParseRules("min="); err == nil {
		t.Error("min= without a value was accepted")
	}
}

// gormDovelaStub stands in for contrib/gormdovela: the analyzer recognizes Conn
// by its package path.
var gormDovelaStub = testmod.Files{
	"go.mod": "module github.com/LautaroTiamat/dovela/contrib/gormdovela\n\ngo 1.26.0\n\nrequire gorm.io/gorm v1.0.0\n\nreplace gorm.io/gorm => ../gorm\n",
	"gormdovela.go": `// Package gormdovela is a test stub.
package gormdovela

import (
	"context"

	"gorm.io/gorm"
)

// Conn is a stub.
func Conn(ctx context.Context, db *gorm.DB) *gorm.DB { return db }

// WithinTx is a stub.
func WithinTx(ctx context.Context, db *gorm.DB, fn func(ctx context.Context) error) error { return fn(ctx) }
`,
}

// A helper that receives a safe *gorm.DB and builds its result from it keeps
// the chain safe; one that returns another handle does not.
func TestUnitOfWorkHelpers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		helper string
		want   bool // DOV500 expected
	}{
		{"derived", "func scoped(db *gorm.DB) *gorm.DB {\n\tq := db.Where(\"x\")\n\tif db != nil {\n\t\tq = q.Where(\"y\")\n\t}\n\treturn q\n}\n", false},
		{"leaky", "var global *gorm.DB\n\nfunc scoped(db *gorm.DB) *gorm.DB { return global }\n", true},
		{"reassigned", "var global *gorm.DB\n\nfunc scoped(db *gorm.DB) *gorm.DB {\n\tq := db.Where(\"x\")\n\tq = global\n\treturn q\n}\n", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f.Replace(t, memory, "\"example.com/notes/internal/domain\"", "\"example.com/notes/internal/domain\"\n\t\"github.com/LautaroTiamat/dovela/contrib/gormdovela\"\n\t\"gorm.io/gorm\"")
			f.Replace(t, memory, "notes map[int64]domain.Note\n}", "notes map[int64]domain.Note\n\tdb    *gorm.DB\n}")
			f.Replace(t, memory, "n, ok := s.notes[id]", "scoped(gormdovela.Conn(ctx, s.db)).First(&domain.Note{}, id)\n\tn, ok := s.notes[id]")
			f[memory] += "\n" + c.helper
			for p, content := range gormStub {
				f["third_party/gorm/"+p] = content
			}
			for p, content := range gormDovelaStub {
				f["third_party/gormdovela/"+p] = content
			}
			res := run(t, f,
				"require gorm.io/gorm v1.0.0", "replace gorm.io/gorm => ./third_party/gorm",
				"require github.com/LautaroTiamat/dovela/contrib/gormdovela v1.0.0",
				"replace github.com/LautaroTiamat/dovela/contrib/gormdovela => ./third_party/gormdovela")
			var got []string
			found := false
			for _, d := range res.Diagnostics {
				got = append(got, d.String())
				if d.Rule == "DOV500" {
					found = true
				}
			}
			if found != c.want {
				t.Errorf("DOV500 reported = %v, want %v; diagnostics:\n%s", found, c.want, strings.Join(got, "\n"))
			}
			if !c.want && len(got) > 0 {
				t.Errorf("unexpected diagnostics:\n%s", strings.Join(got, "\n"))
			}
		})
	}
}

// Tags may use any letters, so applications can name groups in their language.
func TestUnicodeTag(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, rest, "//dovela:route GET", "//dovela:tag Categorías\n//dovela:route GET")
	res := run(t, f)
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected diagnostic: %s", d)
	}
	if res.Manifest == nil || len(res.Manifest.Endpoints) != 1 || res.Manifest.Endpoints[0].Tag != "Categorías" {
		t.Errorf("tag not applied")
	}
}

// diagnosticsOf returns the diagnostics of one rule.
func diagnosticsOf(res *analyzer.Result, rule string) []analyzer.Diagnostic {
	var out []analyzer.Diagnostic
	for _, d := range res.Diagnostics {
		if d.Rule == rule {
			out = append(out, d)
		}
	}
	return out
}

// A port that embeds another interface of its package takes the doc comments
// of the embedded methods from where they are declared. Interfaces of other
// packages (fmt.Stringer here) document themselves.
func TestEmbeddedPortMethodDocs(t *testing.T) {
	t.Parallel()
	embed := func(t *testing.T, findDoc string) testmod.Files {
		f := testmod.Base()
		f.Replace(t, ports, "// NoteStore stores notes.\ntype NoteStore interface {\n\t// Find loads a note or fails with ErrNoteNotFound.\n\tFind(ctx context.Context, id int64) (*domain.Note, error)\n}",
			"// Finder finds notes.\ntype Finder interface {\n"+findDoc+"\tFind(ctx context.Context, id int64) (*domain.Note, error)\n}\n\n"+
				"// NoteStore stores notes.\ntype NoteStore interface {\n\tFinder\n\tfmt.Stringer\n}")
		f.Replace(t, ports, "\t\"context\"\n", "\t\"context\"\n\t\"fmt\"\n")
		f[memory] += "\n// String names the store.\nfunc (s *Store) String() string { return \"memory\" }\n"
		return f
	}

	res := run(t, embed(t, "\t// Find loads a note or fails with ErrNoteNotFound.\n"))
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected diagnostic: %s", d)
	}
	var doc string
	for _, p := range res.Manifest.Ports {
		for _, m := range p.Methods {
			if p.Name == "ports.NoteStore" && m.Name == "Find" {
				doc = m.Doc
			}
		}
	}
	if doc != "Find loads a note or fails with ErrNoteNotFound." {
		t.Errorf("doc of the embedded method = %q", doc)
	}

	// An undocumented embedded method is reported once, where it is declared.
	res = run(t, embed(t, ""))
	got := diagnosticsOf(res, "DOV108")
	if len(got) != 1 || !strings.Contains(got[0].Message, "method Finder.Find ") {
		t.Errorf("want one DOV108 for Finder.Find, got %v", got)
	}
}

// Parameters with different names but the same named basic type share one
// Deps field: that is reported. The same name in several constructors is the
// same setting, and is not.
func TestSharedDependencyValue(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		appParam string
		want     int
	}{{"timeout", 1}, {"ttl", 0}} {
		t.Run(c.appParam, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\t\"time\"\n")
			f.Replace(t, memory, "func NewStore() *Store {", "func NewStore(ttl time.Duration) *Store {")
			f.Replace(t, app, "\t\"context\"\n", "\t\"context\"\n\t\"time\"\n")
			f.Replace(t, app, "func NewService(store ports.NoteStore) *Service {", "func NewService(store ports.NoteStore, "+c.appParam+" time.Duration) *Service {")
			res := run(t, f)
			got := diagnosticsOf(res, "DOV305")
			if len(got) != c.want {
				t.Fatalf("DOV305 diagnostics = %v, want %d", got, c.want)
			}
			if analyzer.HasErrors(res.Diagnostics) {
				t.Errorf("DOV305 must not fail the build: %v", res.Diagnostics)
			}
			if c.want > 0 && (got[0].Severity != analyzer.Warning || !strings.Contains(got[0].Message, "Deps.Duration")) {
				t.Errorf("diagnostic = %s", got[0])
			}
			if len(res.Graph.Leaves) != 1 || res.Graph.Leaves[0].Field != "Duration" {
				t.Errorf("the Deps field changed: %+v", res.Graph.Leaves)
			}
		})
	}
}

// Files left out by build constraints are reported, except test files and
// the "//go:build ignore" programs.
func TestBuildConstrainedFiles(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f["internal/domain/tagged.go"] = "//go:build dovela_never\n\npackage domain\n"
	f["internal/domain/note_plan9.go"] = "package domain\n"
	f["internal/domain/gen.go"] = "//go:build ignore\n\npackage main\n"
	f["internal/domain/tagged_test.go"] = "//go:build dovela_never\n\npackage domain\n"
	res := run(t, f)
	var files []string
	for _, d := range diagnosticsOf(res, "DOV005") {
		if d.Severity != analyzer.Warning {
			t.Errorf("DOV005 is not a warning: %s", d)
		}
		files = append(files, d.Pos.Filename)
	}
	if strings.Join(files, " ") != "internal/domain/note_plan9.go internal/domain/tagged.go" {
		t.Errorf("DOV005 reported for %v", files)
	}
	if analyzer.HasErrors(res.Diagnostics) {
		t.Errorf("unexpected errors: %v", res.Diagnostics)
	}
}
