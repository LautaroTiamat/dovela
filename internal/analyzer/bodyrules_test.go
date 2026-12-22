package analyzer_test

import (
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// bodyHandler declares a POST endpoint whose body is %s.
const bodyHandler = `package rest

import "context"

%s

// ProbeInput is the input of Probe.
type ProbeInput struct {
	// Body is the request body.
	Body Probe ` + "`body:\"\"`" + `
}

// Probe receives a body.
//
//dovela:route POST /probe
func (h *NoteHandler) Probe(ctx context.Context, in ProbeInput) error { return nil }
`

// Rules are checked wherever the generated validation reaches, since their
// arguments are spliced into generated code: a rule that does not fit its
// field must fail analysis, not the build.
func TestBodyRulesEverywhere(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ types, want string }{
		"overflow int8":    {"// Probe is a body.\ntype Probe struct {\n\t// N is small.\n\tN int8 `json:\"n\" validate:\"max=300\"`\n}", "not a valid int8"},
		"overflow uint16":  {"// Probe is a body.\ntype Probe struct {\n\t// N is small.\n\tN uint16 `json:\"n\" validate:\"oneof=1 70000\"`\n}", "not a valid uint16"},
		"float32 range":    {"// Probe is a body.\ntype Probe struct {\n\t// N is small.\n\tN float32 `json:\"n\" validate:\"max=1e39\"`\n}", "not a valid float32"},
		"non-finite":       {"// Probe is a body.\ntype Probe struct {\n\t// N is a float.\n\tN float64 `json:\"n\" validate:\"max=Inf\"`\n}", "not a valid float64"},
		"anonymous struct": {"// Probe is a body.\ntype Probe struct {\n\t// Meta is anonymous.\n\tMeta struct {\n\t\t// Pages counts.\n\t\tPages int `json:\"pages\" validate:\"min=1.5\"`\n\t} `json:\"meta\"`\n}", "Probe.Meta.Pages"},
		"array element":    {"// Elem is an element.\ntype Elem struct {\n\t// N counts.\n\tN int `json:\"n\" validate:\"min=abc\"`\n}\n\n// Probe is a body.\ntype Probe struct {\n\t// Arr is an array.\n\tArr [2]Elem `json:\"arr\"`\n}", "Elem.N"},
		"map value":        {"// Elem is an element.\ntype Elem struct {\n\t// N counts.\n\tN int `json:\"n\" validate:\"min=abc\"`\n}\n\n// Probe is a body.\ntype Probe struct {\n\t// M is a map.\n\tM map[string]Elem `json:\"m\"`\n}", "Elem.N"},
		"unexported embed": {"type paging struct {\n\t// Page counts.\n\tPage bool `json:\"page\" validate:\"email\"`\n}\n\n// Probe is a body.\ntype Probe struct {\n\tpaging\n}", "Probe.Page"},
		"embedded pointer": {"type paging struct {\n\t// Page counts.\n\tPage int `json:\"page\"`\n}\n\n// Probe is a body.\ntype Probe struct {\n\t*paging\n}", "pointer to an unexported struct"},
		"ambiguous":        {"type a struct {\n\t// Page counts.\n\tPage int `json:\"page\"`\n}\n\ntype b struct {\n\t// Page counts.\n\tPage int `json:\"pg\"`\n}\n\n// Probe is a body.\ntype Probe struct {\n\ta\n\tb\n}", "more than one embedded struct"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f["internal/rest/probe.go"] = strings.Replace(bodyHandler, "%s", c.types, 1)
			res := run(t, f)
			var got []string
			for _, d := range res.Diagnostics {
				if d.Rule == "DOV107" && d.Severity == analyzer.Error && strings.Contains(d.Message, c.want) {
					return
				}
				got = append(got, d.String())
			}
			t.Errorf("want DOV107 mentioning %q, got:\n%s", c.want, strings.Join(got, "\n"))
		})
	}
}

// Fields promoted from an unexported embedded struct are valid in bodies and
// inputs; generated code selects them through the outer value.
func TestPromotedFields(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f["internal/rest/probe.go"] = strings.Replace(bodyHandler, "%s", "type meta struct {\n\t// Name is checked.\n\tName string `json:\"name\" validate:\"required\"`\n}\n\n// Probe is a body.\ntype Probe struct {\n\tmeta\n\t// Count counts.\n\tCount int `json:\"count\"`\n}", 1) + `
type paging struct {
	// Page is the page.
	Page int ` + "`query:\"page\" default:\"1\" validate:\"min=1\"`" + `
}

// ListInput lists with shared paging.
type ListInput struct {
	paging
	// Q filters.
	Q string ` + "`query:\"q\"`" + `
}

// List lists notes.
//
//dovela:route GET /list
func (h *NoteHandler) List(ctx context.Context, in ListInput) error { return nil }
`
	res := run(t, f)
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected diagnostic: %s", d)
	}
	for _, r := range res.Routes {
		if r.Endpoint.Path != "/list" {
			continue
		}
		for _, fl := range r.Input.Fields {
			if fl.Param == "page" && fl.GoPath != "Page" {
				t.Errorf("GoPath = %q, want the promoted Page", fl.GoPath)
			}
		}
	}
}
