package analyzer_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
)

// importHandler is a handler Import of POST /import whose input is fields,
// with the directives given.
func importHandler(directives, fields string) string {
	return "// ImportInput is the input of Import.\ntype ImportInput struct {\n" + fields + "\n}\n\n" +
		"// Import imports notes.\n//\n//dovela:route POST /import\n" + directives +
		"func (h *NoteHandler) Import(ctx context.Context, in ImportInput) error { return nil }\n"
}

// diagnostics returns the diagnostics of rule, as text.
func diagnostics(res *analyzer.Result, rule string) []string {
	var out []string
	for _, d := range res.Diagnostics {
		if d.Rule == rule {
			out = append(out, d.Severity.String()+": "+d.Message)
		}
	}
	return out
}

// An input field of type dovela.Upload takes the whole body: the endpoint
// records the declared types in order, has no JSON body, and documents 415
// unsupported_upload_type with the errors of a body. The catalog lists the
// new code only for an application that takes uploads.
func TestUploadEndpoint(t *testing.T) {
	t.Parallel()
	res := run(t, withRest("", importHandler("//dovela:accepts text/csv Application/PDF\n",
		"\t// File is the file to import.\n\tFile dovela.Upload `body:\"\"`\n\t// DryRun checks the file without importing it.\n\tDryRun bool `query:\"dry_run\"`")))
	onlyRules(t, res)
	ep := endpoint(res.Manifest, "notes.import")
	if ep == nil {
		t.Fatal("no endpoint notes.import")
	}
	if !slices.Equal(ep.UploadTypes, []string{"text/csv", "application/pdf"}) || ep.Body != nil || len(ep.Params) != 1 {
		t.Errorf("upload types %v, body %v, params %+v", ep.UploadTypes, ep.Body, ep.Params)
	}
	for _, code := range []string{"unsupported_upload_type", "body_required", "body_too_large", "body_timeout", "invalid_input"} {
		if !hasCode(ep, code) {
			t.Errorf("%s is not documented: %+v", code, ep.Responses)
		}
	}
	for _, code := range []string{"invalid_json", "unsupported_media_type"} {
		if hasCode(ep, code) {
			t.Errorf("an upload documents the JSON error %s", code)
		}
	}
	var found bool
	for _, e := range res.Manifest.Errors {
		if e.Code == "unsupported_upload_type" {
			found = e.Status == 415 && e.Builtin
		}
	}
	if !found {
		t.Errorf("the catalog lacks unsupported_upload_type 415: %+v", res.Manifest.Errors)
	}
	for _, r := range ep.Responses {
		if r.Status == 415 && !slices.Equal(r.Codes, []string{"unsupported_upload_type"}) {
			t.Errorf("415 reply %+v", r)
		}
	}
	if gate := ep.Flow[0]; !slices.Contains(gate.Errors, "unsupported_upload_type") || slices.Contains(gate.Errors, "invalid_json") {
		t.Errorf("first step errors %v", gate.Errors)
	}

	base := run(t, withRest("", ""))
	for _, e := range base.Manifest.Errors {
		if e.Code == "unsupported_upload_type" {
			t.Error("an application without uploads lists unsupported_upload_type")
		}
	}
}

// DOV117 reports what cannot work: an upload without //dovela:accepts, the
// directive without an upload, invalid, repeated or form types, a pointer
// and validation rules. A dovela.Upload inside a JSON body and text/plain on
// an endpoint that reads a cookie are warnings.
func TestUploadRules(t *testing.T) {
	t.Parallel()
	upload := "\tFile dovela.Upload `body:\"\"`"
	cases := []struct {
		name, imports, decls, want string
		warning                    bool
	}{
		{"no accepts", "", importHandler("", upload), "declares no media type", false},
		{"accepts without upload", "", importHandler("//dovela:accepts text/csv\n", "\tName string `query:\"name\"`"), "has no dovela.Upload body", false},
		{"accepts without input", "", "// Import imports notes.\n//\n//dovela:route POST /import\n//dovela:accepts text/csv\nfunc (h *NoteHandler) Import(ctx context.Context) error { return nil }\n", "has no dovela.Upload body", false},
		{"empty accepts", "", importHandler("//dovela:accepts\n", upload), "empty //dovela:accepts", false},
		{"wildcard", "", importHandler("//dovela:accepts image/*\n", upload), "invalid media type", false},
		{"parameters", "", importHandler("//dovela:accepts text/csv;charset=utf-8\n", upload), "invalid media type", false},
		{"twice", "", importHandler("//dovela:accepts text/csv\n//dovela:accepts TEXT/CSV\n", upload), "declared twice", false},
		{"multipart", "", importHandler("//dovela:accepts multipart/form-data\n", upload), "does not read forms", false},
		{"urlencoded", "", importHandler("//dovela:accepts application/x-www-form-urlencoded\n", upload), "does not read forms", false},
		{"pointer", "", importHandler("//dovela:accepts text/csv\n", "\tFile *dovela.Upload `body:\"\"`"), "is *dovela.Upload", false},
		{"rules", "", importHandler("//dovela:accepts text/csv\n", "\tFile dovela.Upload `body:\"\" validate:\"required\"`"), "takes no validation rules", false},
		{"in JSON", "", importHandler("", "\tBody struct {\n\t\tAvatar dovela.Upload `json:\"avatar\"`\n\t} `body:\"\"`"), "contains dovela.Upload (at Avatar)", true},
		{"text/plain with a cookie", "", importHandler("//dovela:accepts text/plain\n", upload+"\n\tSession string `cookie:\"session\"`"), "accepts text/plain and reads a cookie", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := run(t, withRest(c.imports, c.decls))
			got := diagnostics(res, "DOV117")
			want := "error: "
			if c.warning {
				want = "warning: "
			}
			if !slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, want) && strings.Contains(s, c.want) }) {
				t.Errorf("want a DOV117 %s%q, got %q (all: %v)", want, c.want, got, res.Diagnostics)
			}
		})
	}
}

// An upload and a JSON body in one input are two bodies (DOV106), and an
// upload on a GET has no body (DOV109).
func TestUploadBodyConflicts(t *testing.T) {
	t.Parallel()
	res := run(t, withRest("", importHandler("//dovela:accepts text/csv\n", "\tFile dovela.Upload `body:\"\"`\n\tMeta Note `body:\"\"`")))
	if !slices.ContainsFunc(diagnostics(res, "DOV106"), func(s string) bool { return strings.Contains(s, "more than one body field") }) {
		t.Errorf("two bodies: %v", res.Diagnostics)
	}
	get := strings.Replace(importHandler("//dovela:accepts text/csv\n", "\tFile dovela.Upload `body:\"\"`"), "POST /import", "GET /import", 1)
	res = run(t, withRest("", get))
	if len(diagnostics(res, "DOV109")) == 0 {
		t.Errorf("an upload on a GET: %v", res.Diagnostics)
	}
}
