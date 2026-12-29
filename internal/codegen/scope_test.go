package codegen_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// whereTypes is a body with a rule of v1.3.0 in every place that generated
// validation reaches, and types that are sent with the same rules.
const whereTypes = `package rest

import "context"

// Emb is embedded by its name.
type Emb struct {
	// E of it.
	E string ~json:"e" validate:"uuid"~
}

// PtrEmb is embedded through a pointer.
type PtrEmb struct {
	// P of it.
	P string ~json:"p" validate:"uuid"~
}

type hiddenEmb struct {
	// H of it.
	H string ~json:"h" validate:"uuid"~
}

// Item is under a named list type, after a rule that only warns.
type Item struct {
	// N has a rule of v1.2.0 that does not fit it: a warning there.
	N int ~json:"n" validate:"email"~
	// ID comes after it.
	ID string ~json:"id" validate:"uuid"~
EXTRA}

// Items is a named list.
type Items []Item

// Box has a field of its argument.
type Box[T any] struct {
	// Item of it.
	Item T ~json:"item"~
}

// Boxed is in a box.
type Boxed struct {
	// ID of it.
	ID string ~json:"id" validate:"uuid"~
}

// Where is a body.
type Where struct {
	Emb
	*PtrEmb
	hiddenEmb
	// Direct of it.
	Direct string ~json:"direct" validate:"uuid"~
	// Anon of it.
	Anon struct {
		// ID of it.
		ID string ~json:"id" validate:"uuid"~
	} ~json:"anon"~
	// Items of it.
	Items Items ~json:"items"~
	// Box of it.
	Box Box[Boxed] ~json:"box"~
	// ByKey of it.
	ByKey map[string][1]Boxed ~json:"by_key"~
}

// WhereOut is only sent. It embeds a type that is read, and has another as a
// field.
type WhereOut struct {
	Emb
	// Extra of it.
	Extra string ~json:"extra" validate:"uuid"~
	// Boxed of it.
	Boxed Boxed ~json:"boxed"~
	// Anon of it.
	Anon struct {
		// ID of it.
		ID string ~json:"id" validate:"uuid"~
	} ~json:"anon"~
}

// WhereInput is the input of PutWhere.
type WhereInput struct {
	// Body is read.
	Body Where ~body:""~
}

// PutWhere reads one and sends the other.
//
//dovela:route POST /where
func (h *NoteHandler) PutWhere(ctx context.Context, in WhereInput) (WhereOut, error) {
	return WhereOut{}, nil
}

// LooseInput is the input of PutLoose.
type LooseInput struct {
	// Body is a list of structs without a name.
	Body []struct {
		// ID of it.
		ID string ~json:"id" validate:"uuid"~
	} ~body:""~
}

// PutLoose reads structs that no named type holds.
//
//dovela:route POST /loose
func (h *NoteHandler) PutLoose(ctx context.Context, in LooseInput) error { return nil }
`

// Two types that are both read and sent. Early is sent by a handler that comes
// before the one that reads it, and Late the other way round.
const (
	bothFirst = `package rest

import "context"

// Early is sent here and read in the other file.
type Early struct {
	// ID of it.
	ID string ~json:"id" validate:"required,uuid"~
	// Tags of it.
	Tags []string ~json:"tags" validate:"max=3,unique,each,alnum"~
}

// GetEarly sends it.
//
//dovela:route GET /early
func (h *NoteHandler) GetEarly(ctx context.Context) (Early, error) { return Early{}, nil }

// LateInput is the input of PutLate.
type LateInput struct {
	// Body is read.
	Body Late ~body:""~
}

// PutLate reads it.
//
//dovela:route POST /late
func (h *NoteHandler) PutLate(ctx context.Context, in LateInput) error { return nil }
`
	bothLast = `package rest

import "context"

// Late is read in the other file and sent here.
type Late struct {
	// ID of it.
	ID string ~json:"id" validate:"required,uuid"~
	// Tags of it.
	Tags []string ~json:"tags" validate:"max=3,unique,each,alnum"~
}

// GetLate sends it.
//
//dovela:route GET /zlate
func (h *NoteHandler) GetLate(ctx context.Context) ([]Late, error) { return nil, nil }

// EarlyInput is the input of PutEarly.
type EarlyInput struct {
	// Body is read.
	Body map[string]Early ~body:""~
}

// PutEarly reads it.
//
//dovela:route POST /zearly
func (h *NoteHandler) PutEarly(ctx context.Context, in EarlyInput) error { return nil }
`
)

func whereApp(extra string) testmod.Files {
	f := testmod.Base()
	f["internal/rest/where.go"] = tick(strings.Replace(whereTypes, "EXTRA", extra, 1))
	f["internal/rest/a_first.go"] = tick(bothFirst)
	f["internal/rest/z_last.go"] = tick(bothLast)
	return f
}

// property returns the schema of the property at path (names joined by ".")
// of the component named root.
func property(t *testing.T, m *model.Manifest, root, path string) model.Schema {
	t.Helper()
	s := schemaNamed(t, m, root)
	for _, name := range strings.Split(path, ".") {
		found := false
		for _, p := range s.Properties {
			if p.Name == name {
				s, found = p.Schema, true
				break
			}
		}
		if !found {
			t.Fatalf("%s has no property %s", root, path)
		}
	}
	return s
}

// TestRulesCountWhereTheyAreChecked: a tag of v1.3.0 is in the documents of a
// type exactly where generated code checks it. Every place of a body that the
// validation reaches has the rule in its schema and refuses a value that
// breaks it; a type that is only sent has neither, also when it embeds a type
// that is read; and a type that is both read and sent has both, whichever
// handler comes first.
func TestRulesCountWhereTheyAreChecked(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	const id = `"123e4567-e89b-12d3-a456-426614174000"`
	f := whereApp("")
	withRequests(f,
		"{`POST`, `/where`, `{}`, `200`}",
		"{`POST`, `/where`, `{\"e\":"+id+",\"p\":"+id+",\"h\":"+id+",\"direct\":"+id+",\"anon\":{\"id\":"+id+"},\"items\":[{\"id\":"+id+"}],\"box\":{\"item\":{\"id\":"+id+"}},\"by_key\":{\"k\":[{\"id\":"+id+"}]}}`, `200`}",
		"{`POST`, `/where`, `{\"e\":\"x\"}`, `400 e`}",
		"{`POST`, `/where`, `{\"p\":\"x\"}`, `400 p`}",
		"{`POST`, `/where`, `{\"h\":\"x\"}`, `400 h`}",
		"{`POST`, `/where`, `{\"direct\":\"x\"}`, `400 direct`}",
		"{`POST`, `/where`, `{\"anon\":{\"id\":\"x\"}}`, `400 anon.id`}",
		"{`POST`, `/where`, `{\"items\":[{\"id\":"+id+"},{\"id\":\"x\"}]}`, `400 items[1].id`}",
		"{`POST`, `/where`, `{\"box\":{\"item\":{\"id\":\"x\"}}}`, `400 box.item.id`}",
		"{`POST`, `/where`, `{\"by_key\":{\"k\":[{\"id\":\"x\"}]}}`, `400 by_key[k][0].id`}",
		"{`POST`, `/loose`, `[{\"id\":"+id+"}]`, `204`}",
		"{`POST`, `/loose`, `[{\"id\":\"x\"}]`, `400 [0].id`}",
		"{`POST`, `/late`, `{\"id\":"+id+",\"tags\":[\"a\",\"b\"]}`, `204`}",
		"{`POST`, `/late`, `{\"id\":\"x\",\"tags\":[\"a\",\"a\",\"-\"]}`, `400 id tags tags[2]`}",
		"{`POST`, `/late`, `{}`, `400 id`}",
		"{`POST`, `/zearly`, `{\"k\":{\"id\":"+id+"}}`, `204`}",
		"{`POST`, `/zearly`, `{\"k\":{\"id\":\"x\",\"tags\":[\"a\",\"a\",\"-\"]}}`, `400 [k].id [k].tags [k].tags[2]`}",
		"{`GET`, `/early`, ``, `200`}",
		"{`GET`, `/zlate`, ``, `200`}",
	)
	// The analysis warns about Item.N, a rule of v1.2.0, and stops there
	// under the named list type, as it did.
	dir, m, _ := analyzed(t, f)
	goRun(t, dir, "vet", "./...")
	goRun(t, dir, "test", "-count=1", "./internal/e2e")

	for _, at := range [][2]string{{"Where", "e"}, {"Where", "p"}, {"Where", "h"}, {"Where", "direct"}, {"Where", "anon.id"}, {"Item", "id"}, {"Boxed", "id"}, {"Early", "id"}, {"Late", "id"}} {
		if s := property(t, m, at[0], at[1]); s.Format != "uuid" {
			t.Errorf("%s.%s is checked as a UUID, and its schema says %+v", at[0], at[1], s)
		}
	}
	// The structs of a body that have no name are read, so they take the rule.
	for _, ep := range m.Endpoints {
		if ep.Path != "/loose" {
			continue
		}
		if s := ep.Body.Schema; s == nil || s.Items == nil || len(s.Items.Properties) != 1 || s.Items.Properties[0].Schema.Format != "uuid" {
			t.Errorf("the body of /loose: %+v", ep.Body)
		}
	}
	for _, name := range []string{"Early", "Late"} {
		id, tags := property(t, m, name, "id"), property(t, m, name, "tags")
		if id.Nullable || !tags.UniqueItems || *tags.MaxItems != 3 || tags.Items.Pattern != "^[A-Za-z0-9]+$" {
			t.Errorf("%s: id %+v, tags %+v, items %+v", name, id, tags, tags.Items)
		}
		if !slices.Contains(schemaNamed(t, m, name).Required, "id") {
			t.Errorf("%s.id is not required in its schema", name)
		}
	}
	// What is only sent says nothing, as in v1.2.0: its own fields, and the
	// fields of the type that it embeds, which are its own in the JSON.
	for _, path := range []string{"e", "extra", "anon.id"} {
		if s := property(t, m, "WhereOut", path); s.Format != "" {
			t.Errorf("WhereOut.%s is only sent, and its schema says %+v", path, s)
		}
	}
	if s := property(t, m, "WhereOut", "boxed"); s.Ref != "Boxed" {
		t.Errorf("WhereOut.boxed: %+v", s)
	}
}

// TestRulesUnderANamedListAreChecked: under a named list type the analysis
// stops at the first rule of v1.2.0 that it only warns about, so it may not
// see the fields after it. The generator reads them, and a tag of v1.3.0 there
// is checked before any code is written: one that does not fit its field
// stops the generation, as an unknown rule did in v1.2.0.
func TestRulesUnderANamedListAreChecked(t *testing.T) {
	t.Parallel()
	for extra, want := range map[string]string{
		"\t// M of it.\n\tM int ~json:\"m\" validate:\"uuid\"~\n":                  "field M: rule uuid applies to strings",
		"\t// M of it.\n\tM []string ~json:\"m\" validate:\"unique\"~\n":           "field M: rule unique needs max or len on the same list",
		"\t// M of it.\n\tM string ~json:\"m\" validate:\"each,max=3\"~\n":         "field M: rule each applies to lists and maps, not to string",
		"\t// M of it.\n\tM []int ~json:\"m\" validate:\"max=3,each,hostname\"~\n": "field M: rule hostname applies to strings",
		"\t// M of it.\n\tM []string ~json:\"m\" validate:\"max=3,each\"~\n":       "field M: rule each needs at least one rule after it",
	} {
		dir := testmod.Write(t, whereApp(extra))
		res, err := analyzer.Run(analyzer.Options{Dir: dir, Version: "test"})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Diagnostics) != 1 || res.Diagnostics[0].Severity == analyzer.Error || !strings.Contains(res.Diagnostics[0].Message, "rule email applies to strings") {
			t.Fatalf("%s: diagnostics %v, want the warning of v1.2.0 alone", want, res.Diagnostics)
		}
		if _, err := codegen.Generate(res); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the generation gave %v, want an error with %q", err, want)
		}
	}
}

// localPackages are packages of an application named like the locals that
// generated code declares for the rules of elements.
var localPackages = map[string]string{
	"internal/ok1/ok1.go": "// Package ok1 has a type.\npackage ok1\n\n// Count is a number.\ntype Count int\n",
	"internal/c1/c1.go":   "// Package c1 has a type.\npackage c1\n\n// Word is a string.\ntype Word string\n",
	"internal/c2/c2.go":   "// Package c2 has a type.\npackage c2\n\n// Word is a string.\ntype Word string\n",
	"internal/c3/c3.go":   "// Package c3 has a type.\npackage c3\n\n// Word is a string.\ntype Word string\n",
}

const localInput = `package rest

import (
	"context"

	"example.com/notes/internal/c1"
	"example.com/notes/internal/c2"
	"example.com/notes/internal/c3"
	"example.com/notes/internal/ok1"
)

// LocalInput has lists of types of those packages.
type LocalInput struct {
	// Counts of it.
	Counts []ok1.Count ~query:"count" validate:"max=3COUNTS"~
	// A of it.
	A []c1.Word ~query:"a" validate:"max=3WORDS"~
	// B of it.
	B []c2.Word ~query:"b" validate:"max=3WORDS"~
	// C of it.
	C []c3.Word ~query:"c" validate:"max=3WORDS"~
}

// GetLocal reads them.
//
//dovela:route GET /local
func (h *NoteHandler) GetLocal(ctx context.Context, in LocalInput) error { return nil }
`

// TestPackagesNamedLikeElementLocals: the checks of elements declare the
// locals c1, c2… and ok1, ok2…, and an application may have packages of those
// names. In a file that has such a local the package gets another name; in a
// file without it, which is every file of an application that uses no rule of
// elements, it keeps its name, as it always has.
func TestPackagesNamedLikeElementLocals(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	for _, each := range []bool{true, false} {
		f := testmod.Base()
		for name, src := range localPackages {
			f[name] = src
		}
		rules, bad := strings.NewReplacer("COUNTS", "", "WORDS", "", "~", "`"), "400 count[1]"
		if each {
			rules, bad = strings.NewReplacer("COUNTS", ",unique,each,gt=0", "WORDS", ",each,alpha", "~", "`"), "400 count[1] a[0]"
		}
		f["internal/rest/local.go"] = tick(rules.Replace(localInput))
		withRequests(f,
			"{`GET`, `/local?count=1&count=2&a=x&b=y&c=z`, ``, `204`}",
			"{`GET`, `/local?count=1&count=x&a=1`, ``, `"+bad+"`}",
		)
		dir := testmod.Write(t, f)
		out := generate(t, dir)
		if err := codegen.Write(out); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(out.Dir, codegen.RoutesFile))
		if err != nil {
			t.Fatal(err)
		}
		routes := string(data)
		renamed := 0
		for _, pkg := range []string{"ok1", "c1", "c2", "c3"} {
			local := strings.Contains(routes, "\t"+pkg+" := ")
			plain := strings.Contains(routes, "\t\"example.com/notes/internal/"+pkg+"\"\n")
			other := strings.Contains(routes, "\t"+pkg+"2 \"example.com/notes/internal/"+pkg+"\"\n")
			// Renamed exactly when the file has a local of its name.
			if local != other || plain == other {
				t.Errorf("each = %v: package %s: a local of its name = %v, imported as it is = %v, renamed = %v:\n%s", each, pkg, local, plain, other, routes)
			}
			if other {
				renamed++
			}
		}
		if each && (renamed < 2 || !strings.Contains(routes, "ok1 := true") || !strings.Contains(routes, "var x ok12.Count")) {
			t.Errorf("%d packages are renamed, want ok1 and one or more of c1, c2 and c3:\n%s", renamed, routes)
		}
		if !each && renamed != 0 {
			t.Errorf("%d packages are renamed in a file without rules of elements", renamed)
		}
		goRun(t, dir, "vet", "./...")
		goRun(t, dir, "test", "-count=1", "./internal/e2e")
	}
}
