package analyzer_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// Stand-ins for the third-party packages that the security rules recognize.
// The analyzer matches them by import path and name, so a small module with
// the same path and the same signatures is enough: the real modules are not
// needed, and no go.mod of the repository requires them.

// libStub is a stub module: its path, its version and its files.
type libStub struct {
	module, version string
	files           testmod.Files
}

var libStubs = map[string]libStub{
	// gorm is gormStub with the calls that DOV701 knows and gormStub lacks.
	"gorm": {"gorm.io/gorm", "v1.0.0", testmod.Files{
		"go.mod":  gormStub["go.mod"],
		"gorm.go": gormStub["gorm.go"],
		"sinks.go": `package gorm

import "context"

// Take is a stub query.
func (db *DB) Take(dest any, conds ...any) *DB { return db }

// Last is a stub query.
func (db *DB) Last(dest any, conds ...any) *DB { return db }

// Find is a stub query.
func (db *DB) Find(dest any, conds ...any) *DB { return db }

// Delete is a stub statement.
func (db *DB) Delete(value any, conds ...any) *DB { return db }

// FirstOrInit is a stub query.
func (db *DB) FirstOrInit(dest any, conds ...any) *DB { return db }

// FirstOrCreate is a stub query.
func (db *DB) FirstOrCreate(dest any, conds ...any) *DB { return db }

// Exec is a stub statement.
func (db *DB) Exec(sql string, values ...any) *DB { return db }

// Expr is a stub SQL expression.
func Expr(expr string, args ...any) any { return nil }

// Preload is a stub.
func (db *DB) Preload(query string, args ...any) *DB { return db }

// Interface is a stub of the generics API, which gorm.G returns.
type Interface[T any] interface {
	Raw(sql string, values ...any) Interface[T]
	Exec(ctx context.Context, sql string, values ...any) error
	Where(query any, args ...any) Interface[T]
	First(ctx context.Context) (T, error)
	Delete(ctx context.Context) (int, error)
}
`,
	}},
	"sqlx": {"github.com/jmoiron/sqlx", "v1.0.0", testmod.Files{
		"go.mod": "module github.com/jmoiron/sqlx\n\ngo 1.26.0\n",
		"sqlx.go": `// Package sqlx is a test stub.
package sqlx

import "context"

// DB is a stub handle.
type DB struct{}

// Ext is a stub of the interfaces that the package functions take.
type Ext interface{ DriverName() string }

// DriverName is a stub.
func (db *DB) DriverName() string { return "" }

// Get is a stub.
func (db *DB) Get(dest any, query string, args ...any) error { return nil }

// Rebind is a stub.
func (db *DB) Rebind(query string) string { return query }

// BindNamed is a stub.
func (db *DB) BindNamed(query string, arg any) (string, []any, error) { return query, nil, nil }

// Get is a stub.
func Get(q Ext, dest any, query string, args ...any) error { return nil }

// GetContext is a stub.
func GetContext(ctx context.Context, q Ext, dest any, query string, args ...any) error { return nil }

// Select is a stub.
func Select(q Ext, dest any, query string, args ...any) error { return nil }

// SelectContext is a stub.
func SelectContext(ctx context.Context, q Ext, dest any, query string, args ...any) error { return nil }

// NamedExec is a stub.
func NamedExec(e Ext, query string, arg any) error { return nil }

// NamedExecContext is a stub.
func NamedExecContext(ctx context.Context, e Ext, query string, arg any) error { return nil }

// NamedQuery is a stub.
func NamedQuery(e Ext, query string, arg any) error { return nil }

// NamedQueryContext is a stub.
func NamedQueryContext(ctx context.Context, e Ext, query string, arg any) error { return nil }

// MustExec is a stub.
func MustExec(e Ext, query string, args ...any) {}

// MustExecContext is a stub.
func MustExecContext(ctx context.Context, e Ext, query string, args ...any) {}

// In is a stub.
func In(query string, args ...any) (string, []any, error) { return query, args, nil }

// Named is a stub.
func Named(query string, arg any) (string, []any, error) { return query, nil, nil }

// Rebind is a stub.
func Rebind(bindType int, query string) string { return query }

// Preparex is a stub.
func Preparex(p Ext, query string) error { return nil }

// PreparexContext is a stub.
func PreparexContext(ctx context.Context, p Ext, query string) error { return nil }

// BindNamed is a stub.
func BindNamed(bindType int, query string, arg any) (string, []any, error) { return query, nil, nil }
`,
	}},
	"pgx": {"github.com/jackc/pgx/v5", "v5.0.0", testmod.Files{
		"go.mod": "module github.com/jackc/pgx/v5\n\ngo 1.26.0\n",
		"pgx.go": `// Package pgx is a test stub.
package pgx

import "context"

// Batch is a stub.
type Batch struct{}

// Queue is a stub.
func (b *Batch) Queue(query string, arguments ...any) {}

// Conn is a stub.
type Conn struct{}

// Prepare is a stub.
func (c *Conn) Prepare(ctx context.Context, name, sql string) error { return nil }

// Exec is a stub.
func (c *Conn) Exec(ctx context.Context, sql string, arguments ...any) error { return nil }
`,
	}},
	"squirrel": {"github.com/Masterminds/squirrel", "v1.0.0", testmod.Files{
		"go.mod": "module github.com/Masterminds/squirrel\n\ngo 1.26.0\n",
		"squirrel.go": `// Package squirrel is a test stub.
package squirrel

// Sqlizer is a stub.
type Sqlizer interface {
	ToSql() (string, []any, error)
}

// Eq is a stub condition.
type Eq map[string]any

// ToSql is a stub.
func (Eq) ToSql() (string, []any, error) { return "", nil, nil }

// Builder is a stub of the builders of every statement.
type Builder struct{}

// ToSql is a stub.
func (b Builder) ToSql() (string, []any, error) { return "", nil, nil }

// Select is a stub.
func Select(columns ...string) Builder { return Builder{} }

// Insert is a stub.
func Insert(into string) Builder { return Builder{} }

// Replace is a stub.
func Replace(into string) Builder { return Builder{} }

// Update is a stub.
func Update(table string) Builder { return Builder{} }

// Delete is a stub.
func Delete(from string) Builder { return Builder{} }

// Expr is a stub.
func Expr(sql string, args ...any) Sqlizer { return Builder{} }

// ConcatExpr is a stub.
func ConcatExpr(parts ...any) Sqlizer { return Builder{} }

// Columns is a stub.
func (b Builder) Columns(columns ...string) Builder { return b }

// Column is a stub.
func (b Builder) Column(column any, args ...any) Builder { return b }

// Options is a stub.
func (b Builder) Options(options ...string) Builder { return b }

// From is a stub.
func (b Builder) From(from string) Builder { return b }

// Into is a stub.
func (b Builder) Into(into string) Builder { return b }

// Table is a stub.
func (b Builder) Table(table string) Builder { return b }

// Join is a stub.
func (b Builder) Join(join string, rest ...any) Builder { return b }

// LeftJoin is a stub.
func (b Builder) LeftJoin(join string, rest ...any) Builder { return b }

// RightJoin is a stub.
func (b Builder) RightJoin(join string, rest ...any) Builder { return b }

// InnerJoin is a stub.
func (b Builder) InnerJoin(join string, rest ...any) Builder { return b }

// CrossJoin is a stub.
func (b Builder) CrossJoin(join string, rest ...any) Builder { return b }

// JoinClause is a stub.
func (b Builder) JoinClause(pred any, args ...any) Builder { return b }

// Where is a stub.
func (b Builder) Where(pred any, args ...any) Builder { return b }

// Having is a stub.
func (b Builder) Having(pred any, rest ...any) Builder { return b }

// OrderBy is a stub.
func (b Builder) OrderBy(orderBys ...string) Builder { return b }

// OrderByClause is a stub.
func (b Builder) OrderByClause(pred any, args ...any) Builder { return b }

// GroupBy is a stub.
func (b Builder) GroupBy(groupBys ...string) Builder { return b }

// Prefix is a stub.
func (b Builder) Prefix(sql string, args ...any) Builder { return b }

// Suffix is a stub.
func (b Builder) Suffix(sql string, args ...any) Builder { return b }

// Set is a stub.
func (b Builder) Set(column string, value any) Builder { return b }

// Values is a stub.
func (b Builder) Values(values ...any) Builder { return b }

// Limit is a stub.
func (b Builder) Limit(limit uint64) Builder { return b }

// FromSelect is a stub.
func (b Builder) FromSelect(from Builder, alias string) Builder { return b }

// Alias is a stub.
func Alias(expr Sqlizer, alias string) Sqlizer { return expr }

// CaseBuilder is a stub.
type CaseBuilder struct{}

// Case is a stub.
func Case(what ...any) CaseBuilder { return CaseBuilder{} }

// When is a stub.
func (b CaseBuilder) When(when any, then any) CaseBuilder { return b }

// Else is a stub.
func (b CaseBuilder) Else(expr any) CaseBuilder { return b }
`,
	}},
	"goqu": {"github.com/doug-martin/goqu/v9", "v9.0.0", testmod.Files{
		"go.mod": "module github.com/doug-martin/goqu/v9\n\ngo 1.26.0\n",
		"goqu.go": `// Package goqu is a test stub.
package goqu

// Ex is a stub condition.
type Ex map[string]any

// Dataset is a stub.
type Dataset struct{}

// From is a stub.
func From(table ...any) *Dataset { return &Dataset{} }

// Where is a stub.
func (d *Dataset) Where(expressions ...any) *Dataset { return d }

// L is a stub.
func L(sql string, args ...any) any { return nil }

// Literal is a stub.
func Literal(sql string, args ...any) any { return nil }

// I is a stub: an identifier, which goqu quotes.
func I(ident string) any { return nil }
`,
	}},
	"zap": {"go.uber.org/zap", "v1.0.0", testmod.Files{
		"go.mod": "module go.uber.org/zap\n\ngo 1.26.0\n",
		"zap.go": `// Package zap is a test stub.
package zap

import "fmt"

// Field is a stub.
type Field struct {
	Key       string
	Interface any
}

// ObjectMarshaler is a stub of zapcore.ObjectMarshaler.
type ObjectMarshaler interface {
	MarshalLogObject(enc any) error
}

// Logger is a stub.
type Logger struct{}

// Info is a stub.
func (l *Logger) Info(msg string, fields ...Field) {}

// Error is a stub.
func (l *Logger) Error(msg string, fields ...Field) {}

// With is a stub.
func (l *Logger) With(fields ...Field) *Logger { return l }

// SugaredLogger is a stub.
type SugaredLogger struct{}

// Info is a stub.
func (s *SugaredLogger) Info(args ...any) {}

// Infof is a stub.
func (s *SugaredLogger) Infof(template string, args ...any) {}

// Infow is a stub.
func (s *SugaredLogger) Infow(msg string, keysAndValues ...any) {}

// With is a stub.
func (s *SugaredLogger) With(args ...any) *SugaredLogger { return s }

// String is a stub.
func String(key, val string) Field { return Field{} }

// Bool is a stub.
func Bool(key string, val bool) Field { return Field{} }

// Any is a stub.
func Any(key string, value any) Field { return Field{} }

// Reflect is a stub.
func Reflect(key string, val any) Field { return Field{} }

// Stringer is a stub.
func Stringer(key string, val fmt.Stringer) Field { return Field{} }

// Object is a stub.
func Object(key string, val ObjectMarshaler) Field { return Field{} }

// Error is a stub.
func Error(err error) Field { return Field{} }

// Stringers is a stub.
func Stringers[T fmt.Stringer](key string, values []T) Field { return Field{} }
`,
	}},
	"zerolog": {"github.com/rs/zerolog", "v1.0.0", testmod.Files{
		"go.mod": "module github.com/rs/zerolog\n\ngo 1.26.0\n",
		"zerolog.go": `// Package zerolog is a test stub.
package zerolog

// Logger is a stub.
type Logger struct{}

// Info is a stub.
func (l Logger) Info() *Event { return &Event{} }

// Printf is a stub.
func (l Logger) Printf(format string, v ...any) {}

// Event is a stub.
type Event struct{}

// Str is a stub.
func (e *Event) Str(key, val string) *Event { return e }

// Interface is a stub.
func (e *Event) Interface(key string, i any) *Event { return e }

// Err is a stub.
func (e *Event) Err(err error) *Event { return e }

// Msg is a stub.
func (e *Event) Msg(msg string) {}

// Msgf is a stub.
func (e *Event) Msgf(format string, v ...any) {}
`,
		"log/log.go": `// Package log is a test stub.
package log

import "github.com/rs/zerolog"

// Info is a stub.
func Info() *zerolog.Event { return &zerolog.Event{} }

// Printf is a stub.
func Printf(format string, v ...any) {}
`,
	}},
	"logrus": {"github.com/sirupsen/logrus", "v1.0.0", testmod.Files{
		"go.mod": "module github.com/sirupsen/logrus\n\ngo 1.26.0\n",
		"logrus.go": `// Package logrus is a test stub.
package logrus

// Fields is a stub.
type Fields map[string]interface{}

// Entry is a stub.
type Entry struct{}

// Info is a stub.
func (e *Entry) Info(args ...interface{}) {}

// WithField is a stub.
func WithField(key string, value interface{}) *Entry { return &Entry{} }

// WithFields is a stub.
func WithFields(fields Fields) *Entry { return &Entry{} }

// WithError is a stub.
func WithError(err error) *Entry { return &Entry{} }

// Info is a stub.
func Info(args ...interface{}) {}

// Infof is a stub.
func Infof(format string, args ...interface{}) {}
`,
	}},
}

// withLibs adds the stub modules to f and returns the go.mod lines that make
// the application use them.
func withLibs(t testing.TB, f testmod.Files, names ...string) []string {
	t.Helper()
	var lines []string
	for _, name := range names {
		lib, ok := libStubs[name]
		if !ok {
			t.Fatalf("no stub named %q", name)
		}
		for p, content := range lib.files {
			f["third_party/"+name+"/"+p] = content
		}
		lines = append(lines, "require "+lib.module+" "+lib.version, "replace "+lib.module+" => ./third_party/"+name)
	}
	return lines
}

// stmtCase is one statement of a batch (see runStmts).
type stmtCase struct {
	name, stmt string
	want       int    // diagnostics of the rule in the function of the statement
	message    string // when set, a part of the message of each of them
	hint       string // when set, a part of the hint of each of them
}

// runStmts writes each statement of cases into a function of its own, with
// the parameters params, at the end of the file path of f, runs the analyzer
// once, and checks case by case how many diagnostics of rule lie in the
// function. No diagnostic may be an error.
func runStmts(t *testing.T, f testmod.Files, path, params, rule string, cases []stmtCase, gomodExtra ...string) *analyzer.Result {
	t.Helper()
	return runStmtsAt(t, f, path, params, rule, cases, nil, gomodExtra...)
}

// runStmtsAt is runStmts with the places of the diagnostics: at gives, by the
// name of a case, the text in its statement where every diagnostic of the
// case must start, line and column.
func runStmtsAt(t *testing.T, f testmod.Files, path, params, rule string, cases []stmtCase, at map[string]string, gomodExtra ...string) *analyzer.Result {
	t.Helper()
	names := map[string]bool{}
	for _, c := range cases {
		if names[c.name] {
			t.Fatalf("two cases named %q", c.name)
		}
		names[c.name] = true
	}
	for name := range at {
		if !names[name] {
			t.Fatalf("a place for %q, which is not a case", name)
		}
	}
	type span struct{ from, to int }
	spans := make([]span, len(cases))
	for i, c := range cases {
		from := strings.Count(f[path], "\n") + 1
		f[path] += fmt.Sprintf("\nfunc stmt%d(%s) {\n\t%s\n}\n", i, params, c.stmt)
		spans[i] = span{from, strings.Count(f[path], "\n")}
	}
	res := run(t, f, gomodExtra...)
	for _, d := range res.Diagnostics {
		if d.Severity == analyzer.Error {
			t.Errorf("unexpected error: %s", d)
		}
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The statement starts on the second line after spans[i].from,
			// behind one tab.
			line, column := 0, 0
			if part, ok := at[c.name]; ok {
				text := "\t" + c.stmt
				k := strings.Index(text, part)
				if k < 0 {
					t.Fatalf("%q is not in the statement", part)
				}
				line = spans[i].from + 2 + strings.Count(text[:k], "\n")
				column = k - strings.LastIndex(text[:k], "\n")
			}
			var got []string
			for _, d := range diagnosticsOf(res, rule) {
				if d.Pos.Filename != path || d.Pos.Line < spans[i].from || d.Pos.Line > spans[i].to {
					continue
				}
				got = append(got, d.String())
				if line != 0 && (d.Pos.Line != line || d.Pos.Column != column) {
					t.Errorf("diagnostic at %d:%d, want %d:%d, at %q: %s", d.Pos.Line, d.Pos.Column, line, column, at[c.name], d)
				}
				if c.message != "" && !strings.Contains(d.Message, c.message) {
					t.Errorf("message %q, want it to contain %q", d.Message, c.message)
				}
				if c.hint != "" && !strings.Contains(d.Hint, c.hint) {
					t.Errorf("hint %q, want it to contain %q", d.Hint, c.hint)
				}
			}
			if len(got) != c.want {
				t.Errorf("%d %s diagnostics for\n\t%s\nwant %d; got:\n%s", len(got), rule, c.stmt, c.want, strings.Join(got, "\n"))
			}
		})
	}
	return res
}
