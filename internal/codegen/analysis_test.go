package codegen_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// withRest adds a file to the inbound package of the base application.
func withRest(imports, body string) testmod.Files {
	f := testmod.Base()
	f["internal/rest/x.go"] = tick("package rest\n\nimport (\n\t\"context\"\n" + imports + ")\n\nvar _ context.Context\n\n" + body)
	return f
}

// spec returns the value of the OpenAPI document at path, as JSON.
func spec(t *testing.T, doc, path string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(doc), &v); err != nil {
		t.Fatal(err)
	}
	for _, k := range strings.Split(path, "|") {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	out, _ := json.Marshal(v)
	return string(out)
}

// Programs the analyzer accepts, some with a warning, and the code and the
// document they generate.
func TestAnalyzedPrograms(t *testing.T) {
	const ping = "// Ping pings.\n//\n//dovela:route GET /m\nfunc (h *NoteHandler) Ping(ctx context.Context) "
	const post = "// Post posts.\n//\n//dovela:route POST /m\nfunc (h *NoteHandler) Post(ctx context.Context, in PIn) error { return nil }\n"
	const fault = "\"github.com/LautaroTiamat/dovela/fault\"\n"
	base := func(edit func(f testmod.Files)) testmod.Files {
		f := testmod.Base()
		edit(f)
		return f
	}
	cases := map[string]struct {
		files testmod.Files
		warn  string   // "RULE: text" of the only warning, or none
		calls []string // of withRequests
		spec  map[string]string
	}{
		"no input for {id} with {$}": {
			files: withRest("", "// Ping pings.\n//\n//dovela:route GET /a/{id}/{$}\nfunc (h *NoteHandler) Ping(ctx context.Context) error { return nil }\n"),
			warn:  "DOV105: has path parameters",
		},
		"same OpenAPI path": {
			files: withRest("", "// FIn is a path.\ntype FIn struct { Path string ~path:\"path\"~ }\n\n// File reads.\n//\n//dovela:route GET /notes/{path...}\nfunc (h *NoteHandler) File(ctx context.Context, in FIn) error { return nil }\n"),
			warn:  "DOV103: same path for OpenAPI",
		},
		"text map keys": {
			files: withRest("\"net/netip\"\n", "// Out is sent.\ntype Out struct { M map[netip.Addr]int ~json:\"m\"~ }\n"+ping+"(Out, error) { return Out{M: map[netip.Addr]int{netip.MustParseAddr(\"::1\"): 1}}, nil }\n"),
			calls: []string{`{"GET", "/m", "", "200"}`},
		},
		"promoted field with another JSON name": {
			files: withRest("", "type base struct { Name string ~json:\"base_name\" validate:\"required\"~ }\n\n// Body is read.\ntype Body struct {\n\tbase\n\tName string ~json:\"name\" validate:\"required\"~\n}\n\n// PIn is read.\ntype PIn struct { Body Body ~body:\"\"~ }\n\n"+post),
			warn:  "DOV107: the rules of the embedded field Name are never checked",
			calls: []string{"{\"POST\", \"/m\", `{}`, \"400 name\"}"},
		},
		"rule that does not fit, in a named list": {
			files: withRest("", "// Item is read.\ntype Item struct { N int ~json:\"n\" validate:\"email\"~ }\n\n// Items are read.\ntype Items []Item\n\n// PIn is read.\ntype PIn struct { Body Items ~body:\"\"~ }\n\n"+post),
			warn:  "DOV107: Item.N: rule email applies to strings",
		},
		"rules of the body field": {
			files: withRest("", "// PIn is read.\ntype PIn struct { Body []string ~body:\"\" validate:\"max=2\"~ }\n\n"+post+"\n// B is read.\ntype B struct { A string ~json:\"a\"~ }\n\n// QIn is read.\ntype QIn struct { Body *B ~body:\"\"~ }\n\n// Put puts.\n//\n//dovela:route PUT /m\nfunc (h *NoteHandler) Put(ctx context.Context, in QIn) error { return nil }\n"),
			calls: []string{"{\"POST\", \"/m\", `[\"a\",\"b\",\"c\"]`, \"400 \"}", `{"PUT", "/m", "null", "400"}`},
			spec: map[string]string{
				"paths|/m|post|requestBody|content|application/json|schema": `{"items":{"type":"string"},"maxItems":2,"type":"array"}`,
				"paths|/m|put|requestBody|content|application/json|schema":  `{"$ref":"#/components/schemas/B"}`,
			},
		},
		"component names are ASCII": {
			files: withRest("", "// Dirección is sent.\ntype Dirección struct { A string ~json:\"a\"~ }\n\n"+ping+"(Dirección, error) { return Dirección{}, nil }\n"),
			calls: []string{`{"GET", "/m", "", "200"}`},
			spec:  map[string]string{"paths|/m|get|responses|200|content|application/json|schema": `{"$ref":"#/components/schemas/Direccion"}`},
		},
		"error with detail": {
			files: withRest(fault, "// ErrB is a conflict.\nvar ErrB = fault.Conflict(\"b_conflict\", \"B.\").WithDetail(\"x\")\n\n// ErrC is another.\nvar ErrC = ErrB.WithDetail(\"y\")\n\n"+ping+"error { return ErrC }\n"),
			spec:  map[string]string{"paths|/m|get|responses|409|x-dovela-codes": `["b_conflict"]`},
		},
		"error created in a function": {
			files: withRest(fault, ping+"error { return fault.Conflict(\"inline_conflict\", \"Inline.\") }\n"),
			warn:  `DOV400: error "inline_conflict" is created inside a function`,
		},
		"code of Dovela": {
			files: withRest(fault, "// ErrB is not valid.\nvar ErrB = fault.Unprocessable(\"invalid_input\", \"B.\")\n\n"+ping+"error { return ErrB }\n"),
			warn:  `DOV401: rest.ErrB declares the code "invalid_input"`,
			calls: []string{`{"GET", "/m", "", "422"}`},
			spec:  map[string]string{"paths|/m|get|responses|422|description": `"B."`, "paths|/m|get|responses|400": "null"},
		},
		"unknown directive on a statement": {
			files: withRest("", ping+"error {\n\t//dovela:stepp Do it\n\t_ = h.notes\n\treturn nil\n}\n"),
			warn:  "DOV100: unknown directive //dovela:stepp",
		},
		"two routes": {
			files: withRest("", "// Ping pings.\n//\n//dovela:route GET /m\n//dovela:route GET /m2\nfunc (h *NoteHandler) Ping(ctx context.Context) error { return nil }\n"),
			warn:  "DOV100: //dovela:route GET /m is ignored",
			calls: []string{`{"GET", "/m2", "", "204"}`},
		},
		"value with status 204": {
			files: withRest("", "// Ping pings.\n//\n//dovela:route GET /m\n//dovela:status 204\nfunc (h *NoteHandler) Ping(ctx context.Context) (string, error) { return \"x\", nil }\n"),
			calls: []string{`{"GET", "/m", "", "204"}`},
		},
		"amounts and numbers": {
			files: withRest("\"encoding/json\"\n", "// Cents is an amount.\ntype Cents int64\n\n// MaxPrice is a limit.\nconst MaxPrice Cents = 1000000\n\n// Out is sent.\ntype Out struct {\n\tP Cents ~json:\"p\"~\n\tN json.Number ~json:\"n\"~\n}\n\n"+ping+"(Out, error) { return Out{N: \"1.5\"}, nil }\n"),
			spec:  map[string]string{"components|schemas|Out|properties": `{"n":{"type":"number"},"p":{"description":"Is an amount.","format":"int64","type":"integer"}}`},
		},
		"methods of a generic type": {
			files: base(func(f testmod.Files) {
				f["internal/memory/store.go"] = "// Package memory stores notes.\npackage memory\n\nimport (\n\t\"context\"\n\n\t\"example.com/notes/internal/domain\"\n)\n\ntype repo[T any] struct{ rows map[int64]T }\n\nfunc (r *repo[T]) Find(ctx context.Context, id int64) (*T, error) {\n\tn, ok := r.rows[id]\n\tif !ok {\n\t\treturn nil, domain.ErrNoteNotFound\n\t}\n\treturn &n, nil\n}\n\n// Store keeps notes.\ntype Store struct{ *repo[domain.Note] }\n\n// NewStore returns an empty store.\nfunc NewStore() *Store { return &Store{&repo[domain.Note]{}} }\n"
			}),
			calls: []string{`{"GET", "/notes/1", "", "404"}`},
			spec:  map[string]string{"paths|/notes/{id}|get|responses|404|x-dovela-codes": `["note_not_found"]`},
		},
		"packages named errors and fmt": {
			files: base(func(f testmod.Files) {
				f["internal/errors/e.go"] = "// Package errors reports.\npackage errors\n\n// Reporter reports.\ntype Reporter struct{}\n"
				f["internal/shared/fmt/e.go"] = "// Package fmt formats.\npackage fmt\n\n// Formatter formats.\ntype Formatter struct{}\n"
				f.Replace(t, "internal/memory/store.go", "func NewStore() *Store {\n\treturn &Store{", "func NewStore(r *errors.Reporter, f fmt.Formatter) (s *Store, err error) {\n\treturn &Store{")
				f.Replace(t, "internal/memory/store.go", "Text: \"hello\"}}}", "Text: \"hello\"}}}, nil")
				f.Replace(t, "internal/memory/store.go", "\"example.com/notes/internal/domain\"", "\"example.com/notes/internal/domain\"\n\t\"example.com/notes/internal/errors\"\n\t\"example.com/notes/internal/shared/fmt\"")
			}),
		},
		"directory with another name than its package": {
			files: base(func(f testmod.Files) {
				f["internal/http2/notes.go"] = strings.Replace(strings.Replace(f["internal/rest/notes.go"], "package rest", "package http", 1), "Package rest", "Package http", 1)
				delete(f, "internal/rest/notes.go")
				f.Replace(t, "dovela.json", "internal/rest", "internal/http2")
			}),
			calls: []string{`{"GET", "/notes/1", "", "200"}`},
		},
		"use case that embeds its port": {
			files: base(func(f testmod.Files) {
				f.Replace(t, "internal/app/service.go", "store ports.NoteStore\n}", "ports.NoteStore\n}")
				f.Replace(t, "internal/app/service.go", "&Service{store: store}", "&Service{NoteStore: store}")
				f.Replace(t, "internal/app/service.go", "s.store.Find", "s.Find")
			}),
			calls: []string{`{"GET", "/notes/1", "", "200"}`},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if c.calls != nil {
				withRequests(c.files, c.calls...)
			}
			dir := testmod.Write(t, c.files)
			res, err := analyzer.Run(analyzer.Options{Dir: dir, Version: "test"})
			if err != nil {
				t.Fatal(err)
			}
			rule, text, _ := strings.Cut(c.warn, ": ")
			var found bool
			for _, d := range res.Diagnostics {
				if c.warn != "" && !found && d.Severity == analyzer.Warning && d.Rule == rule && strings.Contains(d.Message, text) {
					found = true
					continue
				}
				t.Errorf("unexpected diagnostic: %v", d)
			}
			if c.warn != "" && !found {
				t.Errorf("no warning %q", c.warn)
			}
			if t.Failed() {
				return
			}
			out, err := codegen.Generate(res)
			if err != nil {
				t.Fatal(err)
			}
			if err := codegen.Write(out); err != nil {
				t.Fatal(err)
			}
			if c.calls != nil {
				goRun(t, dir, "test", "./...")
			} else {
				goRun(t, dir, "build", "./...")
			}
			for path, want := range c.spec {
				for _, f := range out.Files {
					if f.Name == codegen.OpenAPIFile {
						if got := spec(t, string(f.Data), path); got != want {
							t.Errorf("%s = %s, want %s", path, got, want)
						}
					}
				}
			}
		})
	}
}

// A narrow outbound port whose only method a use case happens to have too is
// still wired to its adapter.
func TestOutboundPortLikeAUseCase(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f["internal/ports/r.go"] = "package ports\n\nimport (\n\t\"context\"\n\n\t\"example.com/notes/internal/domain\"\n)\n\n// NoteReader reads notes from the database.\ntype NoteReader interface {\n\t// Note loads a note.\n\tNote(ctx context.Context, id int64) (*domain.Note, error)\n}\n"
	f["internal/memory/r.go"] = "package memory\n\nimport (\n\t\"context\"\n\n\t\"example.com/notes/internal/domain\"\n)\n\n// Reader reads.\ntype Reader struct{}\n\n// NewReader returns it.\nfunc NewReader() *Reader { return &Reader{} }\n\n// Note loads.\nfunc (*Reader) Note(ctx context.Context, id int64) (*domain.Note, error) { return nil, domain.ErrNoteNotFound }\n"
	f.Replace(t, "internal/app/service.go", "store ports.NoteStore\n}", "store ports.NoteStore\n\tr     ports.NoteReader\n}")
	f.Replace(t, "internal/app/service.go", "func NewService(store ports.NoteStore) *Service {\n\treturn &Service{store: store}", "func NewService(store ports.NoteStore, r ports.NoteReader) *Service {\n\treturn &Service{store: store, r: r}")
	f.Replace(t, "internal/app/service.go", "s.store.Find", "s.r.Note")
	withRequests(f, `{"GET", "/notes/1", "", "404"}`)
	dir, _, files := analyzed(t, f)
	if !strings.Contains(files[codegen.AppFile], `dovelaTraceNoteReader{next: n`) || !strings.Contains(files[codegen.AppFile], `impl: "memory.Reader"}`) {
		t.Errorf("the port is not wired to the adapter:\n%s", files[codegen.AppFile])
	}
	goRun(t, dir, "test", "./...")
}

// Programs that cannot work get an error that says why.
func TestRefusedPrograms(t *testing.T) {
	route := func(path string) testmod.Files {
		f := testmod.Base()
		f.Replace(t, "internal/rest/notes.go", "GET /notes/{id}", "GET "+path)
		return f
	}
	nested := withRest("\"example.com/notes/internal/rest/internal/dto\"\n", "// Ping pings.\n//\n//dovela:route GET /m\nfunc (h *NoteHandler) Ping(ctx context.Context, in dto.In) error { return nil }\n")
	nested["internal/rest/internal/dto/d.go"] = tick("// Package dto has inputs.\npackage dto\n\n// In is read.\ntype In struct { N int ~query:\"n\"~ }\n")
	body := func(decl string) testmod.Files {
		return withRest("", decl+"\n\n// Post posts.\n//\n//dovela:route POST /m\nfunc (h *NoteHandler) Post(ctx context.Context, in PIn) error { return nil }\n")
	}
	cases := map[string]struct {
		files testmod.Files
		want  string // "RULE: text", or the error of the generator
	}{
		"wildcard twice":                           {route("/notes/{id}/x/{id}"), "DOV100: duplicate wildcard name"},
		"empty segment":                            {route("/api//notes/{id}"), "DOV100: unclean path"},
		"channel in an embedded":                   {withRest("", "type base struct { C chan int ~json:\"c\"~ }\n\n// Out is sent.\ntype Out struct { base }\n\n// Ping pings.\n//\n//dovela:route GET /m\nfunc (h *NoteHandler) Ping(ctx context.Context) (Out, error) { return Out{}, nil }\n"), "DOV111: channels"},
		"alias of a pointer":                       {withRest("", "// OptInt is a number.\ntype OptInt = *int\n\n// PIn is read.\ntype PIn struct { N OptInt ~query:\"n\" default:\"3\"~ }\n\n// Ping pings.\n//\n//dovela:route GET /m\nfunc (h *NoteHandler) Ping(ctx context.Context, in PIn) error { return nil }\n"), "DOV106: cannot have a default"},
		"argument in a list":                       {body("// Item is read.\ntype Item struct { N int8 ~json:\"n\" validate:\"max=300\"~ }\n\n// Items are read.\ntype Items []Item\n\n// PIn is read.\ntype PIn struct { Body Items ~body:\"\"~ }"), "DOV107: not a valid int8"},
		"argument of the body":                     {body("// PIn is read.\ntype PIn struct { Body []string ~body:\"\" validate:\"min=abc\"~ }"), "DOV107: min=abc"},
		"unexported message part":                  {withRest("\"github.com/LautaroTiamat/dovela/live\"\n", "type cmd struct { A string ~json:\"a\"~ }\n\n// Msg is read.\ntype Msg[T any] struct { V T ~json:\"v\"~ }\n\n// Sock opens.\n//\n//dovela:route GET /ws\nfunc (h *NoteHandler) Sock(ctx context.Context) (live.Socket[Msg[cmd], string], error) { return live.Socket[Msg[cmd], string]{}, nil }\n"), "DOV140: message type rest.Msg[rest.cmd]"},
		"internal package":                         {nested, "DOV140: is internal to another directory"},
		"decorator of nothing":                     {withStore("// NewCache returns a store that remembers.\nfunc NewCache(next ports.NoteStore) ports.NoteStore { return shared.NewCache(next) }\n"), "DOV302: NewCache needs ports.NoteStore, which only NewCache itself provides"},
		"decorator of a store without constructor": {withStore("type local struct{}\n\nfunc (local) Find(ctx context.Context, id int64) (*domain.Note, error) { return nil, nil }\n\n// NewCache returns a store that remembers.\nfunc NewCache(next ports.NoteStore) ports.NoteStore { return shared.NewCache(next) }\n"), "DOV300: memory.local implements ports.NoteStore but has no constructor"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res, err := analyzer.Run(analyzer.Options{Dir: testmod.Write(t, c.files), Version: "test"})
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, d := range res.Diagnostics {
				if d.Severity == analyzer.Error {
					got += fmt.Sprintf("%s: %s\n", d.Rule, d.Message)
				}
			}
			if got == "" {
				_, err := codegen.Generate(res)
				var refused *codegen.Refused
				switch {
				case errors.As(err, &refused):
					for _, d := range refused.Diagnostics {
						got += fmt.Sprintf("%s: %s\n", d.Rule, d.Message)
					}
				case err != nil:
					got = err.Error()
				}
			}
			rule, text, ok := strings.Cut(c.want, ": ")
			if !ok {
				rule, text = "", c.want
			}
			if !strings.Contains(got, rule) || !strings.Contains(got, text) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}
