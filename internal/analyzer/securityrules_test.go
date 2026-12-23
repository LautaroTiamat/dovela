package analyzer_test

import (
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
			f.Replace(t, rest, "n, err := h.notes.Note(ctx, in.ID)", "_ = auth.Caller(ctx)\n\tn, err := h.notes.Note(ctx, in.ID)")
		}, 0},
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
		{"not a log", "password := v\n\tfmt.Println(password)", 0},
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
