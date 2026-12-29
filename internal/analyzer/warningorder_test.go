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

// orderApp is an application with what the rules DOV501, DOV502, DOV700 and
// DOV704 to DOV706 report, in three files of declarations. With reversed, the
// declarations of each file come in the opposite order.
func orderApp(t *testing.T, reversed bool) (testmod.Files, []string) {
	t.Helper()
	f, extra := handleApp(t, "", true)
	withIdempotencyDocs(t, f)
	f.Replace(t, app, "\t\"example.com/notes/internal/ports\"\n", "\t\"database/sql\"\n\n\t\"example.com/notes/internal/ports\"\n")
	f.Replace(t, app, "\tpool  *pgxpool.Pool\n}", "\tpool  *pgxpool.Pool\n\tdb    *sql.DB\n}")
	file := func(header string, decls ...string) string {
		if reversed {
			slices.Reverse(decls)
		}
		return header + "\n" + strings.Join(decls, "\n")
	}
	f["internal/memory/more.go"] = file("package memory\n\nimport (\n\t\"context\"\n\n\t\"example.com/notes/internal/domain\"\n\t\"github.com/LautaroTiamat/dovela/fault\"\n\t\"github.com/jackc/pgx/v5/pgxpool\"\n)\n",
		"func (s *Store) purge(ctx context.Context) error { return forward(ctx, s.pool) }\n",
		"func forward(ctx context.Context, pool *pgxpool.Pool) error { return forwardLate(ctx, pool) }\n",
		"func forwardLate(ctx context.Context, pool *pgxpool.Pool) error { return runLate(ctx, pool) }\n",
		"func runLate(ctx context.Context, pool *pgxpool.Pool) error { return pool.Exec(ctx, \"DELETE FROM notes\") }\n",
		"func (s *Store) detail(err error) *fault.Error { return domain.ErrNoteNotFound.WithDetail(err.Error()) }\n",
		"func (s *Store) count(ctx context.Context) error { return s.dbx.Get(nil, \"SELECT 1\") }\n",
		"func (s *Store) again(ctx context.Context) error { return forwardLate(ctx, s.pool) }\n",
	)
	f["internal/app/more.go"] = file("package app\n\nimport (\n\t\"context\"\n\n\t\"example.com/notes/internal/domain\"\n\t\"github.com/LautaroTiamat/dovela/fault\"\n)\n",
		"// Sweep removes the notes.\nfunc (s *Service) Sweep(ctx context.Context) { _, _ = s.db.ExecContext(ctx, \"DELETE FROM notes\") }\n",
		"// Touch marks the notes.\nfunc (s *Service) Touch(ctx context.Context) error { return s.pool.Exec(ctx, \"UPDATE notes SET seen = 1\") }\n",
		"func (s *Service) extend(err error) *fault.Error {\n\treturn domain.ErrNoteNotFound.WithExtension(\"cause\", err.Error())\n}\n",
	)
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\tif err := s.Touch(ctx); err != nil {\n\t\treturn nil, s.extend(err)\n\t}\n\ts.Sweep(ctx)\n\treturn s.store.Find(ctx, id)")
	f["internal/rest/more.go"] = file("package rest\n\nimport (\n\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela\"\n)\n",
		"// Login signs in.\n//\n//dovela:route POST /login\n//dovela:header Set-Cookie The session.\nfunc (h *NoteHandler) Login(ctx context.Context) (dovela.Response[Note], error) {\n\treturn dovela.Response[Note]{}, nil\n}\n",
		"// SignOutInput is the input of SignOut.\ntype SignOutInput struct {\n\t// Session is the session.\n\tSession string `cookie:\"session\"`\n}\n\n"+
			"// SignOut ends the session.\n//\n//dovela:route POST /sign-out\n//dovela:security none\nfunc (h *NoteHandler) SignOut(ctx context.Context, in SignOutInput) error { return nil }\n",
		"// MineInput is the input of Mine.\ntype MineInput struct {\n\t// Owner is the owner.\n\tOwner int64 `query:\"owner_id\"`\n}\n\n"+
			"// Mine lists the notes of an owner.\n//\n//dovela:route GET /mine\n//dovela:security bearer\nfunc (h *NoteHandler) Mine(ctx context.Context, in MineInput) ([]Note, error) { return nil, nil }\n",
		"// MoveInput is the input of Move.\ntype MoveInput struct {\n\t// Body names the note.\n\tBody Note `body:\"\"`\n}\n\n"+
			"// Move moves a note.\n//\n//dovela:route PUT /move\n//dovela:security bearer\nfunc (h *NoteHandler) Move(ctx context.Context, in MoveInput) error { return nil }\n",
	)
	return f, extra
}

// TestWarningsIgnoreDeclarationOrder: the warnings of DOV501, DOV502, DOV700
// and DOV704 to DOV706, and the places that the manifest names, do not depend
// on the order of the declarations in a file, nor on the run.
func TestWarningsIgnoreDeclarationOrder(t *testing.T) {
	t.Parallel()
	// A diagnostic without its line: the rule, the texts, and the source
	// line and column where it starts.
	shape := func(f testmod.Files, res *analyzer.Result) []string {
		var out []string
		for _, d := range res.Diagnostics {
			if d.Severity != analyzer.Warning {
				t.Errorf("unexpected error: %s", d)
			}
			line := strings.Split(f[d.Pos.Filename], "\n")[d.Pos.Line-1]
			out = append(out, fmt.Sprintf("%s|%s|%s|%s|%s|%d", d.Rule, d.Message, d.Hint, d.Pos.Filename, strings.TrimSpace(line), d.Pos.Column))
		}
		slices.Sort(out)
		return out
	}
	// The places of the manifest without their lines.
	places := func(res *analyzer.Result) []string {
		strip := func(list []string) string {
			var out []string
			for _, e := range list {
				file, rest, _ := strings.Cut(e, ":")
				_, rest, _ = strings.Cut(rest, " ")
				out = append(out, file+" "+rest)
			}
			slices.Sort(out)
			return strings.Join(out, "; ")
		}
		out := []string{"all: " + strip(res.Manifest.Simulation.Warnings)}
		for _, ep := range res.Manifest.Endpoints {
			out = append(out, fmt.Sprintf("%s (simulable %v): %s", ep.ID, ep.Simulable, strip(ep.SimulationWarnings)))
		}
		slices.Sort(out)
		return out
	}
	f, extra := orderApp(t, false)
	res := run(t, f, extra...)
	want, wantPlaces := shape(f, res), places(res)
	counts := map[string]int{}
	for _, d := range res.Diagnostics {
		counts[d.Rule]++
	}
	for rule, n := range map[string]int{"DOV501": 1, "DOV502": 4, "DOV700": 2, "DOV704": 1, "DOV705": 1, "DOV706": 2} {
		if counts[rule] != n {
			t.Errorf("%d %s diagnostics, want %d: %v", counts[rule], rule, n, res.Diagnostics)
		}
	}
	if len(res.Manifest.Simulation.Warnings) != 5 {
		t.Errorf("simulation.warnings: %q, want the five places of DOV501 and DOV502", res.Manifest.Simulation.Warnings)
	}
	// The endpoint of the base application reaches Touch and Sweep.
	if got := endpoint(res.Manifest, "notes.get").SimulationWarnings; len(got) != 2 {
		t.Errorf("simulation_warnings of notes.get: %q, want the places of Sweep and Touch", got)
	}

	g, extra := orderApp(t, true)
	if g["internal/memory/more.go"] == f["internal/memory/more.go"] {
		t.Fatal("the declarations were not reversed")
	}
	res = run(t, g, extra...)
	if got := shape(g, res); !slices.Equal(got, want) {
		t.Errorf("the diagnostics depend on the order of the declarations:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := places(res); !slices.Equal(got, wantPlaces) {
		t.Errorf("the places of the manifest depend on the order of the declarations:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantPlaces, "\n"))
	}

	// The same application, analyzed again and again: the same bytes.
	dir := testmod.Write(t, f, extra...)
	var first string
	for i := range 4 {
		res := analyze(t, dir)
		data, err := json.Marshal(res.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for _, d := range res.Diagnostics {
			b.WriteString(d.String() + "\n")
		}
		b.Write(data)
		if i == 0 {
			first = b.String()
		} else if b.String() != first {
			t.Fatalf("run %d differs from the first", i)
		}
	}
}
