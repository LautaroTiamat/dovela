package analyzer_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// expectRule runs the application and checks how many diagnostics of rule it
// gets, all of them warnings.
func expectRule(t *testing.T, f testmod.Files, rule string, want int, gomodExtra ...string) {
	t.Helper()
	res := run(t, f, gomodExtra...)
	got := diagnosticsOf(res, rule)
	var all []string
	for _, d := range res.Diagnostics {
		all = append(all, d.String())
		if d.Rule == rule && d.Severity != analyzer.Warning {
			t.Errorf("%s is an error, want a warning: %s", rule, d)
		}
		if d.Severity == analyzer.Error {
			t.Errorf("unexpected error: %s", d)
		}
	}
	if len(got) != want {
		t.Errorf("%d %s diagnostics, want %d; diagnostics:\n%s", len(got), rule, want, strings.Join(all, "\n"))
	}
}

// TestObjectAccess: bearer endpoints with path parameters must read the
// caller somewhere along their flow (DOV700).
func TestObjectAccess(t *testing.T) {
	t.Parallel()
	const bearer = "//dovela:security bearer\n//dovela:route GET"
	cases := []struct {
		name   string
		mutate func(t *testing.T, f testmod.Files)
		want   int
	}{
		{"bearer without caller", func(t *testing.T, f testmod.Files) {
			f.Replace(t, rest, "//dovela:route GET", bearer)
		}, 1},
		{"either scheme", func(t *testing.T, f testmod.Files) {
			f.Replace(t, rest, "//dovela:route GET", "//dovela:security apikey bearer\n//dovela:route GET")
		}, 1},
		{"api key only", func(t *testing.T, f testmod.Files) {}, 0},
		{"public", func(t *testing.T, f testmod.Files) {
			f.Replace(t, rest, "//dovela:route GET", "//dovela:security none\n//dovela:route GET")
		}, 0},
		{"no path parameter", func(t *testing.T, f testmod.Files) {
			f.Replace(t, rest, "//dovela:route GET", "//dovela:shared\n"+bearer)
			f[rest] += "\n// List lists notes.\n//\n//dovela:security bearer\n//dovela:route GET /notes\nfunc (h *NoteHandler) List(ctx context.Context) error { return nil }\n"
		}, 0},
		{"shared", func(t *testing.T, f testmod.Files) {
			f.Replace(t, rest, "//dovela:route GET", "//dovela:shared\n"+bearer)
		}, 0},
		{"handler reads the caller", func(t *testing.T, f testmod.Files) {
			f.Replace(t, rest, "//dovela:route GET", bearer)
			f.Replace(t, rest, "import (\n\t\"context\"\n", "import (\n\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela\"\n")
			f.Replace(t, rest, "n, err := h.notes.Note(ctx, in.ID)", "caller, _ := dovela.PrincipalFrom(ctx)\n\t_ = caller.Subject\n\tn, err := h.notes.Note(ctx, in.ID)")
		}, 0},
		{"adapter reads the caller", func(t *testing.T, f testmod.Files) {
			f.Replace(t, rest, "//dovela:route GET", bearer)
			f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela\"\n")
			f.Replace(t, memory, "n, ok := s.notes[id]", "if p, ok := dovela.PrincipalFrom(ctx); !ok || p.Subject == \"\" {\n\t\treturn nil, domain.ErrNoteNotFound\n\t}\n\tn, ok := s.notes[id]")
		}, 0},
		{"helper package reads the caller", func(t *testing.T, f testmod.Files) {
			f.Replace(t, rest, "//dovela:route GET", bearer)
			f["internal/auth/auth.go"] = "// Package auth reads the caller.\npackage auth\n\nimport (\n\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela\"\n)\n\n// Caller returns the subject of the caller.\nfunc Caller(ctx context.Context) string {\n\tp, _ := dovela.PrincipalFrom(ctx)\n\treturn p.Subject\n}\n"
			f.Replace(t, rest, "import (\n\t\"context\"\n", "import (\n\t\"context\"\n\n\t\"example.com/notes/internal/auth\"\n")
			f.Replace(t, rest, "n, err := h.notes.Note(ctx, in.ID)", "if auth.Caller(ctx) == \"\" {\n\t\treturn Note{}, nil\n\t}\n\tn, err := h.notes.Note(ctx, in.ID)")
		}, 0},
		// The same helper, called for nothing: its result is thrown away,
		// so it checks no one (v1.2.0 did not report this).
		{"helper package reads the caller for nothing", func(t *testing.T, f testmod.Files) {
			f.Replace(t, rest, "//dovela:route GET", bearer)
			f["internal/auth/auth.go"] = "// Package auth reads the caller.\npackage auth\n\nimport (\n\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela\"\n)\n\n// Caller returns the subject of the caller.\nfunc Caller(ctx context.Context) string {\n\tp, _ := dovela.PrincipalFrom(ctx)\n\treturn p.Subject\n}\n"
			f.Replace(t, rest, "import (\n\t\"context\"\n", "import (\n\t\"context\"\n\n\t\"example.com/notes/internal/auth\"\n")
			f.Replace(t, rest, "n, err := h.notes.Note(ctx, in.ID)", "_ = auth.Caller(ctx)\n\tn, err := h.notes.Note(ctx, in.ID)")
		}, 1},
		{"adapter of another package reads the caller", func(t *testing.T, f testmod.Files) {
			f.Replace(t, rest, "//dovela:route GET", bearer)
			f["internal/shared/shared.go"] = strings.NewReplacer("package memory", "package shared", "Package memory", "Package shared", "\t\"context\"\n", "\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela\"\n",
				"n, ok := s.notes[id]", "if p, ok := dovela.PrincipalFrom(ctx); !ok || p.Subject == \"\" {\n\t\treturn nil, domain.ErrNoteNotFound\n\t}\n\tn, ok := s.notes[id]").Replace(f[memory])
			f[memory] = "// Package memory wires the store.\npackage memory\n\nimport (\n\t\"example.com/notes/internal/ports\"\n\t\"example.com/notes/internal/shared\"\n)\n\n// NewStore returns a store.\nfunc NewStore() ports.NoteStore { return shared.NewStore() }\n"
		}, 0},
		{"helper package without Dovela", func(t *testing.T, f testmod.Files) {
			f.Replace(t, rest, "//dovela:route GET", bearer)
			f["internal/auth/auth.go"] = "// Package auth does not read the caller.\npackage auth\n\n// Caller returns nothing.\nfunc Caller() string { return \"\" }\n"
			f.Replace(t, rest, "import (\n\t\"context\"\n", "import (\n\t\"context\"\n\n\t\"example.com/notes/internal/auth\"\n")
			f.Replace(t, rest, "n, err := h.notes.Note(ctx, in.ID)", "_ = auth.Caller()\n\tn, err := h.notes.Note(ctx, in.ID)")
		}, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			c.mutate(t, f)
			expectRule(t, f, "DOV700", c.want)
		})
	}
}

// TestSQLText: SQL text built from values that are not constants is reported
// (DOV701); constants, placeholders, numbers and text the function receives
// are not.
func TestSQLText(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, doc, body string
		want            int
	}{
		{"constant", "", `_, _ = s.db.QueryContext(ctx, "SELECT text FROM notes WHERE text = ?", text)`, 0},
		{"concatenated parameter", "", `_, _ = s.db.ExecContext(ctx, "DELETE FROM notes WHERE text = '"+text+"'")`, 1},
		{"concatenated field", "", `_, _ = s.db.QueryContext(ctx, "SELECT text FROM "+s.table)`, 1},
		{"formatted parameter", "", "q := fmt.Sprintf(\"SELECT * FROM notes ORDER BY %s\", col)\n\t_, _ = s.db.QueryContext(ctx, q)", 1},
		{"formatted number", "", "q := fmt.Sprintf(\"SELECT * FROM notes LIMIT %d\", n)\n\t_, _ = s.db.QueryContext(ctx, q)", 0},
		{"optional filter", "", "q := \"SELECT * FROM notes WHERE 1=1\"\n\tvar args []any\n\tif text != \"\" {\n\t\tq += \" AND text = ?\"\n\t\targs = append(args, text)\n\t}\n\t_, _ = s.db.QueryContext(ctx, q, args...)", 0},
		{"appended parameter", "", "q := \"SELECT * FROM notes\"\n\tif col != \"\" {\n\t\tq += \" ORDER BY \" + col\n\t}\n\t_, _ = s.db.QueryContext(ctx, q)", 1},
		{"builder with a parameter", "", "var b strings.Builder\n\tb.WriteString(\"SELECT * FROM notes WHERE text = '\")\n\tb.WriteString(text)\n\t_, _ = s.db.QueryContext(ctx, b.String())", 1},
		{"builder with numbers", "", "var b strings.Builder\n\tfmt.Fprintf(&b, \"SELECT * FROM notes LIMIT %d\", n)\n\t_, _ = s.db.QueryContext(ctx, b.String())", 0},
		{"placeholders", "", "ph := make([]string, 0, n)\n\tfor i := 0; i < n; i++ {\n\t\tph = append(ph, \"$\"+strconv.Itoa(i+1))\n\t}\n\t_, _ = s.db.QueryContext(ctx, \"SELECT * FROM notes WHERE id IN (\"+strings.Join(ph, \",\")+\")\")", 0},
		{"joined parameters", "", "cols := []string{col, text}\n\t_, _ = s.db.QueryContext(ctx, \"SELECT \"+strings.Join(cols, \", \")+\" FROM notes\")", 1},
		{"received text", "", `_, _ = s.db.QueryContext(ctx, text)`, 0},
		{"prepared statement", "", "st, _ := s.db.PrepareContext(ctx, \"SELECT text FROM notes WHERE text = ?\")\n\t_, _ = st.QueryContext(ctx, text)", 0},
		{"query interface", "", "var q interface {\n\t\tQueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)\n\t} = s.db\n\t_, _ = q.QueryContext(ctx, \"SELECT \"+col)", 1},
		{"directive above", "", "// The column comes from an allowlist.\n\t//dovela:trustedsql\n\t_, _ = s.db.QueryContext(ctx, \"SELECT * FROM notes ORDER BY \"+col)", 0},
		{"directive first", "", "//dovela:trustedsql the column comes from an allowlist\n\t// of sortable columns.\n\t_, _ = s.db.QueryContext(ctx, \"SELECT * FROM notes ORDER BY \"+col)", 0},
		{"trailing directive", "", "_, _ = s.db.QueryContext(ctx, \"SELECT * FROM notes ORDER BY \"+col) //dovela:trustedsql", 0},
		{"directive of the line above", "", "_ = col //dovela:trustedsql\n\t_, _ = s.db.QueryContext(ctx, \"SELECT * FROM notes ORDER BY \"+col)", 1},
		{"function directive", "// search finds notes.\n//\n//dovela:trustedsql columns come from an allowlist\n", `_, _ = s.db.QueryContext(ctx, "SELECT * FROM notes ORDER BY "+col)`, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\t\"database/sql\"\n\t\"fmt\"\n\t\"strconv\"\n\t\"strings\"\n")
			f.Replace(t, memory, "notes map[int64]domain.Note\n}", "notes map[int64]domain.Note\n\tdb    *sql.DB\n\ttable string\n}")
			f[memory] += "\nvar (\n\t_ = fmt.Sprint\n\t_ = strconv.Itoa\n\t_ = strings.Join\n)\n\n" + c.doc +
				"func (s *Store) search(ctx context.Context, text, col string, n int) {\n\t" + c.body + "\n}\n"
			expectRule(t, f, "DOV701", c.want)
		})
	}
}

// TestSQLTextGorm: the GORM methods that copy a string into the SQL.
func TestSQLTextGorm(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		call string
		want int
	}{
		{`db.Where("text = ?", text)`, 0},
		{`db.Where("text = '" + text + "'")`, 1},
		{`db.Where(map[string]any{"text": text})`, 0},
	} {
		t.Run(c.call, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f.Replace(t, memory, "\"example.com/notes/internal/domain\"", "\"example.com/notes/internal/domain\"\n\t\"gorm.io/gorm\"")
			f[memory] += "\nfunc search(db *gorm.DB, text string) {\n\t" + c.call + "\n}\n"
			for p, content := range gormStub {
				f["third_party/gorm/"+p] = content
			}
			expectRule(t, f, "DOV701", c.want, "require gorm.io/gorm v1.0.0", "replace gorm.io/gorm => ./third_party/gorm")
		})
	}
}

// TestResponseSecrets: fields of response types named like secrets (DOV702).
func TestResponseSecrets(t *testing.T) {
	t.Parallel()
	const textField = "\tText string `json"
	cases := []struct {
		name, fields, extra string
		want                int
	}{
		{"password", "\tPassword string `json:\"password\"`\n", "", 1},
		{"json name only", "\tKey string `json:\"client_secret\"`\n", "", 1},
		{"hidden", "\tPassword string `json:\"-\"`\n", "", 0},
		{"not a secret", "\tPasswordChangedAt string `json:\"password_changed_at\"`\n\tTokenType string `json:\"token_type\"`\n\tNextPageToken string `json:\"next_page_token\"`\n", "", 0},
		{"boolean", "\tHasPassword bool `json:\"has_password\"`\n\tPassword bool `json:\"password\"`\n", "", 0},
		{"nested", "\tOwner *Owner `json:\"owner\"`\n", "\n// Owner owns notes.\ntype Owner struct {\n\tAPIKey string `json:\"api_key\"`\n}\n", 1},
		{"slice", "\tTags []Tag `json:\"tags\"`\n", "\n// Tag labels a note.\ntype Tag struct {\n\tSecret []byte\n}\n", 1},
		{"embedded", "\tCreds\n", "\n// Creds are credentials.\ntype Creds struct {\n\tAccessToken string `json:\"access_token\"`\n\tPIN int\n}\n", 2},
		{"public above", "\t// Token is the session token.\n\t//dovela:public\n\tToken string `json:\"token\"`\n", "", 0},
		{"public trailing", "\tToken string `json:\"token\"` //dovela:public\n", "", 0},
		{"encodes itself", "\tPassword Hidden `json:\"password\"`\n", "\n// Hidden never shows its value.\ntype Hidden string\n\n// MarshalText hides the value.\nfunc (Hidden) MarshalText() ([]byte, error) { return []byte(\"***\"), nil }\n", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f.Replace(t, rest, textField, c.fields+textField)
			f[rest] += c.extra
			expectRule(t, f, "DOV702", c.want)
		})
	}
	t.Run("several endpoints", func(t *testing.T) {
		t.Parallel()
		f := fresh(t, "")
		f.Replace(t, rest, textField, "\tPassword string `json:\"password\"`\n"+textField)
		expectRule(t, f, "DOV702", 1) // reported once, at the field
	})
}

// TestLogSecrets: log calls with values named like secrets (DOV703).
func TestLogSecrets(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, body string
		want       int
	}{
		{"key", `slog.Info("login", "password", v)`, 1},
		{"redacted", "_ = v\n\tslog.Info(\"login\", \"password\", \"***\")", 0},
		{"variable", "token := v\n\tlog.Printf(\"login %s\", token)", 1},
		{"attribute", `slog.Info("login", slog.String("api_key", v))`, 1},
		{"logger method", `slog.Default().InfoContext(ctx, "login", "x-api-key", v)`, 1},
		{"field", "req := struct{ Password string }{Password: v}\n\tlog.Println(req.Password)", 1},
		{"key and variable", "secret := v\n\tslog.Warn(\"login\", \"secret\", secret)", 1},
		{"message", `slog.Info("password changed", "user", v)`, 0},
		{"boolean", "hasPassword := v != \"\"\n\tslog.Info(\"login\", \"password\", hasPassword)", 0},
		{"pagination", "nextPageToken := v\n\tslog.Info(\"page\", \"next\", nextPageToken)", 0},
		{"log valuer", `slog.Info("login", "password", Redacted(v))`, 0},
		{"standard output", "password := v\n\tfmt.Println(password)", 1},
		{"not a log", "password := v\n\t_ = fmt.Sprintf(\"%s\", password)", 0},
		{"directive", "//dovela:logsafe it is a fingerprint\n\tslog.Info(\"login\", \"token\", v)", 0},
		{"trailing directive", `slog.Info("login", "token", v) //dovela:logsafe`, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\t\"fmt\"\n\t\"log\"\n\t\"log/slog\"\n")
			f.Replace(t, memory, "n, ok := s.notes[id]", "v := fmt.Sprint(id)\n\t"+c.body+"\n\tn, ok := s.notes[id]")
			f[memory] += "\nvar (\n\t_ = log.Println\n\t_ = slog.Info\n)\n\n// Redacted logs as ***.\ntype Redacted string\n\n// LogValue hides the value.\nfunc (Redacted) LogValue() slog.Value { return slog.StringValue(\"***\") }\n"
			expectRule(t, f, "DOV703", c.want)
		})
	}
}

// TestDirectiveAboveIfHeader: a directive on the line above an if, a switch
// or a for covers the calls in its header, and only those.
func TestDirectiveAboveIfHeader(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, rule, body string
		want             int
	}{
		{"trustedsql above if", "DOV701", "//dovela:trustedsql the column comes from an allowlist\n\tif _, err := s.db.QueryContext(ctx, \"SELECT * FROM notes ORDER BY \"+col); err != nil {\n\t\treturn\n\t}", 0},
		{"trustedsql above a multi-line if", "DOV701", "//dovela:trustedsql the columns come from an allowlist\n\tif _, err := s.db.QueryContext(ctx,\n\t\t\"SELECT \"+col+\" FROM notes ORDER BY \"+col,\n\t); err != nil {\n\t\treturn\n\t}", 0},
		{"trustedsql above switch", "DOV701", "//dovela:trustedsql the column comes from an allowlist\n\tswitch _, err := s.db.QueryContext(ctx, \"SELECT * FROM notes ORDER BY \"+col); {\n\tcase err != nil:\n\t\treturn\n\t}", 0},
		{"trustedsql above for", "DOV701", "//dovela:trustedsql the column comes from an allowlist\n\tfor _, err := s.db.QueryContext(ctx, \"SELECT * FROM notes ORDER BY \"+col); err != nil; {\n\t\treturn\n\t}", 0},
		{"without the directive", "DOV701", "if _, err := s.db.QueryContext(ctx, \"SELECT * FROM notes ORDER BY \"+col); err != nil {\n\t\treturn\n\t}", 1},
		{"logsafe above if", "DOV703", "//dovela:logsafe it is a fingerprint\n\tif token := text; token != \"\" {\n\t\tslog.Info(\"login\", \"token\", token)\n\t}", 1},
		{"logsafe above if header", "DOV703", "//dovela:logsafe it is a fingerprint\n\tif slog.Info(\"login\", \"token\", text); text != \"\" {\n\t\treturn\n\t}", 0},
		{"body not covered", "DOV701", "//dovela:trustedsql the column comes from an allowlist\n\tif col != \"\" {\n\t\t_, _ = s.db.QueryContext(ctx, \"SELECT * FROM notes ORDER BY \"+col)\n\t}", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\t\"database/sql\"\n\t\"log/slog\"\n")
			f.Replace(t, memory, "notes map[int64]domain.Note\n}", "notes map[int64]domain.Note\n\tdb    *sql.DB\n}")
			f[memory] += "\nvar _ = slog.Info\n\nfunc (s *Store) search(ctx context.Context, text, col string) {\n\t" + c.body + "\n}\n"
			expectRule(t, f, c.rule, c.want)
		})
	}
}

// TestSQLHelperIsFollowed: a helper of the layers that returns SQL text is
// followed as if its body were written at the call: what it concatenates
// must be safe at the call.
func TestSQLHelperIsFollowed(t *testing.T) {
	t.Parallel()
	const helpers = `
func where(c string) string { return "WHERE " + c }

func same(c string) string { return c }

func constant(desc bool) string {
	if desc {
		return "ORDER BY id DESC"
	}
	return "ORDER BY id"
}

func (s *Store) from() string { return "SELECT * FROM " + s.table }

// trusted builds the text from an allowlist.
//
//dovela:trustedsql the column is one of sortColumns
func trusted(c string) string { return "ORDER BY " + c }

func filter(c string) (string, []any) { return "WHERE " + c + " = ?", nil }

func returnTrusted(c string) string {
	return "ORDER BY " + c //dovela:trustedsql the column is checked by the caller
}

func named(c string) (q string) {
	q = "WHERE " + c
	return
}

func namedOrder(desc bool) (q string, args []any) {
	q = "ORDER BY id"
	if desc {
		q += " DESC"
	}
	return
}

func namedTrusted(c string) (q string) {
	q = "ORDER BY " + c
	return //dovela:trustedsql the column is checked by the caller
}

func addFilter(q, c string) string {
	q += " AND " + c + " = ?"
	return q
}

func order(c string) string {
	c = "ORDER BY " + c
	return c
}

func limit(q string) string {
	q += " LIMIT 10"
	return q
}

func limitAssign(q string) string {
	q = q + " LIMIT 10"
	return q
}

func limitSprintf(q string, n int) string {
	q = fmt.Sprintf("%s LIMIT %d", q, n)
	return q
}

func wrap(q string) string {
	q = "SELECT * FROM (" + q + ") sub"
	return q
}

func addAssign(q, c string) string {
	q = q + " AND " + c + " = ?"
	return q
}

func (s *Store) orderBy(c string) string { return "ORDER BY " + c }

func (s *Store) orderRe(c string) string {
	c = "ORDER BY " + c
	return c
}
`
	cases := []struct {
		name, body string
		want       int
	}{
		{"plain argument", "q := where(col)\n\t_, _ = s.db.QueryContext(ctx, q)", 1},
		{"argument inline", `_, _ = s.db.QueryContext(ctx, "SELECT * FROM notes "+where(col))`, 1},
		{"constant argument", "_, _ = s.db.QueryContext(ctx, \"SELECT * FROM notes \"+where(\"id = 1\"))", 0},
		{"constant result", "_, _ = s.db.QueryContext(ctx, \"SELECT * FROM notes \"+constant(text != \"\"))", 0},
		{"field in the helper", "_, _ = s.db.QueryContext(ctx, s.from())", 1},
		{"trusted helper", "_, _ = s.db.QueryContext(ctx, \"SELECT * FROM notes \"+trusted(col))", 0},
		{"trusted return", "_, _ = s.db.QueryContext(ctx, \"SELECT * FROM notes \"+returnTrusted(col))", 0},
		{"argument built in the caller", "_, _ = s.db.QueryContext(ctx, same(\"SELECT * FROM \"+col))", 1},
		{"received text through a helper", "_, _ = s.db.QueryContext(ctx, same(text))", 0},
		{"first of two results", "q, args := filter(col)\n\t_, _ = s.db.QueryContext(ctx, \"SELECT * FROM notes \"+q, args...)", 1},
		{"first of two results, constant", "q, args := filter(\"id\")\n\t_, _ = s.db.QueryContext(ctx, \"SELECT * FROM notes \"+q, args...)", 0},
		{"directive at the call", "//dovela:trustedsql the column comes from an allowlist\n\t_, _ = s.db.QueryContext(ctx, \"SELECT * FROM notes \"+where(col))", 0},
		{"bare return", `_, _ = s.db.QueryContext(ctx, "SELECT * FROM notes "+named(col))`, 1},
		{"bare return, constant argument", `_, _ = s.db.QueryContext(ctx, "SELECT * FROM notes "+named("id = 1"))`, 0},
		{"bare return, constant parts", "q, _ := namedOrder(text != \"\")\n\t_, _ = s.db.QueryContext(ctx, \"SELECT * FROM notes \"+q)", 0},
		{"bare return, trusted", `_, _ = s.db.QueryContext(ctx, "SELECT * FROM notes "+namedTrusted(col))`, 0},
		{"parameter added to", "_, _ = s.db.QueryContext(ctx, addFilter(\"SELECT * FROM notes WHERE 1=1\", col))", 1},
		{"parameter added to, assigned", "q := addFilter(\"SELECT * FROM notes WHERE 1=1\", col)\n\t_, _ = s.db.QueryContext(ctx, q)", 1},
		{"parameter added to, constant", "q := addFilter(\"SELECT * FROM notes WHERE 1=1\", \"title\")\n\t_, _ = s.db.QueryContext(ctx, q)", 0},
		{"parameter reassigned", "q := order(col)\n\t_, _ = s.db.QueryContext(ctx, q)", 1},
		{"parameter reassigned, constant", "q := order(\"id\")\n\t_, _ = s.db.QueryContext(ctx, q)", 0},
		{"received text with a constant added", "_, _ = s.db.QueryContext(ctx, limit(text))", 0},
		{"parameter of the caller added to", "text += \" AND \" + col\n\t_, _ = s.db.QueryContext(ctx, text)", 1},
		{"parameter of the caller reassigned", "text = \"SELECT * FROM notes WHERE c = '\" + col + \"'\"\n\t_, _ = s.db.QueryContext(ctx, text)", 1},
		{"parameter of the caller, constant added", "text += \" AND id = ?\"\n\t_, _ = s.db.QueryContext(ctx, text)", 0},
		{"parameter of the caller, constant assigned after it", "text = text + \" LIMIT 100\"\n\t_, _ = s.db.QueryContext(ctx, text)", 0},
		{"parameter of the caller, formatted with a number", "text = fmt.Sprintf(\"%s LIMIT %d\", text, len(col))\n\t_, _ = s.db.QueryContext(ctx, text)", 0},
		{"parameter of the caller, column assigned after it", "text = text + \" AND \" + col\n\t_, _ = s.db.QueryContext(ctx, text)", 1},
		{"parameter of the caller, column formatted after it", "text = fmt.Sprintf(\"%s AND %s = ?\", text, col)\n\t_, _ = s.db.QueryContext(ctx, text)", 1},
		{"received text, constant assigned after it in a helper", "_, _ = s.db.QueryContext(ctx, limitAssign(text))", 0},
		{"received text, formatted with a number in a helper", "_, _ = s.db.QueryContext(ctx, limitSprintf(text, 3))", 0},
		{"received text wrapped in a helper", "_, _ = s.db.QueryContext(ctx, wrap(text))", 1},
		{"local variable, constant assigned after it", "q := text\n\tq = q + \" LIMIT 10\"\n\t_, _ = s.db.QueryContext(ctx, q)", 0},
		{"local variable, column assigned after it", "q := \"SELECT * FROM notes WHERE 1=1\"\n\tq = q + \" AND \" + col + \" = ?\"\n\t_, _ = s.db.QueryContext(ctx, q)", 1},
		{"parameter of the caller, constant assigned before it", "col = \"SELECT * FROM notes ORDER BY \" + col\n\t_, _ = s.db.QueryContext(ctx, col)", 1},
		{"built text wrapped in a helper", "_, _ = s.db.QueryContext(ctx, wrap(\"SELECT * FROM notes WHERE c = '\"+col+\"'\"))", 1},
		{"parameter assigned with a column in a helper", "_, _ = s.db.QueryContext(ctx, addAssign(text, col))", 1},
		{"parameter assigned with a constant in a helper", "_, _ = s.db.QueryContext(ctx, addAssign(text, \"title\"))", 0},
		{"method expression, constant", "_, _ = s.db.QueryContext(ctx, \"SELECT * FROM notes \"+(*Store).orderBy(s, \"id\"))", 0},
		{"method expression, column", "_, _ = s.db.QueryContext(ctx, \"SELECT * FROM notes \"+(*Store).orderBy(s, col))", 1},
		{"method expression, reassigned, constant", "_, _ = s.db.QueryContext(ctx, (*Store).orderRe(s, \"id\"))", 0},
		{"method expression, reassigned, column", "_, _ = s.db.QueryContext(ctx, (*Store).orderRe(s, col))", 1},
		{"method value, reassigned, constant", "_, _ = s.db.QueryContext(ctx, s.orderRe(\"id\"))", 0},
		{"comma ok from a constant table", "sorts := map[string]string{\"id\": \"id\", \"title\": \"title\"}\n\tc, ok := sorts[col]\n\tif !ok {\n\t\treturn\n\t}\n\t_, _ = s.db.QueryContext(ctx, \"SELECT * FROM notes ORDER BY \"+c)", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\t\"database/sql\"\n\t\"fmt\"\n")
			f.Replace(t, memory, "notes map[int64]domain.Note\n}", "notes map[int64]domain.Note\n\tdb    *sql.DB\n\ttable string\n}")
			f[memory] += helpers + "\nfunc (s *Store) search(ctx context.Context, text, col string) {\n\t" + c.body + "\n}\n"
			expectRule(t, f, "DOV701", c.want)
		})
	}
}

// sinkApp returns the base application with the stub libraries imported by
// the in-memory adapter, where the statements of a batch are written.
func sinkApp(t *testing.T) (testmod.Files, []string) {
	t.Helper()
	f := testmod.Base()
	f.Replace(t, memory, "\t\"context\"\n\n\t\"example.com/notes/internal/domain\"\n", `	"context"
	"strconv"

	"example.com/notes/internal/domain"
	"github.com/doug-martin/goqu/v9"
	"github.com/jackc/pgx/v5"
	"github.com/jmoiron/sqlx"
	sq "github.com/Masterminds/squirrel"
	"gorm.io/gorm"
`)
	f[memory] += `
var (
	_ = strconv.Itoa
	_ = goqu.L
	_ = sq.Expr
	_ = gorm.Expr
	_ = sqlx.In
	_ *pgx.Batch
)

type filter struct {
	ID   string
	Sort string
}

type noteKey string

type kind int
`
	return f, withLibs(t, f, "gorm", "sqlx", "pgx", "squirrel", "goqu")
}

// TestSQLTextBuilders: the calls that only build a statement (query
// builders, gorm.Expr, the package functions of sqlx, a pgx batch) and the
// GORM inline conditions are checked like the calls that run one (DOV701).
func TestSQLTextBuilders(t *testing.T) {
	t.Parallel()
	const (
		params = "ctx context.Context, db *gorm.DB, g gorm.Interface[domain.Note], x *sqlx.DB, b *pgx.Batch, c *pgx.Conn, in filter, text, col, id string, key noteKey, ids []string, n int, k kind, anything any"
		built  = "is built from values that are not constants"
		cond   = "as a condition runs as SQL"
	)
	cases := []stmtCase{
		// GORM: the generics API, gorm.Expr and the methods of v1.2.0.
		{"gorm generics Exec, built", `_ = g.Exec(ctx, "DELETE FROM notes WHERE text = '"+text+"'")`, 1, "passed to gorm.Interface[domain.Note].Exec " + built, ""},
		{"gorm generics Exec, placeholder", `_ = g.Exec(ctx, "DELETE FROM notes WHERE text = ?", text)`, 0, "", ""},
		{"gorm generics Where, built", `_ = g.Where("text = '" + text + "'")`, 1, built, ""},
		{"gorm generics First", `_, _ = g.First(ctx)`, 0, "", ""},
		{"gorm generics Delete", `_, _ = g.Delete(ctx)`, 0, "", ""},
		{"gorm Expr, built", `_ = gorm.Expr("version + " + text)`, 1, "passed to gorm.Expr " + built, ""},
		{"gorm Expr, placeholder", `_ = gorm.Expr("version + ?", text)`, 0, "", ""},
		{"gorm Exec, built", `db.Exec("DELETE FROM notes WHERE text = '" + text + "'")`, 1, "passed to (*gorm.DB).Exec " + built, ""},

		// GORM inline conditions: a string in this place is SQL.
		{"condition, built", `db.First(&domain.Note{}, "text = '"+text+"'")`, 1, "passed to (*gorm.DB).First " + built, "keep the SQL constant"},
		{"condition, parameter", `db.First(&domain.Note{}, id)`, 1, "the string passed to (*gorm.DB).First " + cond, `as in First(&u, "id = ?", id)`},
		{"condition, field", `db.First(&domain.Note{}, in.ID)`, 1, cond, ""},
		{"condition, Take", `db.Take(&domain.Note{}, id)`, 1, "(*gorm.DB).Take " + cond, ""},
		{"condition, Last", `db.Last(&domain.Note{}, id)`, 1, "(*gorm.DB).Last " + cond, ""},
		{"condition, Find", `db.Find(&[]domain.Note{}, id)`, 1, "(*gorm.DB).Find " + cond, ""},
		{"condition, Delete", `db.Delete(&domain.Note{}, id)`, 1, "(*gorm.DB).Delete " + cond, ""},
		{"condition, FirstOrInit", `db.FirstOrInit(&domain.Note{}, id)`, 1, "(*gorm.DB).FirstOrInit " + cond, ""},
		{"condition, FirstOrCreate", `db.FirstOrCreate(&domain.Note{}, id)`, 1, "(*gorm.DB).FirstOrCreate " + cond, ""},
		{"condition, result of a call", `db.First(&domain.Note{}, strconv.Quote(id))`, 1, cond, ""},
		{"condition, integer", `db.First(&domain.Note{}, n)`, 0, "", ""},
		{"condition, named integer", `db.First(&domain.Note{}, k)`, 0, "", ""},
		{"condition, named string", `db.First(&domain.Note{}, key)`, 0, "", ""},
		{"condition, list of strings", `db.First(&domain.Note{}, ids)`, 0, "", ""},
		{"condition, placeholder", `db.First(&domain.Note{}, "id = ?", id)`, 0, "", ""},
		{"condition, constant", `db.First(&domain.Note{}, "id = 1")`, 0, "", ""},
		{"condition, local constants", "where := \"done = 0\"\n\tif n > 0 {\n\t\twhere = \"done = 1\"\n\t}\n\tdb.First(&domain.Note{}, where)", 0, "", ""},
		{"condition, number as text", `db.First(&domain.Note{}, strconv.Itoa(n))`, 0, "", ""},
		{"condition, spread", "conds := []any{id}\n\tdb.First(&domain.Note{}, conds...)", 0, "", ""},
		{"condition, directive", "//dovela:trustedsql the caller checks that the key is a number\n\tdb.First(&domain.Note{}, id)", 0, "", ""},
		{"condition, trailing directive", `db.First(&domain.Note{}, id) //dovela:trustedsql the caller checks the key`, 0, "", ""},
		{"condition, Preload", `db.Preload("Tags", id)`, 1, "the string passed to (*gorm.DB).Preload " + cond, ""},
		{"condition, Preload, built", `db.Preload("Tags", "name = '"+text+"'")`, 1, "passed to (*gorm.DB).Preload " + built, ""},
		{"condition, Preload, placeholder", `db.Preload("Tags", "name = ?", text)`, 0, "", ""},
		{"condition, Preload, name only", `db.Preload("Tags_" + col)`, 0, "", ""},

		// The text of a condition with its values is checked like any other
		// SQL text: only what the function builds is reported.
		{"condition with values, received text", `db.First(&domain.Note{}, in.Sort, text)`, 0, "", ""},
		{"condition with values, parameter", `db.Find(&[]domain.Note{}, col, text)`, 0, "", ""},
		{"condition with values, built", `db.First(&domain.Note{}, "text = '"+text+"' AND id = ?", n)`, 1, "passed to (*gorm.DB).First " + built, "keep the SQL constant"},
		{"condition with values, named string", `db.First(&domain.Note{}, key, text)`, 0, "", ""},

		// A string inside a value of an empty interface type.
		{"condition, string converted to any", `db.First(&domain.Note{}, any(id))`, 1, "the string passed to (*gorm.DB).First " + cond, ""},
		{"condition, string in a variable of type any", "var value any = id\n\tdb.First(&domain.Note{}, value)", 1, cond, ""},
		{"condition, built string in a variable of type any", "var value any\n\tvalue = \"id = \" + id\n\tdb.First(&domain.Note{}, value)", 1, built, ""},
		{"condition, number in a variable of type any", "var value any = n\n\tdb.First(&domain.Note{}, value)", 0, "", ""},
		{"condition, named string converted to any", `db.First(&domain.Note{}, any(key))`, 0, "", ""},
		{"condition, constant in a variable of type any", "var value any = \"done = 0\"\n\tdb.First(&domain.Note{}, value)", 0, "", ""},
		{"condition, parameter of type any", `db.First(&domain.Note{}, anything)`, 0, "", ""},

		// Methods called as method expressions.
		{"method expression, sqlx Get", `_ = (*sqlx.DB).Get(x, &n, "SELECT count(*) FROM "+col)`, 1, "passed to (*sqlx.DB).Get " + built, ""},
		{"method expression, pgx Exec", `_ = (*pgx.Conn).Exec(c, ctx, "DELETE FROM "+col)`, 1, "passed to (*pgx.Conn).Exec " + built, ""},
		{"method expression, placeholder", `_ = (*sqlx.DB).Get(x, &n, "SELECT count(*) FROM notes WHERE text = ?", "a"+text)`, 0, "", ""},
		{"method expression, constant", `_ = (*pgx.Conn).Exec(c, ctx, "DELETE FROM notes")`, 0, "", ""},

		// pgx.
		{"pgx Queue, built", `b.Queue("SELECT * FROM notes ORDER BY " + col)`, 1, "passed to (*pgx.Batch).Queue " + built, ""},
		{"pgx Queue, placeholder", `b.Queue("SELECT * FROM notes WHERE text = $1", text)`, 0, "", ""},
		{"pgx Queue, constant", `b.Queue("SELECT 1")`, 0, "", ""},
		{"pgx Queue, argument that is not text", `b.Queue("SELECT * FROM notes WHERE id = ANY($1)", []string{"a" + text})`, 0, "", ""},
		{"pgx Prepare, built SQL", `_ = c.Prepare(ctx, "notes", "SELECT * FROM notes ORDER BY "+col)`, 1, "passed to (*pgx.Conn).Prepare " + built, ""},
		{"pgx Prepare, built name", `_ = c.Prepare(ctx, "notes_"+col, "SELECT 1")`, 0, "", ""},
		{"pgx Exec, built", `_ = c.Exec(ctx, "DELETE FROM notes WHERE text = '"+text+"'")`, 1, built, ""},

		// sqlx: the package functions, and the methods that only bind.
		{"sqlx Get", `_ = sqlx.Get(x, &n, "SELECT count(*) FROM "+col)`, 1, "passed to sqlx.Get " + built, ""},
		{"sqlx GetContext", `_ = sqlx.GetContext(ctx, x, &n, "SELECT count(*) FROM "+col)`, 1, "sqlx.GetContext", ""},
		{"sqlx Select", `_ = sqlx.Select(x, &ids, "SELECT text FROM "+col)`, 1, "sqlx.Select", ""},
		{"sqlx SelectContext", `_ = sqlx.SelectContext(ctx, x, &ids, "SELECT text FROM "+col)`, 1, "sqlx.SelectContext", ""},
		{"sqlx NamedExec", `_ = sqlx.NamedExec(x, "DELETE FROM "+col+" WHERE id = :id", in)`, 1, "sqlx.NamedExec", ""},
		{"sqlx NamedExecContext", `_ = sqlx.NamedExecContext(ctx, x, "DELETE FROM "+col+" WHERE id = :id", in)`, 1, "sqlx.NamedExecContext", ""},
		{"sqlx NamedQuery", `_ = sqlx.NamedQuery(x, "SELECT * FROM "+col+" WHERE id = :id", in)`, 1, "sqlx.NamedQuery", ""},
		{"sqlx NamedQueryContext", `_ = sqlx.NamedQueryContext(ctx, x, "SELECT * FROM "+col+" WHERE id = :id", in)`, 1, "sqlx.NamedQueryContext", ""},
		{"sqlx MustExec", `sqlx.MustExec(x, "DELETE FROM "+col)`, 1, "sqlx.MustExec", ""},
		{"sqlx MustExecContext", `sqlx.MustExecContext(ctx, x, "DELETE FROM "+col)`, 1, "sqlx.MustExecContext", ""},
		{"sqlx In", `_, _, _ = sqlx.In("SELECT * FROM "+col+" WHERE id IN (?)", ids)`, 1, "sqlx.In", ""},
		{"sqlx Named", `_, _, _ = sqlx.Named("SELECT * FROM "+col+" WHERE id = :id", in)`, 1, "sqlx.Named", ""},
		{"sqlx Rebind", `_ = sqlx.Rebind(1, "SELECT * FROM "+col+" WHERE id = ?")`, 1, "sqlx.Rebind", ""},
		{"sqlx Preparex", `_ = sqlx.Preparex(x, "SELECT * FROM "+col)`, 1, "passed to sqlx.Preparex " + built, ""},
		{"sqlx PreparexContext", `_ = sqlx.PreparexContext(ctx, x, "SELECT * FROM "+col)`, 1, "sqlx.PreparexContext", ""},
		{"sqlx BindNamed", `_, _, _ = sqlx.BindNamed(1, "SELECT * FROM "+col+" WHERE id = :id", in)`, 1, "passed to sqlx.BindNamed " + built, ""},
		{"sqlx method Rebind", `_ = x.Rebind("SELECT * FROM " + col + " WHERE id = ?")`, 1, "(*sqlx.DB).Rebind", ""},
		{"sqlx method BindNamed", `_, _, _ = x.BindNamed("SELECT * FROM "+col+" WHERE id = :id", in)`, 1, "(*sqlx.DB).BindNamed", ""},
		{"sqlx method Get", `_ = x.Get(&n, "SELECT count(*) FROM "+col)`, 1, "(*sqlx.DB).Get", ""},
		{"sqlx Get, placeholder", `_ = sqlx.Get(x, &n, "SELECT count(*) FROM notes WHERE text = ?", "a"+text)`, 0, "", ""},
		{"sqlx In, constant", `_, _, _ = sqlx.In("SELECT * FROM notes WHERE id IN (?)", ids)`, 0, "", ""},
		{"sqlx NamedExec, argument that is not text", `_ = sqlx.NamedExec(x, "DELETE FROM notes WHERE id = :id", map[string]any{"id": "a" + text})`, 0, "", ""},

		// squirrel: every argument of some calls, the first one of others.
		{"squirrel Select", `_ = sq.Select("id_"+col, "text_"+col)`, 2, "passed to squirrel.Select " + built, ""},
		{"squirrel Columns", `_ = sq.Select("id").Columns("id", "c_"+col)`, 1, "squirrel.Builder.Columns", ""},
		{"squirrel OrderBy", `_ = sq.Select("id").OrderBy(col + " DESC")`, 1, "squirrel.Builder.OrderBy", ""},
		{"squirrel GroupBy", `_ = sq.Select("id").GroupBy("g_" + col)`, 1, "squirrel.Builder.GroupBy", ""},
		{"squirrel Options", `_ = sq.Select("id").Options("SQL_" + col)`, 1, "squirrel.Builder.Options", ""},
		{"squirrel ConcatExpr", `_ = sq.ConcatExpr("COALESCE(", "c_"+col, ")")`, 1, "squirrel.ConcatExpr", ""},
		{"squirrel Expr", `_ = sq.Expr("text = '" + text + "'")`, 1, "squirrel.Expr", ""},
		{"squirrel Insert", `_ = sq.Insert("notes_" + col)`, 1, "squirrel.Insert", ""},
		{"squirrel Replace", `_ = sq.Replace("notes_" + col)`, 1, "squirrel.Replace", ""},
		{"squirrel Update", `_ = sq.Update("notes_" + col)`, 1, "squirrel.Update", ""},
		{"squirrel Delete", `_ = sq.Delete("notes_" + col)`, 1, "squirrel.Delete", ""},
		{"squirrel From", `_ = sq.Select("id").From("notes_" + col)`, 1, "squirrel.Builder.From", ""},
		{"squirrel Into", `_ = sq.Insert("").Into("notes_" + col)`, 1, "squirrel.Builder.Into", ""},
		{"squirrel Table", `_ = sq.Update("").Table("notes_" + col)`, 1, "squirrel.Builder.Table", ""},
		{"squirrel Join", `_ = sq.Select("id").Join("tags ON " + col)`, 1, "squirrel.Builder.Join", ""},
		{"squirrel LeftJoin", `_ = sq.Select("id").LeftJoin("tags ON " + col)`, 1, "squirrel.Builder.LeftJoin", ""},
		{"squirrel RightJoin", `_ = sq.Select("id").RightJoin("tags ON " + col)`, 1, "squirrel.Builder.RightJoin", ""},
		{"squirrel InnerJoin", `_ = sq.Select("id").InnerJoin("tags ON " + col)`, 1, "squirrel.Builder.InnerJoin", ""},
		{"squirrel CrossJoin", `_ = sq.Select("id").CrossJoin("tags_" + col)`, 1, "squirrel.Builder.CrossJoin", ""},
		{"squirrel JoinClause", `_ = sq.Select("id").JoinClause("JOIN tags ON " + col)`, 1, "squirrel.Builder.JoinClause", ""},
		{"squirrel Where", `_ = sq.Select("id").Where("text = '" + text + "'")`, 1, "squirrel.Builder.Where", ""},
		{"squirrel Having", `_ = sq.Select("id").Having("count(*) > " + text)`, 1, "squirrel.Builder.Having", ""},
		{"squirrel Column", `_ = sq.Select("id").Column("c_" + col)`, 1, "squirrel.Builder.Column", ""},
		{"squirrel OrderByClause", `_ = sq.Select("id").OrderByClause(col + " DESC")`, 1, "squirrel.Builder.OrderByClause", ""},
		{"squirrel Prefix", `_ = sq.Select("id").Prefix("WITH " + text)`, 1, "squirrel.Builder.Prefix", ""},
		{"squirrel Suffix", `_ = sq.Select("id").Suffix("RETURNING " + col)`, 1, "squirrel.Builder.Suffix", ""},
		{"squirrel Set", `_ = sq.Update("notes").Set("c_"+col, text)`, 1, "squirrel.Builder.Set", ""},
		{"squirrel Case", `_ = sq.Case("c_" + col)`, 1, "passed to squirrel.Case " + built, ""},
		{"squirrel When, condition", `_ = sq.Case().When("text = '"+text+"'", "1")`, 1, "squirrel.CaseBuilder.When", ""},
		{"squirrel When, value", `_ = sq.Case().When("done = 1", "'"+text+"'")`, 1, "squirrel.CaseBuilder.When", ""},
		{"squirrel Else", `_ = sq.Case().Else("'" + text + "'")`, 1, "squirrel.CaseBuilder.Else", ""},
		{"squirrel Alias", `_ = sq.Alias(sq.Expr("count(*)"), "n_"+col)`, 1, "passed to squirrel.Alias " + built, ""},
		{"squirrel FromSelect", `_ = sq.Select("id").FromSelect(sq.Select("id"), "t_"+col)`, 1, "squirrel.Builder.FromSelect", ""},
		{"squirrel Case, constants", `_ = sq.Case("kind").When("1", "'note'").Else("'other'")`, 0, "", ""},
		{"squirrel Alias, constant", `_ = sq.Alias(sq.Expr("count(*)"), "n")`, 0, "", ""},
		{"squirrel, constant", `_ = sq.Select("id", "text").From("notes").Where("done = 0").OrderBy("id")`, 0, "", ""},
		{"squirrel, placeholder", `_ = sq.Select("id").From("notes").Where("text = ?", "a"+text)`, 0, "", ""},
		{"squirrel, map condition", `_ = sq.Select("id").From("notes").Where(sq.Eq{"text": "a" + text})`, 0, "", ""},
		{"squirrel, bound values", `_ = sq.Insert("notes").Columns("text").Values("a" + text)`, 0, "", ""},
		{"squirrel Set, bound value", `_ = sq.Update("notes").Set("text", "a"+text)`, 0, "", ""},
		{"squirrel, received text", `_ = sq.Select("id").From("notes").OrderBy(col)`, 0, "", ""},
		{"squirrel, spread", `_ = sq.Select(ids...)`, 0, "", ""},
		{"squirrel, directive", "//dovela:trustedsql the column is one of the sortable columns\n\t_ = sq.Select(\"id\").OrderBy(col + \" DESC\")", 0, "", ""},

		// goqu.
		{"goqu L, built", `_ = goqu.L("text = '" + text + "'")`, 1, "passed to goqu.L " + built, ""},
		{"goqu Literal, built", `_ = goqu.Literal("c_" + col)`, 1, "passed to goqu.Literal " + built, ""},
		{"goqu L, placeholder", `_ = goqu.L("text = ?", "a"+text)`, 0, "", ""},
		{"goqu L, constant", `_ = goqu.L("done = 0")`, 0, "", ""},
		{"goqu identifier", `_ = goqu.I("c_" + col)`, 0, "", ""},
		{"goqu, map condition", `_ = goqu.From("notes").Where(goqu.Ex{"text": "a" + text})`, 0, "", ""},
	}
	// Each diagnostic lies on the argument that holds the text.
	at := map[string]string{
		"gorm generics Exec, built":                   `"DELETE FROM`,
		"gorm Expr, built":                            `"version + "`,
		"condition, built":                            `"text = '"`,
		"condition, parameter":                        "id)",
		"condition, field":                            "in.ID",
		"condition, Preload":                          "id)",
		"condition with values, built":                `"text = '"`,
		"condition, string converted to any":          "any(id)",
		"condition, string in a variable of type any": "value)",
		"method expression, pgx Exec":                 `"DELETE FROM "`,
		"pgx Prepare, built SQL":                      `"SELECT * FROM notes ORDER BY "`,
		"sqlx Get":                                    `"SELECT count(*)`,
		"squirrel Columns":                            `"c_"`,
		"squirrel When, value":                        `"'"+text`,
		"squirrel Alias":                              `"n_"`,
		"squirrel FromSelect":                         `"t_"`,
		"goqu L, built":                               `"text = '"`,
	}
	f, extra := sinkApp(t)
	runStmtsAt(t, f, memory, params, "DOV701", cases, at, extra...)
}

// TestBuilderCallsReachNoDatabase: a call that only builds SQL text is
// checked by DOV701, but it does not make its endpoint one that reaches the
// database: the documented 503 responses are the ones of v1.2.0.
func TestBuilderCallsReachNoDatabase(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, cfg, `"security":`, `"database": {"outages": true, "conflicts": true},
  "security":`)
	before := endpoint(run(t, f).Manifest, "notes.get")
	f.Replace(t, memory, "\"example.com/notes/internal/domain\"", "\"example.com/notes/internal/domain\"\n\tsq \"github.com/Masterminds/squirrel\"")
	f.Replace(t, memory, "notes map[int64]domain.Note\n}", "notes map[int64]domain.Note\n\tlabel string\n}")
	f.Replace(t, memory, "n, ok := s.notes[id]", "_ = sq.Expr(\"label = '\" + s.label + \"'\")\n\tn, ok := s.notes[id]")
	res := run(t, f, withLibs(t, f, "squirrel")...)
	if got := diagnosticsOf(res, "DOV701"); len(got) != 1 {
		t.Errorf("DOV701 diagnostics = %v, want 1", got)
	}
	after := endpoint(res.Manifest, "notes.get")
	for _, r := range after.Responses {
		if slices.Contains(r.Codes, "database_unavailable") || slices.Contains(r.Codes, "transaction_conflict") {
			t.Errorf("the endpoint documents an error of the database: %+v", r)
		}
	}
	if !reflect.DeepEqual(before.Responses, after.Responses) || !slices.Equal(before.Errors, after.Errors) {
		t.Errorf("the documented responses changed:\n%+v\n%+v", before.Responses, after.Responses)
	}
}

// TestSQLRunnerIsFollowed: a function of the layers that runs the text it
// receives is checked where it is called: the caller that builds the text is
// reported (DOV701), through wrappers of wrappers and through ports.
func TestSQLRunnerIsFollowed(t *testing.T) {
	t.Parallel()
	const wrappers = `
func (s *Store) exec(ctx context.Context, q string, args ...any) error {
	_, err := s.db.ExecContext(ctx, q, args...)
	return err
}

func runSQL(ctx context.Context, db *sql.DB, q string) {
	_, _ = db.ExecContext(ctx, q)
}

func (s *Store) execAll(ctx context.Context, q string) error { return s.exec(ctx, q) }

func (s *Store) execThird(ctx context.Context, n int, q string) error { return s.execAll(ctx, q) }

// trusted runs statements of a fixed list.
//
//dovela:trustedsql every caller passes a statement of the migration list
func (s *Store) trusted(ctx context.Context, q string) { _, _ = s.db.ExecContext(ctx, q) }

func (s *Store) trustedSink(ctx context.Context, q string) {
	//dovela:trustedsql every caller passes a statement of the migration list
	_, _ = s.db.ExecContext(ctx, q)
}

func (s *Store) retry(ctx context.Context, q string, n int) error {
	if n > 0 {
		return s.retry(ctx, q, n-1)
	}
	return s.exec(ctx, q)
}

func (s *Store) ping(ctx context.Context, q string, n int) {
	if n > 0 {
		s.pong(ctx, q, n-1)
	}
}

func (s *Store) pong(ctx context.Context, q string, n int) {
	s.ping(ctx, q, n)
	_, _ = s.db.ExecContext(ctx, q)
}

func (s *Store) forever(ctx context.Context, q string) { s.forever(ctx, q) }

func (s *Store) limited(ctx context.Context, q string) {
	stmt := q + " LIMIT 10"
	_, _ = s.db.QueryContext(ctx, stmt)
}

func (s *Store) paged(ctx context.Context, q string, n int) {
	_, _ = s.db.QueryContext(ctx, fmt.Sprintf("%s LIMIT %d", q, n))
}

func (s *Store) later(ctx context.Context, q string) func() {
	return func() { _, _ = s.db.ExecContext(ctx, q) }
}

func (s *Store) byText(ctx context.Context, text string) {
	_, _ = s.db.QueryContext(ctx, "SELECT id FROM notes WHERE text = ?", text)
}

func (s *Store) count(ctx context.Context, name string) {
	_, _ = s.db.QueryContext(ctx, "SELECT count(*) FROM "+s.table+" WHERE name = ?", name)
}

func (s *Store) fromTable(ctx context.Context, cond string) {
	//dovela:trustedsql the table is set at startup
	_, _ = s.db.QueryContext(ctx, "SELECT id FROM "+s.table+" WHERE "+cond)
}

func (s *Store) execParts(ctx context.Context, parts ...string) {
	//dovela:trustedsql the parts are checked by the callers
	_, _ = s.db.ExecContext(ctx, strings.Join(parts, " "))
}

func (s *Store) execList(ctx context.Context, parts []string) {
	//dovela:trustedsql the parts are checked by the callers
	_, _ = s.db.ExecContext(ctx, strings.Join(parts, " "))
}

func (s *Store) execAny(ctx context.Context, q any) {
	if text, ok := q.(string); ok {
		_, _ = s.db.ExecContext(ctx, text)
	}
}

func scope(db *gorm.DB, q string) *gorm.DB { return db.Where(q) }

func byKey(db *gorm.DB, id string) { db.First(&domain.Note{}, id) }

func where(c string) string { return "WHERE " + c }

// Two functions that call each other and swap their parameters: p reaches
// the statement only through shiftB and the q of a second call of shiftA.
func (s *Store) shiftA(ctx context.Context, p, q string, n int) {
	if n > 0 {
		s.shiftB(ctx, p, n-1)
		return
	}
	_, _ = s.db.ExecContext(ctx, q)
}

func (s *Store) shiftB(ctx context.Context, x string, n int) { s.shiftA(ctx, "SELECT 1", x, n) }

func (s *Store) ring1(ctx context.Context, q string, n int) { s.ring2(ctx, q, n) }

func (s *Store) ring2(ctx context.Context, q string, n int) { s.ring3(ctx, q, n) }

func (s *Store) ring3(ctx context.Context, q string, n int) {
	if n > 0 {
		s.ring1(ctx, q, n-1)
		return
	}
	_, _ = s.db.ExecContext(ctx, q)
}

func (s *Store) rebound(ctx context.Context, q string) {
	text := strings.NewReplacer("?", "$1").Replace(q)
	_, _ = s.db.ExecContext(ctx, text)
}

func (s *Store) unquoted(ctx context.Context, q string) {
	text, err := strconv.Unquote(q)
	if err != nil {
		return
	}
	_, _ = s.db.ExecContext(ctx, text)
}

func (s *Store) fixed(ctx context.Context, q string) {
	q = "SELECT 1"
	_, _ = s.db.ExecContext(ctx, q)
}

func (s *Store) defaulted(ctx context.Context, q string) {
	if q == "" {
		q = "SELECT 1"
	}
	_, _ = s.db.ExecContext(ctx, q)
}

func (s *Store) trimmed(ctx context.Context, q string) {
	q = strings.TrimSpace(q)
	_, _ = s.db.ExecContext(ctx, q)
}

func (s *Store) counted(ctx context.Context, name string) {
	_, _ = s.db.ExecContext(ctx, "DELETE FROM notes LIMIT "+strconv.Itoa(len(name)))
}

func find(db *gorm.DB, id any) { db.First(&domain.Note{}, id) }

func findAgain(db *gorm.DB, id any) { find(db, id) }

func findText(db *gorm.DB, id string) { find(db, id) }

func findWhere(db *gorm.DB, cond string, value any) { db.Find(&[]domain.Note{}, cond, value) }

var noteColumns = "id, text"

var sortColumns = map[string]string{"date": "created_at", "title": "title"}

var listColumns = []string{"id", "text"}

var joinedColumns = strings.Join(listColumns, ", ")

var changedColumns = "id"

func setColumns(c string) { changedColumns = c }

var sharedColumns = []string{"id"}

func columns() []string { return sharedColumns }

// PublicColumns is exported: another package may change it.
var PublicColumns = "id"
`
	const (
		params = "s *Store, ctx context.Context, gdb *gorm.DB, in filter, text, col string, n int"
		del    = `"DELETE FROM notes WHERE text = '"+text+"'"`
	)
	cases := []stmtCase{
		{"wrapper method", `_ = s.exec(ctx, ` + del + `)`, 1, "the SQL text passed to (*memory.Store).exec, which runs it as SQL, is built from values that are not constants, which risks SQL injection", "keep the SQL constant"},
		{"wrapper function", `runSQL(ctx, s.db, ` + del + `)`, 1, "passed to memory.runSQL, which runs it as SQL", ""},
		{"wrapper of a wrapper", `_ = s.execAll(ctx, ` + del + `)`, 1, "(*memory.Store).execAll", ""},
		{"three levels, other position", `_ = s.execThird(ctx, n, ` + del + `)`, 1, "(*memory.Store).execThird", ""},
		{"formatted text", `_ = s.exec(ctx, fmt.Sprintf("DELETE FROM notes WHERE text = '%s'", text))`, 1, "", ""},
		{"text built in a local variable", "q := \"DELETE FROM notes\"\n\tif col != \"\" {\n\t\tq += \" WHERE \" + col + \" IS NULL\"\n\t}\n\t_ = s.exec(ctx, q)", 1, "", ""},
		{"helper text", `_ = s.exec(ctx, "SELECT * FROM notes "+where(col))`, 1, "", ""},
		{"method expression", `_ = (*Store).exec(s, ctx, ` + del + `)`, 1, "(*memory.Store).exec", ""},
		{"wrapper adds to the text", `s.limited(ctx, "SELECT id FROM notes WHERE "+col)`, 1, "(*memory.Store).limited", ""},
		{"wrapper formats the text", `s.paged(ctx, "SELECT id FROM notes WHERE "+col, n)`, 1, "(*memory.Store).paged", ""},
		{"wrapper runs it in a function literal", `_ = s.later(ctx, ` + del + `)`, 1, "(*memory.Store).later", ""},
		{"recursive wrapper", `_ = s.retry(ctx, ` + del + `, 3)`, 1, "(*memory.Store).retry", ""},
		{"wrappers that call each other", `s.pong(ctx, ` + del + `, 3)`, 1, "(*memory.Store).pong", ""},
		{"wrappers that call each other, the other one", `s.ping(ctx, ` + del + `, 3)`, 1, "(*memory.Store).ping", ""},
		{"ring of wrappers, first", `s.ring1(ctx, ` + del + `, 3)`, 1, "(*memory.Store).ring1", ""},
		{"ring of wrappers, second", `s.ring2(ctx, ` + del + `, 3)`, 1, "(*memory.Store).ring2", ""},
		{"ring of wrappers, third", `s.ring3(ctx, ` + del + `, 3)`, 1, "(*memory.Store).ring3", ""},
		{"wrappers that swap their parameters, first", `s.shiftA(ctx, ` + del + `, "SELECT 1", 3)`, 1, "(*memory.Store).shiftA", ""},
		{"wrappers that swap their parameters, second", `s.shiftA(ctx, "SELECT 1", ` + del + `, 3)`, 1, "(*memory.Store).shiftA", ""},
		{"wrappers that swap their parameters, both", `s.shiftA(ctx, ` + del + `, ` + del + `, 3)`, 2, "(*memory.Store).shiftA", ""},
		{"wrappers that swap their parameters, the other one", `s.shiftB(ctx, ` + del + `, 3)`, 1, "(*memory.Store).shiftB", ""},
		{"wrapper copies the text with a method", `s.rebound(ctx, ` + del + `)`, 1, "(*memory.Store).rebound", ""},
		{"wrapper copies the text with a function that also returns an error", `s.unquoted(ctx, ` + del + `)`, 1, "(*memory.Store).unquoted", ""},
		{"wrapper gives a default to its parameter", `s.defaulted(ctx, ` + del + `)`, 1, "(*memory.Store).defaulted", ""},
		{"wrapper assigns to its parameter from itself", `s.trimmed(ctx, ` + del + `)`, 1, "(*memory.Store).trimmed", ""},
		{"method expression of database/sql", `_, _ = (*sql.DB).ExecContext(s.db, ctx, ` + del + `)`, 1, "passed to (*sql.DB).ExecContext is built", ""},
		{"wrapper overwrites its parameter", `s.fixed(ctx, ` + del + `)`, 0, "", ""},
		{"wrapper uses only the length of its parameter", `s.counted(ctx, "a"+text)`, 0, "", ""},

		// A value of an empty interface type that reaches an inline condition.
		{"condition wrapper, string", `find(gdb, text)`, 1, "the string passed to memory.find, which uses it as a condition, runs as SQL", "GORM runs a string in that place as SQL text"},
		{"condition wrapper, field", `find(gdb, in.Sort)`, 1, "memory.find, which uses it as a condition", ""},
		{"condition wrapper, built string", `find(gdb, "id-"+text)`, 1, "memory.find, which uses it as a condition", ""},
		{"condition wrapper of a wrapper", `findAgain(gdb, col)`, 1, "memory.findAgain, which uses it as a condition", ""},
		{"condition wrapper, string converted", `find(gdb, any(text))`, 1, "memory.find", ""},
		{"condition wrapper, number", `find(gdb, n)`, 0, "", ""},
		{"condition wrapper, constant", `find(gdb, "1")`, 0, "", ""},
		{"condition wrapper, number as text", `find(gdb, strconv.Itoa(n))`, 0, "", ""},
		{"condition wrapper, directive", `find(gdb, text) //dovela:trustedsql the caller checks that the key is a number`, 0, "", ""},
		{"condition wrapper with a string parameter, built", `findText(gdb, "id-"+text)`, 1, "memory.findText, which runs it as SQL", ""},
		{"condition wrapper with a string parameter, received", `findText(gdb, text)`, 0, "", ""},
		{"wrapper of a condition with values, built", `findWhere(gdb, "text = '"+text+"'", n)`, 1, "memory.findWhere, which runs it as SQL", ""},
		{"wrapper of a condition with values, placeholder", `findWhere(gdb, "text = ?", text)`, 0, "", ""},

		// Package-level variables that always hold constants are safe text.
		{"package variable", `_ = s.exec(ctx, "SELECT "+noteColumns+" FROM notes")`, 0, "", ""},
		{"package variable in a statement", `_, _ = s.db.QueryContext(ctx, "SELECT "+noteColumns+" FROM notes")`, 0, "", ""},
		{"package map of constants", "c, ok := sortColumns[col]\n\tif !ok {\n\t\treturn\n\t}\n\t_ = s.exec(ctx, \"SELECT id FROM notes ORDER BY \"+c)", 0, "", ""},
		{"package list of constants, joined", `_ = s.exec(ctx, "SELECT "+strings.Join(listColumns, ", ")+" FROM notes")`, 0, "", ""},
		{"package variable made from another", `_ = s.exec(ctx, "SELECT "+joinedColumns+" FROM notes")`, 0, "", ""},
		{"package variable as an inline condition", `gdb.First(&domain.Note{}, noteColumns)`, 0, "", ""},
		{"package variable that a function changes", `_ = s.exec(ctx, "SELECT "+changedColumns+" FROM notes")`, 1, "", ""},
		{"package list that a function hands out", `_ = s.exec(ctx, "SELECT "+strings.Join(sharedColumns, ", ")+" FROM notes")`, 1, "", ""},
		{"exported package variable", `_ = s.exec(ctx, "SELECT "+PublicColumns+" FROM notes")`, 1, "", ""},
		{"wrapper that only calls itself", `s.forever(ctx, ` + del + `)`, 0, "", ""},
		{"GORM wrapper", `_ = scope(gdb, "text = '"+text+"'")`, 1, "memory.scope", ""},
		{"wrapper of an inline condition", `byKey(gdb, "note-"+text)`, 1, "memory.byKey, which runs it as SQL", ""},

		{"constant", `_ = s.exec(ctx, "DELETE FROM notes WHERE done = 1")`, 0, "", ""},
		{"placeholder", `_ = s.exec(ctx, "DELETE FROM notes WHERE text = ?", "a"+text)`, 0, "", ""},
		{"built from numbers", `_ = s.exec(ctx, fmt.Sprintf("DELETE FROM notes LIMIT %d", n))`, 0, "", ""},
		{"parameter passed on", `_ = s.exec(ctx, text)`, 0, "", ""},
		{"field passed on", `_ = s.exec(ctx, in.Sort)`, 0, "", ""},
		{"wrapper marked", `s.trusted(ctx, ` + del + `)`, 0, "", ""},
		{"sink statement marked", `s.trustedSink(ctx, ` + del + `)`, 0, "", ""},
		{"calling statement marked", "//dovela:trustedsql the text is one of the purge statements\n\t_ = s.exec(ctx, " + del + ")", 0, "", ""},
		{"calling statement marked at its end", `_ = s.exec(ctx, ` + del + `) //dovela:trustedsql the text is one of the purge statements`, 0, "", ""},
		{"bound parameter", `s.byText(ctx, "a"+text)`, 0, "", ""},
		{"bound parameter next to a field in the text", `s.count(ctx, "a"+text)`, 0, "", ""},
		{"variadic strings", `s.execParts(ctx, "DELETE", "FROM "+col)`, 0, "", ""},
		{"list of strings", `s.execList(ctx, []string{"DELETE", "FROM " + col})`, 0, "", ""},
		{"parameter of type any", `s.execAny(ctx, ` + del + `)`, 0, "", ""},
		{"function value", "f := s.exec\n\t_ = f(ctx, " + del + ")", 0, "", ""},
	}
	f := testmod.Base()
	f.Replace(t, memory, "\t\"context\"\n\n\t\"example.com/notes/internal/domain\"\n", "\t\"context\"\n\t\"database/sql\"\n\t\"fmt\"\n\t\"strconv\"\n\t\"strings\"\n\n\t\"example.com/notes/internal/domain\"\n\t\"gorm.io/gorm\"\n")
	f.Replace(t, memory, "notes map[int64]domain.Note\n}", "notes map[int64]domain.Note\n\tdb    *sql.DB\n\ttable string\n}")
	f[memory] += "\ntype filter struct{ Sort string }\n" + wrappers
	// Each diagnostic lies on the argument that holds the text.
	at := map[string]string{
		"wrapper method":                                   `"DELETE FROM`,
		"three levels, other position":                     `"DELETE FROM`,
		"method expression":                                `"DELETE FROM`,
		"wrappers that swap their parameters, first":       `"DELETE FROM`,
		"wrappers that swap their parameters, second":      `"DELETE FROM`,
		"condition wrapper, string":                        "text)",
		"condition wrapper, string converted":              "any(text)",
		"condition wrapper with a string parameter, built": `"id-"`,
	}
	res := runStmtsAt(t, f, memory, params, "DOV701", cases, at, withLibs(t, f, "gorm")...)

	// Inside the wrappers, the call that runs the text keeps the check of
	// v1.2.0: count reads a field. The inline condition of byKey is new, and
	// so is the string that findText hands to find. No other wrapper is
	// reported: what limited and paged add to their parameter is constant.
	inside := map[string]int{}
	for _, d := range diagnosticsOf(res, "DOV701") {
		for _, name := range []string{"(s *Store) count", "(s *Store) limited", "(s *Store) paged", "byKey", "findText"} {
			from := 1 + strings.Count(f[memory][:strings.Index(f[memory], "func "+name+"(")], "\n")
			if d.Pos.Filename == memory && d.Pos.Line >= from && d.Pos.Line <= from+2 {
				inside[name]++
			}
		}
	}
	want := 0
	for _, c := range cases {
		want += c.want
	}
	if len(inside) != 3 || inside["(s *Store) count"] != 1 || inside["byKey"] != 1 || inside["findText"] != 1 {
		t.Errorf("diagnostics inside the wrappers = %v, want one in count, byKey and findText", inside)
	}
	if got := diagnosticsOf(res, "DOV701"); len(got) != want+3 {
		t.Errorf("%d DOV701 diagnostics in all, want %d: %v", len(got), want+3, got)
	}

	t.Run("through a port", func(t *testing.T) {
		t.Parallel()
		f := testmod.Base()
		f.Replace(t, ports, "\tFind(ctx context.Context, id int64) (*domain.Note, error)\n}", "\tFind(ctx context.Context, id int64) (*domain.Note, error)\n\t// Run runs a statement.\n\tRun(ctx context.Context, q string) error\n}")
		f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\t\"database/sql\"\n")
		f.Replace(t, memory, "notes map[int64]domain.Note\n}", "notes map[int64]domain.Note\n\tdb    *sql.DB\n}")
		f[memory] += "\n// Run runs a statement.\nfunc (s *Store) Run(ctx context.Context, q string) error {\n\t_, err := s.db.ExecContext(ctx, q)\n\treturn err\n}\n"
		f.Replace(t, app, "store ports.NoteStore\n}", "store ports.NoteStore\n\towner string\n}")
		f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\tif err := s.store.Run(ctx, \"DELETE FROM notes WHERE owner = '\"+s.owner+\"'\"); err != nil {\n\t\treturn nil, err\n\t}\n\treturn s.store.Find(ctx, id)")
		res := run(t, f)
		got := diagnosticsOf(res, "DOV701")
		if len(got) != 1 || got[0].Pos.Filename != app || got[0].Severity != analyzer.Warning ||
			!strings.Contains(got[0].Message, "passed to (ports.NoteStore).Run, which runs it as SQL") {
			t.Errorf("want one DOV701 warning in the use case, got %v", got)
		}
		if analyzer.HasErrors(res.Diagnostics) {
			t.Errorf("unexpected errors: %v", res.Diagnostics)
		}
	})
}

// TestSQLReceivedParts: a function that builds a statement around the text it
// receives is not reported when that text is all that is not constant: the
// text is checked where the function is called, and there it must be safe,
// not only passed on (DOV701).
func TestSQLReceivedParts(t *testing.T) {
	t.Parallel()
	const list = "func (s *Store) list(ctx context.Context, rest string, args ...any) {\n\t_, _ = s.db.QueryContext(ctx, notesBase+rest, args...)\n}\n"
	const (
		added = "passed to (*memory.Store).list, which builds a SQL statement with it, is not made of constants"
		built = "passed to (*memory.Store).list, which runs it as SQL, is built from values that are not constants"
		sink  = "passed to (*sql.DB).QueryContext is built"
	)
	cases := []struct {
		name, code string
		want       []string // a part of each message
	}{
		{"constant, then the parameter", list + "func (s *Store) byID(ctx context.Context, id int) { s.list(ctx, \" WHERE id = ?\", id) }", nil},
		{"handed to another function", "func (s *Store) query(ctx context.Context, q string) { _, _ = s.db.QueryContext(ctx, q) }\nfunc (s *Store) all(ctx context.Context, rest string) { s.query(ctx, notesBase+rest) }\nfunc (s *Store) byID(ctx context.Context) { s.all(ctx, \" WHERE id = 1\") }", nil},
		{"between constants", "func (s *Store) exists(ctx context.Context, q string) {\n\t_, _ = s.db.QueryContext(ctx, \"SELECT CASE WHEN EXISTS (\"+q+\") THEN 1 ELSE 0 END\")\n}\nfunc (s *Store) any(ctx context.Context) { s.exists(ctx, \"SELECT 1 FROM notes\") }", nil},
		{"formatted", "func (s *Store) sorted(ctx context.Context, col string) {\n\tq := fmt.Sprintf(\"SELECT id FROM notes ORDER BY %s\", col)\n\t_, _ = s.db.QueryContext(ctx, q)\n}\nfunc (s *Store) byDate(ctx context.Context) { s.sorted(ctx, \"created_at\") }", nil},
		{"builder", "func (s *Store) sorted(ctx context.Context, col string) {\n\tvar b strings.Builder\n\tb.WriteString(\"SELECT id FROM notes ORDER BY \")\n\tb.WriteString(col)\n\t_, _ = s.db.QueryContext(ctx, b.String())\n}\nfunc (s *Store) byDate(ctx context.Context) { s.sorted(ctx, \"created_at\") }", nil},
		{"optional filter of the caller", list + "func (s *Store) find(ctx context.Context, done bool) {\n\tw := \" WHERE 1 = 1\"\n\tif done {\n\t\tw += \" AND done = 1\"\n\t}\n\ts.list(ctx, w)\n}", nil},
		{"through a caller that receives it", list + "func (s *Store) more(ctx context.Context, rest string) { s.list(ctx, rest) }\nfunc (s *Store) byID(ctx context.Context) { s.more(ctx, \" WHERE id = 1\") }", nil},

		// What must not be lost: every one was reported before, in list.
		{"caller passes a field", list + "func (s *Store) byID(ctx context.Context, in filter) { s.list(ctx, in.Sort) }", []string{added}},
		{"caller builds the text", list + "func (s *Store) byID(ctx context.Context, in filter) { s.list(ctx, \" ORDER BY \"+in.Sort) }", []string{built}},
		{"one caller of two", list + "func (s *Store) byID(ctx context.Context, in filter) {\n\ts.list(ctx, \" WHERE id = 1\")\n\ts.list(ctx, in.Sort)\n}", []string{added}},
		{"field through a caller that receives it", list + "func (s *Store) more(ctx context.Context, rest string) { s.list(ctx, rest) }\nfunc (s *Store) byID(ctx context.Context, in filter) { s.more(ctx, in.Sort) }", []string{"(*memory.Store).more, which builds a SQL statement with it"}},
		{"caller that nothing calls", list + "func (s *Store) more(ctx context.Context, rest string) { s.list(ctx, rest) }", []string{added}},
		{"nothing calls it", list, []string{sink}},
		{"only itself calls it", "func (s *Store) list(ctx context.Context, rest string) {\n\t_, _ = s.db.QueryContext(ctx, notesBase+rest)\n\ts.list(ctx, \"\")\n}", []string{sink}},
		{"used as a value", list + "func (s *Store) byID(ctx context.Context, in filter) {\n\ts.list(ctx, \"\")\n\tf := s.list\n\tf(ctx, in.Sort)\n}", []string{sink}},
		{"arguments of a call with several results", "func (s *Store) sorted(col, dir string) { _, _ = s.db.QueryContext(context.Background(), notesBase+col+dir) }\nfunc pair() (string, string) { return \"a\", \"b\" }\nfunc (s *Store) byDate() { s.sorted(pair()) }", []string{sink}},
		{"field next to the parameter", "func (s *Store) list(ctx context.Context, rest string) { _, _ = s.db.QueryContext(ctx, \"SELECT id FROM \"+s.table+rest) }\nfunc (s *Store) byID(ctx context.Context) { s.list(ctx, \" WHERE id = 1\") }", []string{sink}},
		{"list of strings", "func (s *Store) list(ctx context.Context, cols []string) { _, _ = s.db.QueryContext(ctx, notesBase+strings.Join(cols, \",\")) }\nfunc (s *Store) byID(ctx context.Context) { s.list(ctx, []string{\"id\"}) }", []string{sink}},
		{"only the parameter at fault", "func (s *Store) two(ctx context.Context, a, b string) { _, _ = s.db.QueryContext(ctx, notesBase+a+b) }\nfunc (s *Store) byID(ctx context.Context, in filter) { s.two(ctx, \" WHERE id = 1\", in.Sort) }", []string{"(*memory.Store).two, which builds a SQL statement with it"}},

		// The value of a package-level variable is checked like a function.
		{"literal of a variable, constant", list + "var checks = map[string]func(context.Context, *Store){\"id\": func(ctx context.Context, s *Store) { s.list(ctx, \" WHERE id = 1\") }}", nil},
		{"literal in a struct of a variable, through another function", "func one(ctx context.Context, s *Store, q string, args ...any) { _, _ = s.db.QueryContext(ctx, q, args...) }\nfunc exists(ctx context.Context, s *Store, q string, args ...any) { one(ctx, s, \"SELECT CASE WHEN EXISTS (\"+q+\") THEN 1 ELSE 0 END\", args...) }\ntype resource struct{ Check func(ctx context.Context, s *Store, v map[string]any) }\nvar customers = &resource{\n\tCheck: func(ctx context.Context, s *Store, v map[string]any) {\n\t\texists(ctx, s, \"SELECT 1 FROM notes WHERE id = ?\", v[\"id\"])\n\t},\n}", nil},
		{"literal of a variable, field", list + "var check = func(ctx context.Context, s *Store, in filter) { s.list(ctx, in.Sort) }", []string{added}},
		{"literal of a variable, its own parameter", list + "var check = func(ctx context.Context, s *Store, q string) { s.list(ctx, q) }", []string{added}},
		{"literal of a variable, built", list + "var check = func(ctx context.Context, s *Store, in filter) { s.list(ctx, \" ORDER BY \"+in.Sort) }", []string{built}},
		{"literal of a variable that runs the text", "var check = func(ctx context.Context, s *Store, in filter) { _, _ = s.db.QueryContext(ctx, notesBase+in.Sort) }", []string{sink}},
		{"literal of a variable, one call of two", list + "func (s *Store) byID(ctx context.Context) { s.list(ctx, \" WHERE id = 1\") }\nvar check = func(ctx context.Context, s *Store, in filter) { s.list(ctx, in.Sort) }", []string{added}},
		{"call in the value of a variable", list + "var opened = func() bool { (&Store{}).list(context.Background(), \" WHERE id = 1\"); return true }()", nil},
		{"value of a variable", list + "func (s *Store) byID(ctx context.Context) { s.list(ctx, \"\") }\nvar run = (*Store).list", []string{sink}},
		{"literal of a variable, statement marked", list + "var check = func(ctx context.Context, s *Store, in filter) {\n\t// Checked by the handler.\n\t//dovela:trustedsql\n\ts.list(ctx, in.Sort)\n}", nil},
		{"variable marked", list + "// check runs trusted text.\n//\n//dovela:trustedsql the handler checks the order\nvar check = func(ctx context.Context, s *Store, in filter) { s.list(ctx, in.Sort) }", nil},
		{"variable of a group marked", list + "var (\n\t//dovela:trustedsql the handler checks the order\n\ta = func(ctx context.Context, s *Store, in filter) { s.list(ctx, in.Sort) }\n\tb = func(ctx context.Context, s *Store, in filter) { s.list(ctx, in.Sort) }\n)", []string{added}},

		{"call marked", list + "func (s *Store) byID(ctx context.Context, in filter) {\n\ts.list(ctx, in.Sort) //dovela:trustedsql checked by the handler\n}", nil},
		{"function marked", "// list runs trusted text.\n//\n//dovela:trustedsql every caller passes a constant\n" + list + "func (s *Store) byID(ctx context.Context, in filter) { s.list(ctx, in.Sort) }", nil},
		{"passed on without a part", "func (s *Store) run(ctx context.Context, q string) { _, _ = s.db.QueryContext(ctx, q) }\nfunc (s *Store) byID(ctx context.Context, in filter) { s.run(ctx, in.Sort) }", nil},
		{"added to the parameter by an assignment", "func (s *Store) run(ctx context.Context, q string) {\n\tq = q + \" LIMIT 10\"\n\t_, _ = s.db.QueryContext(ctx, q)\n}\nfunc (s *Store) byID(ctx context.Context, in filter) { s.run(ctx, in.Sort) }", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\t\"database/sql\"\n\t\"fmt\"\n\t\"strings\"\n")
			f.Replace(t, memory, "notes map[int64]domain.Note\n}", "notes map[int64]domain.Note\n\tdb    *sql.DB\n\ttable string\n}")
			f[memory] += "\nvar (\n\t_ = fmt.Sprint\n\t_ = strings.Join\n)\n\nconst notesBase = \"SELECT id, text FROM notes\"\n\ntype filter struct{ Sort string }\n\n" + c.code + "\n"
			res := run(t, f)
			if analyzer.HasErrors(res.Diagnostics) {
				t.Fatalf("unexpected errors: %v", res.Diagnostics)
			}
			got := diagnosticsOf(res, "DOV701")
			if len(got) != len(c.want) {
				t.Fatalf("DOV701 = %v, want %d", got, len(c.want))
			}
			for i, w := range c.want {
				if !strings.Contains(got[i].Message, w) {
					t.Errorf("message %q, want %q in it", got[i].Message, w)
				}
			}
		})
	}
	t.Run("converted to an empty interface", func(t *testing.T) {
		t.Parallel()
		// The text is not followed to the callers, so it is reported here.
		f := testmod.Base()
		f.Replace(t, memory, "\t\"example.com/notes/internal/domain\"\n", "\t\"example.com/notes/internal/domain\"\n\t\"gorm.io/gorm\"\n")
		f[memory] += "\nfunc findWhere(db *gorm.DB, cond string, value any) {\n\tdb.Find(&[]domain.Note{}, any(\"done AND \"+cond), value)\n}\n\nfunc findText(db *gorm.DB, text string) { findWhere(db, \"text = ?\", text) }\n"
		if got := diagnosticsOf(run(t, f, withLibs(t, f, "gorm")...), "DOV701"); len(got) != 1 || !strings.Contains(got[0].Message, "passed to (*gorm.DB).Find") {
			t.Errorf("DOV701 = %v, want one at the call of Find", got)
		}
	})
	// Through a port, the use case is a caller, and so it is reported.
	for _, c := range []struct {
		name, arg string
		file      string
	}{{"port, constant", "\"id = 1\"", ""}, {"port, field", "s.owner", app}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f.Replace(t, ports, "\tFind(ctx context.Context, id int64) (*domain.Note, error)\n}", "\tFind(ctx context.Context, id int64) (*domain.Note, error)\n\t// Purge deletes notes.\n\tPurge(ctx context.Context, cond string) error\n}")
			f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\t\"database/sql\"\n")
			f.Replace(t, memory, "notes map[int64]domain.Note\n}", "notes map[int64]domain.Note\n\tdb    *sql.DB\n}")
			f[memory] += "\n// Purge deletes notes.\nfunc (s *Store) Purge(ctx context.Context, cond string) error {\n\t_, err := s.db.ExecContext(ctx, \"DELETE FROM notes WHERE \"+cond)\n\treturn err\n}\n"
			f.Replace(t, app, "store ports.NoteStore\n}", "store ports.NoteStore\n\towner string\n}")
			f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\tif err := s.store.Purge(ctx, "+c.arg+"); err != nil {\n\t\treturn nil, err\n\t}\n\treturn s.store.Find(ctx, id)")
			got := diagnosticsOf(run(t, f), "DOV701")
			if c.file == "" && len(got) != 0 || c.file != "" && (len(got) != 1 || got[0].Pos.Filename != c.file) {
				t.Errorf("DOV701 = %v, want it in %q", got, c.file)
			}
		})
	}
}

// logApp returns the base application with the loggers imported by the
// in-memory adapter, where the statements of a batch are written, and the
// types that the batches log.
func logApp(t *testing.T) (testmod.Files, []string) {
	t.Helper()
	f := testmod.Base()
	f.Replace(t, memory, "\t\"context\"\n\n\t\"example.com/notes/internal/domain\"\n", `	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/url"
	"os"

	"example.com/notes/internal/domain"
	"github.com/rs/zerolog"
	zlog "github.com/rs/zerolog/log"
	"github.com/sirupsen/logrus"
	"go.uber.org/zap"
)

var (
	_ = fmt.Sprint
	_ io.Writer
	_ = log.Println
	_ = slog.Info
	_ *url.URL
	_ = os.Stderr
	_ zerolog.Logger
	_ = zlog.Info
	_ = logrus.Info
	_ = zap.String
`)
	f[memory] += `
type account struct {
	Name     string
	Password string
}

type holder struct{ Owner *account }

type embedder struct {
	account
	Label string
}

type hidden struct {
	name     string
	password string
}

type dashed struct {
	Name  string
	Token string ` + "`json:\"-\"`" + `
}

type renamed struct {
	Key string ` + "`json:\"client_secret\"`" + `
}

type marked struct {
	// PIN is the product identification number.
	//dovela:logsafe it is a public part number
	PIN  string
	Salt string //dovela:logsafe the name of the dish
}

type flags struct{ HasPassword bool }

type node struct {
	Next   *node
	Peers  []node
	Secret string
}

type many struct{ Password, Token, Secret, APIKey, PIN string }

type deep struct{ In map[string][]*holder }

type stringed struct{ Password string }

func (stringed) String() string { return "***" }

type valued struct{ Password string }

func (valued) LogValue() slog.Value { return slog.StringValue("***") }

type ptrValued struct{ Password string }

func (*ptrValued) LogValue() slog.Value { return slog.StringValue("***") }

type jsoned struct{ Password string }

func (jsoned) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

type jsonedStringed struct{ Password string }

func (jsonedStringed) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

func (jsonedStringed) String() string { return "***" }

type failed struct{ Password string }

func (failed) Error() string { return "failed" }

type zapped struct{ Password string }

func (zapped) MarshalLogObject(enc any) error { return nil }

type zeroed struct{ Password string }

func (zeroed) MarshalZerologObject(e any) {}

type wrapsExported struct{ Inner stringed }

type wrapsUnexported struct{ inner stringed }

type masked string

func (masked) String() string { return "***" }

type layout struct{ Password string }

func (layout) Format(pattern string) string { return pattern }

func (layout) String(lang string) string { return lang }

type jsonText string

func (jsonText) MarshalJSON() ([]byte, error) { return []byte("\"***\""), nil }

type jsonField struct {
	Name     string
	Password jsonText
}

type jsonPointerField struct {
	Name     string
	Password *jsonText
}

type pinned struct{ PIN *int }

type goStringed struct{ Password string }

func (goStringed) GoString() string { return "***" }

type formatted struct{ Password string }

func (formatted) Format(f fmt.State, verb rune) {}

type pointerStringed struct{ Password string }

func (*pointerStringed) String() string { return "***" }

type holdsStringed struct{ Owner *pointerStringed }
`
	return f, withLibs(t, f, "zap", "zerolog", "logrus")
}

// The parameters of the functions of the log batches.
const logParams = "ctx context.Context, w io.Writer, v, password, token string, pin int, err error, st fmt.Stringer, anything any, link *url.URL, " +
	"logger *zap.Logger, sugar *zap.SugaredLogger, zl zerolog.Logger, acc account, pw masked"

// TestLogSinks: the loggers besides log and log/slog, the standard output
// and the keys of map literals (DOV703).
func TestLogSinks(t *testing.T) {
	t.Parallel()
	const secret = "a value that looks like a secret"
	cases := []stmtCase{
		{"zap String", `logger.Info("login", zap.String("password", v))`, 1, secret + " (password)", ""},
		{"zap Any", `logger.Info("login", zap.Any("api_key", v))`, 1, secret + " (api_key)", ""},
		{"zap Reflect", `logger.Info("login", zap.Reflect("token", v))`, 1, "", ""},
		{"zap named value", `logger.Info("login", zap.String("user", password))`, 1, secret + " (password)", ""},
		{"zap With", `logger.With(zap.String("secret", v)).Info("login")`, 1, "", ""},
		{"zap sugared Infow", `sugar.Infow("login", "password", v)`, 1, secret + " (password)", ""},
		{"zap sugared With", `sugar.With("token", v).Info("login")`, 1, "", ""},
		{"zap sugared Infof", `sugar.Infof("login with %s", token)`, 1, secret + " (token)", ""},
		{"zap sugared Info", `sugar.Info("login with ", password)`, 1, "", ""},
		{"zerolog Str", `zl.Info().Str("token", v).Msg("login")`, 1, secret + " (token)", ""},
		{"zerolog Interface", `zl.Info().Interface("password", v).Msg("login")`, 1, "", ""},
		{"zerolog Msgf", `zl.Info().Msgf("login with %s", password)`, 1, "", ""},
		{"zerolog Printf", `zl.Printf("login with %s", token)`, 1, "", ""},
		{"zerolog global logger", `zlog.Info().Str("secret", v).Msg("login")`, 1, "", ""},
		{"zerolog global Printf", `zlog.Printf("login with %s", token)`, 1, "", ""},
		{"logrus WithField", `logrus.WithField("api_key", v).Info("login")`, 1, secret + " (api_key)", ""},
		{"logrus WithFields", `logrus.WithFields(logrus.Fields{"user": acc.Name, "password": v, "pin": pin}).Info("login")`, 2, secret, ""},
		{"logrus Infof", `logrus.Infof("login with %s", token)`, 1, "", ""},
		{"logrus Info", `logrus.Info("login with ", password)`, 1, "", ""},
		{"fmt Println", `fmt.Println(password)`, 1, secret + " (password)", ""},
		{"fmt Printf", `fmt.Printf("pin %d\n", pin)`, 1, secret + " (pin)", ""},
		{"fmt Print with a key", `fmt.Print("token", v)`, 1, secret + " (token)", ""},
		{"fmt Fprintln to the standard error", `fmt.Fprintln(os.Stderr, token)`, 1, "", ""},
		{"fmt Fprintf to the standard output", `fmt.Fprintf(os.Stdout, "%s\n", token)`, 1, "", ""},
		{"slog map literal", `slog.Info("login", "form", map[string]any{"user": acc.Name, "password": v})`, 1, secret + " (password)", ""},

		// A value named like a secret in a map literal, under any key.
		{"logrus WithFields, named value", `logrus.WithFields(logrus.Fields{"auth": token}).Info("login")`, 1, secret + " (token)", ""},
		{"logrus WithFields, named field", `logrus.WithFields(logrus.Fields{"user": acc.Name, "auth": acc.Password}).Info("login")`, 1, secret + " (Password)", ""},
		{"logrus WithFields, named value under a secret key", `logrus.WithFields(logrus.Fields{"password": token}).Info("login")`, 1, secret + " (password)", ""},
		{"slog map literal, named value", `slog.Info("login", "form", map[string]any{"auth": token})`, 1, secret + " (token)", ""},
		{"zap Any map literal, named value", `logger.Info("login", zap.Any("form", map[string]any{"auth": token}))`, 1, secret + " (token)", ""},
		{"fmt map literal, named value", `fmt.Println(map[string]string{"auth": token})`, 1, secret + " (token)", ""},
		{"map literal in a map literal", `logrus.WithFields(logrus.Fields{"form": map[string]any{"password": v, "auth": token}}).Info("login")`, 2, secret, ""},
		{"map literal, named value marked", "//dovela:logsafe it is the name of the token, not the token\n\tlogrus.WithFields(logrus.Fields{\"auth\": token}).Info(\"login\")", 0, "", ""},
		{"map literal, named value that is redacted", `logrus.WithFields(logrus.Fields{"auth": token != ""}).Info("login")`, 0, "", ""},
		{"map in a variable", "fields := logrus.Fields{\"password\": v}\n\tlogrus.WithFields(fields).Info(\"login\")", 0, "", ""},

		// Package fmt prints the address of a pointer to text, and the verb
		// decides which methods it calls.
		{"pointer in fmt", `fmt.Println("token", &v)`, 0, "", ""},
		{"pointer in zap Any", `logger.Info("login", zap.Any("token", &v))`, 1, secret + " (token)", ""},
		{"type of the value in fmt", `fmt.Printf("%T\n", password)`, 0, "", ""},
		{"masked value in fmt, %v", `fmt.Printf("%s: %v\n", "password", pw)`, 0, "", ""},
		{"masked value in fmt, %#v", `fmt.Printf("%s: %#v\n", "password", pw)`, 1, secret + " (password)", ""},
		{"masked value in fmt, %d", `fmt.Printf("%s: %d\n", "password", pw)`, 1, secret + " (password)", ""},
		{"masked value in zap sugared Infof, %#v", `sugar.Infof("%s: %#v", "password", pw)`, 1, secret + " (password)", ""},

		{"fmt Fprintf to another writer", `fmt.Fprintf(w, "%s", token)`, 0, "", ""},
		{"fmt Sprintf", `_ = fmt.Sprintf("%s", token)`, 0, "", ""},
		{"fmt Errorf", `_ = fmt.Errorf("bad token %s", token)`, 0, "", ""},
		{"zap Stringer", `logger.Info("login", zap.Stringer("token", st))`, 0, "", ""},
		{"zap Stringers", `logger.Info("login", zap.Stringers("token", []masked{pw}))`, 0, "", ""},
		{"zap Error", `logger.Error("login", zap.Error(err))`, 0, "", ""},
		{"zerolog Err", `zl.Info().Err(err).Msg("login")`, 0, "", ""},
		{"logrus WithError", `logrus.WithError(err).Info("login")`, 0, "", ""},
		{"redacted constant", `logger.Info("login", zap.String("password", "***"))`, 0, "", ""},
		{"boolean", `logger.Info("login", zap.Bool("password", v != ""))`, 0, "", ""},
		{"message, not a key", `logger.Info("password changed", zap.String("user", v))`, 0, "", ""},
		{"map literal with redacted values", `logrus.WithFields(logrus.Fields{"password": "***", "token": v != ""}).Info("login")`, 0, "", ""},
		{"map literal without secret keys", `logrus.WithFields(logrus.Fields{"user": v, "note": len(v)}).Info("login")`, 0, "", ""},
		{"statement marked", "//dovela:logsafe it is a fingerprint, not the token\n\tlogger.Info(\"login\", zap.String(\"token\", v))", 0, "", ""},
		{"statement marked at its end", `fmt.Println(password) //dovela:logsafe a command of the operator prints it`, 0, "", ""},

		// A named value whose type chooses how this logger writes it.
		{"masked value in fmt", `fmt.Println("password", pw)`, 0, "", ""},
		{"masked value in zap Any", `logger.Info("login", zap.Any("password", pw))`, 0, "", ""},
		{"masked value in zap Reflect", `logger.Info("login", zap.Reflect("password", pw))`, 1, "", ""},
		{"masked value in zerolog", `zl.Info().Interface("password", pw).Msg("login")`, 1, "", ""},
		{"masked value in logrus", `logrus.WithField("password", pw).Info("login")`, 1, "", ""},
		{"masked value converted", `logger.Info("login", zap.String("password", string(pw)))`, 1, "", ""},
	}
	// Each diagnostic lies on the value, not on its key.
	at := map[string]string{
		"zap String":                       "v))",
		"zap named value":                  "password))",
		"zap sugared Infow":                "v)",
		"zerolog Str":                      "v)",
		"logrus WithField":                 "v)",
		"fmt Println":                      "password)",
		"fmt Print with a key":             "v)",
		"slog map literal":                 "v})",
		"logrus WithFields, named value":   "token}",
		"logrus WithFields, named field":   "acc.Password}",
		"zap Any map literal, named value": "token}",
		"masked value in fmt, %#v":         "pw)",
	}
	f, extra := logApp(t)
	runStmtsAt(t, f, memory, logParams, "DOV703", cases, at, extra...)
}

// TestLogWholeValues: a logged value whose type has fields named like
// secrets is reported once, with the fields (DOV703).
func TestLogWholeValues(t *testing.T) {
	t.Parallel()
	const whole = "has fields that look like secrets"
	cases := []stmtCase{
		{"struct", `slog.Info("login", "account", acc)`, 1, "the logged value of type memory.account " + whole + " (account.Password), and the log gets them", "give the type a LogValue method (slog.LogValuer) that leaves them out, or log only the fields that are needed; if the field is not a secret, mark it //dovela:logsafe, or mark the statement"},
		{"pointer", `slog.Info("login", "account", &acc)`, 1, "type *memory.account " + whole + " (account.Password)", ""},
		{"slice", `slog.Info("login", "accounts", []account{acc})`, 1, "type []memory.account " + whole, ""},
		{"map", `slog.Info("login", "accounts", map[string]account{"a": acc})`, 1, whole, ""},
		{"nested", `slog.Info("login", "holder", holder{Owner: &acc})`, 1, "type memory.holder " + whole + " (account.Password)", ""},
		{"deeply nested", `slog.Info("login", "deep", deep{})`, 1, "(account.Password)", ""},
		{"embedded", `slog.Info("login", "account", embedder{account: acc})`, 1, "(account.Password)", ""},
		{"unexported field", `slog.Info("login", "account", hidden{name: v, password: v})`, 1, "(hidden.password)", ""},
		{"field hidden from JSON", `slog.Info("login", "account", dashed{Token: v})`, 1, "(dashed.Token)", ""},
		{"JSON name", `slog.Info("login", "client", renamed{Key: v})`, 1, "(renamed.Key)", ""},
		{"recursive type", `slog.Info("login", "node", node{Secret: v})`, 1, "(node.Secret)", ""},
		{"at most three fields", `slog.Info("login", "all", many{})`, 1, "(many.Password, many.Token, many.Secret and 2 more)", ""},
		{"attribute", `slog.Info("login", slog.Any("account", acc))`, 1, whole, ""},
		{"logger with attributes", `slog.With("account", acc).Info("login")`, 1, whole, ""},
		{"two values", `slog.Info("login", "account", acc, "client", renamed{Key: v})`, 2, whole, ""},
		{"package log", `log.Printf("login %+v", acc)`, 1, whole, "give the type a String method that leaves them out, or log only"},
		{"fmt", `fmt.Println(acc)`, 1, whole, "give the type a String method that"},
		{"zap Any", `logger.Info("login", zap.Any("account", acc))`, 1, whole, "give the type a MarshalLogObject method (zapcore.ObjectMarshaler) that"},
		{"zap Reflect", `logger.Info("login", zap.Reflect("account", acc))`, 1, whole, "give the type a MarshalJSON method that"},
		{"zap sugared Infow", `sugar.Infow("login", "account", acc)`, 1, whole, "MarshalLogObject"},
		{"zap sugared Infof", `sugar.Infof("login %+v", acc)`, 1, whole, "a String method"},
		{"zerolog Interface", `zl.Info().Interface("account", acc).Msg("login")`, 1, whole, "give the type a MarshalZerologObject method that"},
		{"zerolog Msgf", `zl.Info().Msgf("login %+v", acc)`, 1, whole, "a String method"},
		{"logrus WithField", `logrus.WithField("account", acc).Info("login")`, 1, whole, "log only the fields that are needed; if the field is not a secret, mark it //dovela:logsafe, or mark the statement"},
		{"logrus WithFields", `logrus.WithFields(logrus.Fields{"account": acc, "password": "***"}).Info("login")`, 1, whole, "log only the fields that are needed"},
		{"slog map literal", `slog.Info("login", "form", map[string]any{"account": acc, "n": len(v)})`, 1, whole, "LogValue"},
		{"map that is not a literal", `slog.Info("login", "holders", deep{}.In)`, 1, "type map[string][]*memory.holder " + whole + " (account.Password)", "log only the fields that are needed"},
		{"struct without a name", `slog.Info("login", "form", struct{ Password string }{v})`, 1, "type struct{Password string} " + whole + " (struct.Password)", "log only the fields that are needed"},
		{"local type", "type form struct{ Token string }\n\tslog.Info(\"login\", \"form\", form{v})", 1, "(form.Token)", "log only the fields that are needed"},
		{"logrus Infof", `logrus.Infof("login %+v", acc)`, 1, whole, "a String method"},

		{"field marked", `slog.Info("part", "part", marked{PIN: v, Salt: v})`, 0, "", ""},
		{"statement marked", "//dovela:logsafe the account is a test fixture\n\tslog.Info(\"login\", \"account\", acc)", 0, "", ""},
		{"type outside the layers", `slog.Info("request", "url", link)`, 0, "", ""},
		{"error and any", `slog.Info("login", "error", err, "value", anything, "who", st)`, 0, "", ""},
		{"boolean field", `slog.Info("login", "flags", flags{HasPassword: true})`, 0, "", ""},
		{"field that is not a secret", `slog.Info("login", "name", acc.Name)`, 0, "", ""},
		{"domain type without secrets", `slog.Info("note", "note", domain.Note{})`, 0, "", ""},
		{"named field reported once", `slog.Info("login", "password", acc.Password)`, 1, "a value that looks like a secret (password)", ""},
	}
	// Each diagnostic lies on the logged value.
	at := map[string]string{
		"struct":            "acc)",
		"pointer":           "&acc",
		"attribute":         "acc))",
		"two values":        "",
		"fmt":               "acc)",
		"zap Any":           "acc))",
		"logrus WithFields": "acc,",
		"slog map literal":  "acc,",
	}
	delete(at, "two values") // two places
	f, extra := logApp(t)
	res := runStmtsAt(t, f, memory, logParams, "DOV703", cases, at, extra...)
	// The hint names a method only for a type that can have one: not for a
	// slice, a map, a struct without a name or a type declared in a function.
	const method = "give the type a "
	named, other := 0, 0
	for _, d := range diagnosticsOf(res, "DOV703") {
		if !strings.Contains(d.Message, whole) {
			continue
		}
		unnamed := false
		for _, part := range []string{"type []", "type map[", "type struct{", "type memory.form "} {
			unnamed = unnamed || strings.Contains(d.Message, part)
		}
		switch {
		case unnamed && strings.Contains(d.Hint, method):
			t.Errorf("the hint gives a method to a type that cannot have one: %s", d)
		case unnamed:
			other++
		case strings.Contains(d.Hint, method):
			named++
		}
	}
	if named == 0 || other < 4 {
		t.Errorf("%d hints with a method and %d without one for the types that cannot have it, want some and at least 4", named, other)
	}
}

// TestLogWriters: a method of the type of a logged value stops DOV703 only
// when the logger at hand calls it.
func TestLogWriters(t *testing.T) {
	t.Parallel()
	cases := []stmtCase{
		{"String in slog", `slog.Info("login", "account", stringed{})`, 1, "", "LogValue"},
		{"String in fmt", `fmt.Println(stringed{})`, 0, "", ""},
		{"String in package log", `log.Println(stringed{})`, 0, "", ""},
		{"String in zap Any", `logger.Info("login", zap.Any("account", stringed{}))`, 0, "", ""},
		{"String in zap Reflect", `logger.Info("login", zap.Reflect("account", stringed{}))`, 1, "", "MarshalJSON"},
		{"String in zerolog Interface", `zl.Info().Interface("account", stringed{}).Msg("login")`, 1, "", ""},
		{"String in logrus WithField", `logrus.WithField("account", stringed{}).Info("login")`, 1, "", ""},

		{"LogValue in slog", `slog.Info("login", "account", valued{})`, 0, "", ""},
		{"LogValue in zap Any", `logger.Info("login", zap.Any("account", valued{}))`, 1, "", ""},
		{"LogValue in fmt", `fmt.Println(valued{})`, 1, "", ""},
		{"LogValue in package log", `log.Println(valued{})`, 1, "", ""},
		{"LogValue below the argument in slog", `slog.Info("login", "accounts", []valued{{}})`, 1, "", ""},
		{"LogValue with a pointer receiver, value in slog", `slog.Info("login", "account", ptrValued{})`, 1, "", ""},
		{"LogValue with a pointer receiver, pointer in slog", `slog.Info("login", "account", &ptrValued{})`, 0, "", ""},

		{"MarshalJSON in fmt", `fmt.Printf("%+v\n", jsoned{})`, 1, "", ""},
		{"MarshalJSON in zerolog Interface", `zl.Info().Interface("account", jsoned{}).Msg("login")`, 0, "", ""},
		{"MarshalJSON in zap Reflect", `logger.Info("login", zap.Reflect("account", jsoned{}))`, 0, "", ""},
		{"MarshalJSON in zap Any", `logger.Info("login", zap.Any("account", jsoned{}))`, 0, "", ""},
		{"MarshalJSON in slog", `slog.Info("login", "account", jsoned{})`, 1, "", ""},
		{"MarshalJSON below the argument in zap Any", `logger.Info("login", zap.Any("accounts", []jsoned{{}}))`, 0, "", ""},

		{"MarshalJSON and String in slog", `slog.Info("login", "account", jsonedStringed{})`, 0, "", ""},
		{"MarshalJSON and String in logrus WithField", `logrus.WithField("account", jsonedStringed{}).Info("login")`, 0, "", ""},
		{"MarshalJSON and String below the argument in slog", `slog.Info("login", "accounts", []jsonedStringed{{}})`, 0, "", ""},

		{"Error in slog", `slog.Info("login", "account", failed{})`, 0, "", ""},
		{"Error in logrus WithField", `logrus.WithField("account", failed{}).Info("login")`, 0, "", ""},
		{"Error in a logrus map", `logrus.WithFields(logrus.Fields{"password": failed{}}).Info("login")`, 0, "", ""},
		{"Error below the argument in slog", `slog.Info("login", "accounts", []failed{{}})`, 1, "", ""},
		{"Error in a logrus map, other key", `logrus.WithFields(logrus.Fields{"account": failed{}}).Info("login")`, 0, "", ""},
		{"LogValue in a slog map", `slog.Info("login", "form", map[string]any{"account": valued{}})`, 1, "", ""},

		{"MarshalLogObject in zap sugared Infow", `sugar.Infow("login", "account", zapped{})`, 0, "", ""},
		{"MarshalLogObject in zap sugared Infof", `sugar.Infof("login %+v", zapped{})`, 1, "", ""},
		{"MarshalLogObject in zap Object", `logger.Info("login", zap.Object("account", zapped{}))`, 0, "", ""},
		{"MarshalLogObject in slog", `slog.Info("login", "account", zapped{})`, 1, "", ""},

		{"MarshalZerologObject in zerolog Interface", `zl.Info().Interface("account", zeroed{}).Msg("login")`, 0, "", ""},
		{"MarshalZerologObject in zerolog Msgf", `zl.Info().Msgf("login %+v", zeroed{})`, 1, "", ""},

		{"methods of another shape in fmt", `fmt.Println(layout{})`, 1, "", ""},
		{"String below an exported field in fmt", `fmt.Println(wrapsExported{})`, 0, "", ""},
		{"String below an unexported field in fmt", `fmt.Println(wrapsUnexported{})`, 1, "(stringed.Password)", ""},
		{"String below an unexported field in zerolog", `zl.Info().Interface("account", wrapsUnexported{}).Msg("login")`, 0, "", ""},

		{"unexported secret field in zerolog Interface", `zl.Info().Interface("account", hidden{}).Msg("login")`, 0, "", ""},
		{"secret field hidden from JSON in zerolog Interface", `zl.Info().Interface("account", dashed{}).Msg("login")`, 0, "", ""},
		{"unexported secret field in zap Any", `logger.Info("login", zap.Any("account", hidden{}))`, 0, "", ""},
		{"embedded struct in zerolog Interface", `zl.Info().Interface("account", embedder{}).Msg("login")`, 1, "(account.Password)", ""},
		{"unexported secret field in fmt", `fmt.Println(hidden{})`, 1, "", ""},
		{"secret field hidden from JSON in fmt", `fmt.Println(dashed{})`, 1, "", ""},

		// A field whose type has MarshalJSON: only encoding/json calls it.
		{"field with MarshalJSON in fmt", `fmt.Printf("%+v\n", jsonField{})`, 1, "(jsonField.Password)", ""},
		{"field with MarshalJSON in package log", `log.Printf("%+v", jsonField{})`, 1, "(jsonField.Password)", ""},
		{"field with MarshalJSON in slog", `slog.Info("login", "account", jsonField{})`, 1, "(jsonField.Password)", ""},
		{"field with MarshalJSON in logrus WithField", `logrus.WithField("account", jsonField{}).Info("login")`, 1, "(jsonField.Password)", ""},
		{"field with MarshalJSON in zap sugared Infof", `sugar.Infof("login %+v", jsonField{})`, 1, "(jsonField.Password)", ""},
		{"field with MarshalJSON in zap Any", `logger.Info("login", zap.Any("account", jsonField{}))`, 0, "", ""},
		{"field with MarshalJSON in zap Reflect", `logger.Info("login", zap.Reflect("account", jsonField{}))`, 0, "", ""},
		{"field with MarshalJSON in zerolog Interface", `zl.Info().Interface("account", jsonField{}).Msg("login")`, 0, "", ""},
		// Behind a pointer, package fmt prints an address and encoding/json
		// calls the method.
		{"pointer field with MarshalJSON in slog", `slog.Info("login", "account", jsonPointerField{})`, 0, "", ""},
		{"pointer field with MarshalJSON in fmt", `fmt.Println(jsonPointerField{})`, 0, "", ""},

		// Package fmt follows a pointer only when it is the value that it
		// was given, and prints the address of any other. encoding/json
		// follows every pointer.
		{"pointer in fmt", `fmt.Println(&acc)`, 1, "type *memory.account has fields", ""},
		{"pointer to a slice in fmt", `fmt.Println(&[]account{acc})`, 1, "(account.Password)", ""},
		{"pointer in a struct in fmt", `fmt.Println(holder{Owner: &acc})`, 0, "", ""},
		{"pointer in a struct in package log", `log.Printf("%+v", holder{Owner: &acc})`, 0, "", ""},
		{"pointer in a struct in zap sugared Infof", `sugar.Infof("%+v", holder{Owner: &acc})`, 0, "", ""},
		{"pointer in a slice in fmt", `fmt.Println([]*account{&acc})`, 0, "", ""},
		{"pointer in a map in fmt", `fmt.Println(map[string]*account{"a": &acc})`, 0, "", ""},
		{"pointer to a pointer in fmt", "p := &acc\n\tfmt.Println(&p)", 0, "", ""},
		{"pointer in a map literal in fmt", `fmt.Println(map[string]any{"account": &acc})`, 0, "", ""},
		{"pointer in a map literal in logrus", `logrus.WithFields(logrus.Fields{"account": &acc}).Info("login")`, 1, "(account.Password)", ""},
		{"pointer in a struct in slog", `slog.Info("login", "holder", holder{Owner: &acc})`, 1, "(account.Password)", ""},
		{"pointer in a struct in zap Any", `logger.Info("login", zap.Any("holder", holder{Owner: &acc}))`, 1, "(account.Password)", ""},
		{"pointer in a slice in zerolog Interface", `zl.Info().Interface("accounts", []*account{&acc}).Msg("login")`, 1, "(account.Password)", ""},
		{"secret behind a pointer field in fmt", `fmt.Println(pinned{})`, 0, "", ""},
		{"secret behind a pointer field in slog", `slog.Info("part", "part", pinned{})`, 1, "(pinned.PIN)", ""},
		{"String on a pointer in a struct in fmt", `fmt.Println(holdsStringed{})`, 0, "", ""},
		{"String on a pointer in a struct in slog", `slog.Info("login", "holder", holdsStringed{})`, 1, "(pointerStringed.Password)", ""},

		// The verb decides which methods package fmt calls.
		{"String and %v", `fmt.Printf("%v %s %q\n", stringed{}, stringed{}, stringed{})`, 0, "", ""},
		{"String and %+v", `fmt.Printf("%+v\n", stringed{})`, 0, "", ""},
		{"String and %#v", `fmt.Printf("%#v\n", stringed{})`, 1, "(stringed.Password)", "log only the fields"},
		{"String and %#v in package log", `log.Printf("account: %#v", stringed{})`, 1, "(stringed.Password)", ""},
		{"String and %#v in zap sugared Infof", `sugar.Infof("account: %#v", stringed{})`, 1, "", ""},
		{"String and %#v in zerolog Msgf", `zl.Info().Msgf("account: %#v", stringed{})`, 1, "", ""},
		{"String and %#v in logrus Infof", `logrus.Infof("account: %#v", stringed{})`, 1, "", ""},
		{"String and %d", `fmt.Printf("%d\n", stringed{})`, 1, "", ""},
		{"String and %#v below the argument", `fmt.Printf("%#v\n", wrapsExported{})`, 1, "(stringed.Password)", ""},
		{"Error and %#v", `fmt.Printf("%#v\n", failed{})`, 1, "", ""},
		{"GoString and %#v", `fmt.Printf("%#v\n", goStringed{})`, 0, "", ""},
		{"GoString and %v", `fmt.Printf("%v\n", goStringed{})`, 1, "", ""},
		{"Format and %#v", `fmt.Printf("%#v %d\n", formatted{}, formatted{})`, 0, "", ""},
		{"Format in fmt", `fmt.Println(formatted{})`, 0, "", ""},
		{"type of the value", `fmt.Printf("%T\n", acc)`, 0, "", ""},
		{"type and value", `fmt.Printf("%T %v\n", acc, stringed{})`, 0, "", ""},
		{"width from an operand", `fmt.Printf("%*d %v\n", 5, 42, stringed{})`, 0, "", ""},
		{"precision from an operand", `fmt.Printf("%.*f %#v\n", 2, 1.5, stringed{})`, 1, "", ""},
		{"operand index, %#v", `fmt.Printf("%[2]v %[1]#v\n", stringed{}, valued{})`, 2, "", ""},
		{"operand index, %v", `fmt.Printf("%[2]d %[1]v\n", stringed{}, 42)`, 0, "", ""},
		{"operand used twice", `fmt.Printf("%[1]v %[1]#v\n", stringed{})`, 1, "", ""},
		{"percent sign", `fmt.Printf("100%% %v\n", stringed{})`, 0, "", ""},
		{"operand without a verb", `fmt.Printf("account\n", stringed{})`, 0, "", ""},
		{"format that is not a constant", `fmt.Printf(v, stringed{})`, 0, "", ""},
		{"key-value method with a message", `sugar.Infow("account: %#v", "account", stringed{})`, 0, "", ""},
	}
	f, extra := logApp(t)
	runStmts(t, f, memory, logParams, "DOV703", cases, extra...)
}

// TestDirectivePlacements: the placements that v1.3.0 gives a meaning to are
// silent in v1.2.0 terms: no DOV100 diagnostic, as before.
func TestDirectivePlacements(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, domain, "\tID   int64\n", "\tID   int64\n\t// PIN is the part number.\n\t//dovela:logsafe it is not a secret\n\tPIN string\n\tSalt string //dovela:logsafe the name of the dish\n")
	// //dovela:public on a statement, on a line of one and on a function.
	f.Replace(t, memory, "\tn, ok := s.notes[id]", "\t//dovela:public the text is written for the client\n\tn, ok := s.notes[id]")
	f.Replace(t, memory, "\t\treturn nil, domain.ErrNoteNotFound\n", "\t\treturn nil, domain.ErrNoteNotFound //dovela:public the text is written for the client\n")
	f.Replace(t, memory, "// NewStore returns a store with one note.\n", "// NewStore returns a store with one note.\n//\n//dovela:public the texts are written for the client\n")
	res := run(t, f)
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected diagnostic: %s", d)
	}
}

// v12Apps are applications that v1.2.0 accepts, with the constructs that
// the rules of v1.3.0 report.
func v12Apps(t *testing.T) map[string]func() *analyzer.Result {
	t.Helper()
	const logged = "\n// Login is what a login form sends.\ntype Login struct {\n\tUser     string\n\tPassword string\n}\n"
	return map[string]func() *analyzer.Result{
		"base": func() *analyzer.Result {
			f := testmod.Base()
			f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\t\"database/sql\"\n\t\"fmt\"\n\t\"log/slog\"\n")
			f.Replace(t, memory, "notes map[int64]domain.Note\n}", "notes map[int64]domain.Note\n\tdb    *sql.DB\n\towner string\n}")
			f.Replace(t, memory, "n, ok := s.notes[id]", "s.exec(ctx, \"DELETE FROM notes WHERE owner = '\"+s.owner+\"'\")\n\tpassword := s.owner\n\tfmt.Println(password)\n\tslog.Info(\"login\", \"form\", Login{})\n\tn, ok := s.notes[id]")
			f[memory] += logged + "\nfunc (s *Store) exec(ctx context.Context, q string) {\n\t_, _ = s.db.ExecContext(ctx, q)\n}\n"
			// What the rules of stage 3 report: the text of an error in a
			// detail, a public POST that reads a cookie, and a bearer
			// endpoint that takes an identifier in the query.
			f.Replace(t, memory, "\t\treturn nil, domain.ErrNoteNotFound\n", "\t\treturn nil, domain.ErrNoteNotFound.WithDetail(ctx.Err().Error())\n")
			f[rest] += "\n// SignOutInput is the input of SignOut.\ntype SignOutInput struct {\n\t// Session is the session.\n\tSession string `cookie:\"session\"`\n}\n\n" +
				"// SignOut ends the session.\n//\n//dovela:route POST /sign-out\n//dovela:security none\nfunc (h *NoteHandler) SignOut(ctx context.Context, in SignOutInput) error { return nil }\n" +
				"\n// MineInput is the input of Mine.\ntype MineInput struct {\n\t// Owner is the owner.\n\tOwner int64 `query:\"owner_id\"`\n}\n\n" +
				"// Mine lists the notes of an owner.\n//\n//dovela:route GET /mine\n//dovela:security bearer\nfunc (h *NoteHandler) Mine(ctx context.Context, in MineInput) ([]Note, error) { return nil, nil }\n"
			return run(t, f)
		},
		"gorm": func() *analyzer.Result {
			f := gormNotes(t, "gormdovela.Conn(ctx, s.db)")
			f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\t\"log/slog\"\n")
			f.Replace(t, memory, "notes map[int64]domain.Note\n\tdb    *gorm.DB\n}", "notes map[int64]domain.Note\n\tdb    *gorm.DB\n\towner string\n}")
			f.Replace(t, memory, "var rows []noteRow\n", "gormdovela.Conn(ctx, s.db).First(&noteRow{}, s.owner)\n\tscoped(gormdovela.Conn(ctx, s.db), \"owner = '\"+s.owner+\"'\").First(&noteRow{})\n\tslog.Info(\"login\", \"form\", Login{})\n\tvar rows []noteRow\n")
			f[memory] += logged + "\nfunc scoped(db *gorm.DB, cond string) *gorm.DB { return db.Where(cond) }\n"
			// A use case that queries with the handle itself.
			f.Replace(t, app, "\"example.com/notes/internal/ports\"", "\"example.com/notes/internal/ports\"\n\t\"gorm.io/gorm\"")
			f.Replace(t, app, "store ports.NoteStore\n}", "store ports.NoteStore\n\tdb    *gorm.DB\n}")
			f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\ts.db.First(&domain.Note{}, id)\n\treturn s.store.Find(ctx, id)")
			return runGorm(t, f)
		},
		"sqldovela": func() *analyzer.Result {
			f := sqlNotes(t, "s.row(ctx, \"SELECT id FROM notes WHERE owner = '\"+s.owner+\"'\")\n\tslog.Info(\"login\", \"form\", Login{})", logged+"\nfunc (s *Store) row(ctx context.Context, q string) {\n\t_ = sqldovela.Conn(ctx, s.db).QueryRowContext(ctx, q)\n}\n", true)
			f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\t\"log/slog\"\n")
			f.Replace(t, memory, "notes map[int64]domain.Note\n\tdb    *sql.DB\n}", "notes map[int64]domain.Note\n\tdb    *sql.DB\n\towner string\n\tconn  *pgx.Conn\n}")
			// A statement on a pgx connection, and a login that sets a
			// cookie in an application with http.idempotency.
			f.Replace(t, memory, "\t\"example.com/notes/internal/domain\"\n", "\t\"example.com/notes/internal/domain\"\n\t\"github.com/jackc/pgx/v5\"\n")
			f.Replace(t, memory, "\tn, ok := s.notes[id]", "\t_ = s.conn.Exec(ctx, \"DELETE FROM notes WHERE id = $1\", id)\n\tn, ok := s.notes[id]")
			withIdempotencyDocs(t, f)
			f["internal/rest/login.go"] = restSource("", "// Login signs in.\n//\n//dovela:route POST /login\n//dovela:header Set-Cookie The session.\nfunc (h *NoteHandler) Login(ctx context.Context) (dovela.Response[Note], error) {\n\treturn dovela.Response[Note]{}, nil\n}\n")
			return run(t, f, append(withLibs(t, f, "pgx"), "require github.com/LautaroTiamat/dovela/contrib/sqldovela v1.0.0",
				"replace github.com/LautaroTiamat/dovela/contrib/sqldovela => ./third_party/sqldovela")...)
		},
	}
}

// TestV12ApplicationsKeepTheirErrors: the rules of v1.3.0 add warnings to
// applications that v1.2.0 accepts, and no error: dovela check still passes.
func TestV12ApplicationsKeepTheirErrors(t *testing.T) {
	t.Parallel()
	// A part of the message of each diagnostic that v1.3.0 adds.
	added := []string{
		"which runs it as SQL",
		"as a condition runs as SQL",
		"has fields that look like secrets",
		"a value that looks like a secret (password)",
		"the text of an error goes to the client",
		"reads a cookie, takes no body",
		"addresses a resource by the query parameter owner_id",
		"queries the database outside the outbound layer",
		"which never joins the request's unit of work",
		"sets a cookie and accepts an Idempotency-Key",
	}
	want := map[string][]string{
		"base": {"which runs it as SQL", "has fields that look like secrets", "a value that looks like a secret (password)",
			"the text of an error goes to the client", "reads a cookie, takes no body", "addresses a resource by the query parameter owner_id"},
		"gorm":      {"which runs it as SQL", "as a condition runs as SQL", "has fields that look like secrets", "queries the database outside the outbound layer"},
		"sqldovela": {"which runs it as SQL", "has fields that look like secrets", "which never joins the request's unit of work", "sets a cookie and accepts an Idempotency-Key"},
	}
	for name, build := range v12Apps(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := build()
			found := map[string]bool{}
			for _, d := range res.Diagnostics {
				if d.Severity == analyzer.Error {
					t.Errorf("error diagnostic: %s", d)
				}
				for _, part := range added {
					if strings.Contains(d.Message, part) {
						found[part] = true
						if d.Severity != analyzer.Warning {
							t.Errorf("a diagnostic of v1.3.0 is not a warning: %s", d)
						}
					}
				}
			}
			for _, part := range want[name] {
				if !found[part] {
					t.Errorf("no diagnostic with %q; got %v", part, res.Diagnostics)
				}
			}
			if analyzer.HasErrors(res.Diagnostics) || res.Manifest == nil {
				t.Errorf("the application no longer passes: %v", res.Diagnostics)
			}
		})
	}
}

// TestLogCookieInputWhole: logging the whole input reports the fields that
// a cookie is bound to, whatever their names (DOV703).
func TestLogCookieInputWhole(t *testing.T) {
	t.Parallel()
	const session = "\t// The session.\n\tSession string `cookie:\"sid\"`"
	for name, c := range map[string]struct {
		field, log string
		want       string // a part of the message, or "" for no diagnostic
	}{
		"value":         {session, `slog.Info("renew", "in", in)`, "the logged value of type rest.GetNoteInput has fields that look like secrets (the cookie sid in GetNoteInput.Session), and the log gets them"},
		"pointer":       {session, `slog.Info("renew", "in", &in)`, "type *rest.GetNoteInput has fields that look like secrets (the cookie sid in GetNoteInput.Session)"},
		"fmt":           {session, `fmt.Printf("%+v\n", in)`, "(the cookie sid in GetNoteInput.Session)"},
		"Cookie header": {"\t// The cookies.\n\tRaw string `header:\"Cookie\"`", `slog.Info("renew", "in", in)`, "(the whole Cookie header in GetNoteInput.Raw)"},
		"a header":      {"\t// The session.\n\tSession string `header:\"X-Session\"`", `slog.Info("renew", "in", in)`, ""},
		"field marked":  {"\t// The theme.\n\t//dovela:logsafe it is a public preference\n\tTheme string `cookie:\"theme\"`", `slog.Info("renew", "in", in)`, ""},
		"statement":     {session, "//dovela:logsafe the session is a public preference\n\tslog.Info(\"renew\", \"in\", in)", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := withInput(t, c.field, "")
			f.Replace(t, rest, "\t\"context\"\n", "\t\"context\"\n\t\"fmt\"\n\t\"log/slog\"\n")
			f.Replace(t, rest, "\tn, err := h.notes.Note(ctx, in.ID)", "\t_, _ = fmt.Sprint, slog.Default\n\t"+c.log+"\n\tn, err := h.notes.Note(ctx, in.ID)")
			res := run(t, f)
			got := diagnosticsOf(res, "DOV703")
			switch {
			case analyzer.HasErrors(res.Diagnostics):
				t.Errorf("unexpected errors: %v", res.Diagnostics)
			case c.want == "" && len(got) != 0:
				t.Errorf("DOV703: %v, want none", got)
			case c.want != "" && (len(got) != 1 || !strings.Contains(got[0].Message, c.want) || got[0].Severity != analyzer.Warning):
				t.Errorf("DOV703: %v, want one warning with %q", got, c.want)
			}
		})
	}
}

// TestSQLTextMethodExpression: a GORM method called as a method expression
// is checked like the method call (DOV701). The call also gets the error of
// a query outside the unit of work, as in v1.2.0, so it has a test of its own.
func TestSQLTextMethodExpression(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		stmt, want string
	}{
		"built text":     {`(*gorm.DB).Where(db, "text = '"+text+"'")`, "the SQL text passed to (*gorm.DB).Where is built from values that are not constants"},
		"bare condition": {`(*gorm.DB).First(db, &domain.Note{}, text)`, "the string passed to (*gorm.DB).First as a condition runs as SQL"},
		"constant":       {`(*gorm.DB).Where(db, "done = 0")`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, extra := sinkApp(t)
			f[memory] += "\nfunc expression(db *gorm.DB, text string) {\n\t" + c.stmt + "\n}\n"
			got := diagnosticsOf(run(t, f, extra...), "DOV701")
			switch {
			case c.want == "" && len(got) != 0:
				t.Errorf("DOV701: %v, want none", got)
			case c.want != "" && (len(got) != 1 || !strings.Contains(got[0].Message, c.want) || got[0].Severity != analyzer.Warning):
				t.Errorf("DOV701: %v, want one warning with %q", got, c.want)
			}
		})
	}
}
