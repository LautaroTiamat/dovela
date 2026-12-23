package analyzer_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// restSource is a file of the inbound package of the test application, with
// context, dovela and the extra imports, and decls.
func restSource(imports, decls string) string {
	return "package rest\n\nimport (\n\t\"context\"\n" + imports + "\n\t\"github.com/LautaroTiamat/dovela\"\n)\n\n" +
		"var (\n\t_ context.Context\n\t_ dovela.File\n)\n\n" + decls
}

// withRest is the test application with one more file in its inbound
// package.
func withRest(imports, decls string) testmod.Files {
	f := testmod.Base()
	f["internal/rest/extra.go"] = restSource(imports, decls)
	return f
}

// exportHandler is a handler Export of GET /export, with the directives and
// the output given.
func exportHandler(directives, output, body string) string {
	return "// Export exports the notes.\n//\n//dovela:route GET /export\n" + directives +
		"func (h *NoteHandler) Export(ctx context.Context) (" + output + ", error) {\n\t" + body + "\n}\n"
}

func onlyRules(t *testing.T, res *analyzer.Result, rules ...string) {
	t.Helper()
	for _, d := range res.Diagnostics {
		if !slices.Contains(rules, d.Rule) {
			t.Errorf("unexpected: %s", d)
		}
	}
}

// A handler that returns dovela.File answers with the declared media types,
// in order, without a JSON schema, a body in its success reply or a DOV702 on
// the fields of File.
func TestFileEndpoint(t *testing.T) {
	t.Parallel()
	res := run(t, withRest("", exportHandler("//dovela:file text/csv Application/PDF\n", "dovela.File", "return dovela.File{}, nil")))
	onlyRules(t, res)
	ep := endpoint(res.Manifest, "notes.export")
	if ep == nil {
		t.Fatal("no endpoint notes.export")
	}
	if !slices.Equal(ep.FileTypes, []string{"text/csv", "application/pdf"}) || ep.Output != nil || ep.Status != 200 {
		t.Errorf("file types %v, output %v, status %d", ep.FileTypes, ep.Output, ep.Status)
	}
	if r := ep.Responses[0]; r.Status != 200 || r.Body != nil || !ep.FileReply(&r) {
		t.Errorf("success reply %+v", r)
	}
	if !slices.Contains(ep.Errors, "overloaded") && !hasCode(ep, "overloaded") {
		t.Errorf("a file endpoint may answer 503 overloaded: %+v", ep.Responses)
	}
	if last := ep.Flow[len(ep.Flow)-1]; last.Text != "Respond 200 OK with a file" {
		t.Errorf("last step %q", last.Text)
	}
}

func hasCode(ep *model.Endpoint, code string) bool {
	for _, r := range ep.Responses {
		if slices.Contains(r.Codes, code) {
			return true
		}
	}
	return false
}

// dovela.Response[dovela.File] chooses the status and the headers: other
// replies have no body, and a GET that declares ETag gets the automatic 304.
func TestFileResponseEndpoint(t *testing.T) {
	t.Parallel()
	res := run(t, withRest("", exportHandler("//dovela:file application/pdf\n//dovela:response 303 The file is in storage.\n//dovela:header ETag Version of the file.\n",
		"dovela.Response[dovela.File]", "return dovela.Response[dovela.File]{}, nil")))
	onlyRules(t, res)
	ep := endpoint(res.Manifest, "notes.export")
	if !slices.Equal(ep.FileTypes, []string{"application/pdf"}) || ep.Output != nil {
		t.Fatalf("file types %v, output %v", ep.FileTypes, ep.Output)
	}
	statuses := map[int]bool{}
	for i, r := range ep.Responses {
		if r.Problem {
			continue
		}
		statuses[r.Status] = true
		if r.Body != nil || ep.FileReply(&ep.Responses[i]) != (r.Status == 200) {
			t.Errorf("reply %+v", r)
		}
	}
	if !statuses[200] || !statuses[303] || !statuses[304] {
		t.Errorf("replies %v", statuses)
	}
}

// DOV113 errors: each mistake of a file response, once, at the directive or
// the handler.
func TestFileDirectiveErrors(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ directives, output, body, want string }{
		"no directive":        {"", "dovela.File", "return dovela.File{}, nil", "returns dovela.File but declares no media type"},
		"not a file":          {"//dovela:file text/csv\n", "Note", "return Note{}, nil", "which does not return dovela.File"},
		"empty":               {"//dovela:file\n", "dovela.File", "return dovela.File{}, nil", "empty //dovela:file"},
		"wildcard":            {"//dovela:file text/*\n", "dovela.File", "return dovela.File{}, nil", `invalid media type "text/*"`},
		"any":                 {"//dovela:file */*\n", "dovela.File", "return dovela.File{}, nil", "invalid media type"},
		"parameters":          {"//dovela:file text/csv;charset=utf-8\n", "dovela.File", "return dovela.File{}, nil", "invalid media type"},
		"no subtype":          {"//dovela:file csv\n", "dovela.File", "return dovela.File{}, nil", "invalid media type"},
		"twice":               {"//dovela:file text/csv\n//dovela:file TEXT/CSV\n", "dovela.File", "return dovela.File{}, nil", "media type text/csv is declared twice"},
		"event stream":        {"//dovela:file text/event-stream\n", "dovela.File", "return dovela.File{}, nil", "text/event-stream cannot be the type of a file"},
		"multipart":           {"//dovela:file multipart/mixed\n", "dovela.File", "return dovela.File{}, nil", "cannot be the type of a file"},
		"problem":             {"//dovela:file application/problem+json\n", "dovela.File", "return dovela.File{}, nil", "cannot be the type of a file"},
		"pointer":             {"//dovela:file text/csv\n", "*dovela.File", "return nil, nil", "returns *dovela.File"},
		"pointer in reply":    {"//dovela:file text/csv\n", "dovela.Response[*dovela.File]", "return dovela.Response[*dovela.File]{}, nil", "returns *dovela.File"},
		"no content":          {"//dovela:file text/csv\n//dovela:status 204\n", "dovela.File", "return dovela.File{}, nil", "a file needs a status with a body, and 204 has none"},
		"content type":        {"//dovela:file text/csv\n//dovela:header Content-Type The type.\n", "dovela.Response[dovela.File]", "return dovela.Response[dovela.File]{}, nil", "//dovela:header Content-Type on"},
		"content length":      {"//dovela:file text/csv\n//dovela:header content-length The size.\n", "dovela.Response[dovela.File]", "return dovela.Response[dovela.File]{}, nil", "which answers with a file"},
		"content disposition": {"//dovela:file text/csv\n//dovela:header Content-Disposition The name.\n", "dovela.Response[dovela.File]", "return dovela.Response[dovela.File]{}, nil", "which answers with a file"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := run(t, withRest("", exportHandler(c.directives, c.output, c.body)))
			ds := diagnosticsOf(res, "DOV113")
			if len(ds) != 1 || ds[0].Severity != analyzer.Error || !strings.Contains(ds[0].Message, c.want) {
				t.Errorf("want one DOV113 error with %q, got %v", c.want, ds)
			}
		})
	}
}

// A dovela.File inside a JSON output is sent as JSON, with Data in base64: a
// warning, since such code is valid.
func TestFileInsideJSONWarns(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		decls, output, body, where string
	}{
		"field":    {"// Doc is a document.\ntype Doc struct {\n\t// File is the file.\n\tFile dovela.File `json:\"file\"`\n}\n\n", "Doc", "return Doc{}, nil", "at File"},
		"slice":    {"", "[]dovela.File", "return nil, nil", "at []"},
		"response": {"", "dovela.Response[map[string]*dovela.File]", "return dovela.Response[map[string]*dovela.File]{}, nil", "at [key]"},
		"events":   {"", "live.Events[dovela.File]", "return nil, nil", "itself"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := run(t, withRest("\t\"github.com/LautaroTiamat/dovela/live\"\n", "var _ live.Event[int]\n\n"+c.decls+exportHandler("", c.output, c.body)))
			ds := diagnosticsOf(res, "DOV113")
			if len(ds) != 1 || ds[0].Severity != analyzer.Warning || !strings.Contains(ds[0].Message, c.where) {
				t.Errorf("want one DOV113 warning %q, got %v", c.where, ds)
			}
		})
	}
	res := run(t, withRest("", "// Doc is a document.\ntype Doc struct {\n\t// File is not sent.\n\tFile dovela.File `json:\"-\"`\n\t// Name is sent.\n\tName string `json:\"name\"`\n}\n\n"+
		exportHandler("", "Doc", "return Doc{}, nil")))
	if ds := diagnosticsOf(res, "DOV113"); len(ds) != 0 {
		t.Errorf("json:\"-\": %v", ds)
	}
}

// DOV114: an output that JSON writes as {} or null, at any depth.
func TestReaderOutputWarns(t *testing.T) {
	t.Parallel()
	imports := "\t\"bufio\"\n\t\"bytes\"\n\t\"encoding/json\"\n\t\"io\"\n\t\"os\"\n\t\"strings\"\n\n\t\"github.com/LautaroTiamat/dovela/live\"\n"
	decls := "var (\n\t_ bufio.Writer\n\t_ bytes.Buffer\n\t_ io.Reader\n\t_ os.File\n\t_ strings.Reader\n\t_ live.Event[int]\n\t_ json.Marshaler\n)\n\n" +
		"// Sink holds a writer.\ntype Sink struct {\n\t// Out is where the content goes.\n\tOut io.Writer `json:\"out\"`\n}\n\n" +
		"// Upload holds a reader.\ntype Upload struct {\n\t// Body is the content.\n\tBody io.Reader `json:\"body\"`\n}\n\n" +
		"// Hidden holds a reader that is not sent.\ntype Hidden struct {\n\t// Body is not sent.\n\tBody io.Reader `json:\"-\"`\n\t// Name is sent.\n\tName string `json:\"name\"`\n}\n\n" +
		"// Chunk is data that can also be read.\ntype Chunk struct {\n\t// Data is the content.\n\tData []byte `json:\"data\"`\n}\n\n" +
		"// Read reads the chunk.\nfunc (c *Chunk) Read(p []byte) (int, error) { return 0, io.EOF }\n\n" +
		"// Stream encodes itself.\ntype Stream struct{ r io.Reader }\n\n" +
		"// Read reads the stream.\nfunc (s *Stream) Read(p []byte) (int, error) { return s.r.Read(p) }\n\n" +
		"// MarshalJSON encodes the stream.\nfunc (s *Stream) MarshalJSON() ([]byte, error) { return []byte(`\"\"`), nil }\n\n" +
		"// JSONReader is a reader that encodes itself.\ntype JSONReader interface {\n\tio.Reader\n\tjson.Marshaler\n}\n\n" +
		"// Wrapped holds a reader that encodes itself.\ntype Wrapped struct {\n\t// Body is the content.\n\tBody JSONReader `json:\"body\"`\n}\n\n"
	for output, want := range map[string]string{
		"io.Reader":                              "output type io.Reader is a reader",
		"io.ReadCloser":                          "is a reader",
		"*bytes.Buffer":                          "output type *bytes.Buffer is a reader",
		"*os.File":                               "is a reader",
		"Upload":                                 "has Body of type io.Reader",
		"Sink":                                   "has Out of type io.Writer",
		"io.Writer":                              "output type io.Writer is a reader, writer or closer",
		"*bufio.Writer":                          "output type *bufio.Writer is a reader, writer or closer",
		"[]Upload":                               "has [].Body of type io.Reader",
		"dovela.Response[io.Reader]":             "is a reader",
		"live.Events[*strings.Reader]":           "is a reader",
		"map[string]*bytes.Reader":               "has [key] of type *bytes.Reader",
		"interface{ Read([]byte) (int, error) }": "is a reader",
		"any":                                    "",
		"[]byte":                                 "",
		"Hidden":                                 "",
		"Chunk":                                  "",
		"*Chunk":                                 "",
		"Stream":                                 "",
		"JSONReader":                             "",
		"Wrapped":                                "",
		"interface{ io.Reader; MarshalText() ([]byte, error) }": "",
	} {
		t.Run(output, func(t *testing.T) {
			t.Parallel()
			body := "var out " + output + "\n\treturn out, nil"
			res := run(t, withRest(imports, decls+exportHandler("", output, body)))
			ds := diagnosticsOf(res, "DOV114")
			switch {
			case want == "" && len(ds) != 0:
				t.Errorf("want no DOV114, got %v", ds)
			case want != "" && (len(ds) != 1 || ds[0].Severity != analyzer.Warning || !strings.Contains(ds[0].Message, want)):
				t.Errorf("want one DOV114 warning %q, got %v", want, ds)
			}
		})
	}
}

// DOV115: Content-Type and Content-Length declared on a JSON endpoint warn,
// and stay documented; Content-Disposition does not warn.
func TestDeclaredContentTypeWarns(t *testing.T) {
	t.Parallel()
	res := run(t, withRest("", exportHandler("//dovela:header Content-Type The type.\n//dovela:header Content-Length The size.\n//dovela:header Content-Disposition The name.\n",
		"dovela.Response[Note]", "return dovela.Response[Note]{}, nil")))
	ds := diagnosticsOf(res, "DOV115")
	if len(ds) != 2 || ds[0].Severity != analyzer.Warning || !strings.Contains(ds[0].Message, "Content-Type") || !strings.Contains(ds[1].Message, "Content-Length") {
		t.Errorf("DOV115: %v", ds)
	}
	onlyRules(t, res, "DOV115")
	ep := endpoint(res.Manifest, "notes.export")
	if got := len(ep.Responses[0].Headers); got != 3 {
		t.Errorf("the headers stay declared: %+v", ep.Responses[0].Headers)
	}
}
