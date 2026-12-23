package diagram_test

import (
	"encoding/xml"
	"io"
	"regexp"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/diagram"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

const hostile = `Returns one note <script>alert("x")</script> & more.`

// manifest analyzes the base application with a hostile summary and adds two
// related tables, so every diagram has content to draw.
func manifest(t *testing.T) *model.Manifest {
	t.Helper()
	f := testmod.Base()
	f.Replace(t, "internal/rest/notes.go", "// GetNote returns one note.", "// GetNote "+strings.TrimPrefix(hostile, "Returns "))
	res, err := analyzer.Run(analyzer.Options{Dir: testmod.Write(t, f), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range res.Diagnostics {
		if d.Severity == analyzer.Error {
			t.Fatalf("unexpected diagnostic: %s", d)
		}
	}
	m := res.Manifest
	m.Tables = []model.Table{
		{Name: "notes", Model: "NoteRecord", Columns: []model.Column{{Name: "id", Type: "bigint", PrimaryKey: true}, {Name: "text<&>", Type: "text"}}},
		{Name: "tags", Model: "TagRecord", Columns: []model.Column{{Name: "id", Type: "bigint", PrimaryKey: true}, {Name: "note_id", Type: "bigint", ForeignKey: "notes.id"}},
			Relations: nil},
	}
	m.Tables[0].Relations = []model.Relation{{Kind: "has_many", Table: "tags", Field: "Tags", ForeignKey: "note_id", References: "id"}}
	return m
}

func wellFormed(t *testing.T, name, svg string) {
	t.Helper()
	if !strings.HasPrefix(strings.TrimPrefix(svg, `<?xml version="1.0" encoding="UTF-8"?>
`), "<svg") {
		t.Errorf("%s does not start with <svg: %.40q", name, svg)
	}
	dec := xml.NewDecoder(strings.NewReader(svg))
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("%s is not well-formed XML: %v", name, err)
		}
		if se, ok := tok.(xml.StartElement); ok {
			switch strings.ToLower(se.Name.Local) {
			case "script", "foreignobject", "iframe":
				t.Errorf("%s contains a <%s> element", name, se.Name.Local)
			}
			for _, a := range se.Attr {
				if strings.HasPrefix(strings.ToLower(a.Name.Local), "on") {
					t.Errorf("%s has an event handler attribute %s", name, a.Name.Local)
				}
			}
		}
	}
}

func TestSVGsAreSafeAndWellFormed(t *testing.T) {
	m := manifest(t)
	ep := &m.Endpoints[0]
	if !strings.Contains(ep.Summary, "<script>") {
		t.Fatalf("the hostile summary did not reach the manifest: %q", ep.Summary)
	}
	svgs := map[string]string{
		"flow":         diagram.FlowSVG(m, ep, "en"),
		"sequence":     diagram.SequenceSVG(m, ep, "en"),
		"er":           diagram.ERSVG(m, "en"),
		"architecture": diagram.ArchitectureSVG(m, "en"),
		"er-empty":     diagram.ERSVG(&model.Manifest{}, "en"),
	}
	for name, s := range svgs {
		wellFormed(t, name, s)
	}
	if !strings.Contains(svgs["er"], "notes") || !strings.Contains(svgs["er"], "tags") {
		t.Error("the ER diagram lacks its tables")
	}
	if !strings.Contains(svgs["architecture"], "NoteHandler") {
		t.Error("the architecture diagram lacks the handler")
	}
	st := diagram.Standalone(svgs["flow"])
	wellFormed(t, "standalone", st)
	if !strings.Contains(st, "<style>") || !strings.Contains(st, ".st-node") {
		t.Error("the standalone SVG does not embed its stylesheet")
	}
}

func TestDeterministic(t *testing.T) {
	m := manifest(t)
	ep := &m.Endpoints[0]
	render := func() string {
		return diagram.FlowSVG(m, ep, "en") + diagram.ArchitectureSVG(m, "en") + diagram.ERSVG(m, "en")
	}
	first := render()
	for i := 0; i < 3; i++ {
		if render() != first {
			t.Fatal("diagram output changes between runs")
		}
	}
}

func TestMermaid(t *testing.T) {
	m := manifest(t)
	ep := &m.Endpoints[0]
	for name, s := range map[string]string{
		"flow":         diagram.FlowMermaid(m, ep, "en"),
		"sequence":     diagram.SequenceMermaid(m, ep, "en"),
		"er":           diagram.ERMermaid(m, "en"),
		"architecture": diagram.ArchitectureMermaid(m, "en"),
	} {
		if strings.TrimSpace(s) == "" {
			t.Errorf("%s Mermaid is empty", name)
		}
		if strings.Contains(s, "<script>") {
			t.Errorf("%s Mermaid carries raw HTML", name)
		}
	}
	if !strings.HasPrefix(diagram.SequenceMermaid(m, ep, "en"), "sequenceDiagram") || !strings.HasPrefix(diagram.ERMermaid(m, "en"), "erDiagram") {
		t.Error("unexpected Mermaid diagram types")
	}
}

// Diagrams speak the reader's language and stay well formed in it.
func TestSpanish(t *testing.T) {
	m := manifest(t)
	ep := &m.Endpoints[0]
	render := func(l string) map[string]string {
		return map[string]string{
			"flow":         diagram.FlowSVG(m, ep, l),
			"sequence":     diagram.SequenceSVG(m, ep, l),
			"er":           diagram.ERSVG(m, l),
			"architecture": diagram.ArchitectureSVG(m, l),
			"er-empty":     diagram.ERSVG(&model.Manifest{}, l),
		}
	}
	svgs, english := render("es"), render("en")
	for name, s := range svgs {
		wellFormed(t, "es "+name, s)
		if s == english[name] {
			t.Errorf("the %s diagram is the same in Spanish and English", name)
		}
	}
	if !strings.Contains(svgs["sequence"], "Cliente") {
		t.Error("the sequence diagram does not name the client in Spanish")
	}
	if !strings.Contains(svgs["flow"], "Responde") {
		t.Error("the flow diagram does not translate its responses")
	}
	if !strings.Contains(svgs["architecture"], "Arquitectura de") {
		t.Error("the architecture diagram title is not translated")
	}
	if !strings.Contains(diagram.FlowMermaid(m, ep, "es"), "Responde") {
		t.Error("the Mermaid flow is not translated")
	}
}

// A check is a decision: its error exit is the "yes" branch and the step after
// it the "no" branch. Every step, exit and table carries data-* attributes the
// docs UI uses to open its detail.
func TestFlowBranchesAndItems(t *testing.T) {
	m := &model.Manifest{Errors: []model.ErrorDef{{Code: "duplicate", Status: 409, Message: "Taken"}}}
	ep := &model.Endpoint{Method: "POST", Path: "/items", Flow: []model.Step{
		{Kind: model.StepCall, Text: "Look the name up.", Target: "Repo.Exists", Layer: model.LayerOutbound,
			Tables: []model.TableAccess{{Table: "items", Operations: []string{"SELECT"}}}},
		{Kind: model.StepGuard, Text: "Check: exists", Condition: "exists", Error: "duplicate"},
		{Kind: model.StepCall, Text: "Insert it.", Target: "Repo.Create", Layer: model.LayerOutbound},
		{Kind: model.StepReturn, Text: "Respond 201 Created", Layer: model.LayerInbound},
	}}
	for lang, words := range map[string][2]string{"en": {"yes", "no"}, "es": {"sí", "no"}} {
		svg := diagram.FlowSVG(m, ep, lang)
		wellFormed(t, "flow-"+lang, svg)
		for _, want := range []string{
			`data-step="start"`, `data-step="0"`, `data-step="1"`, `data-step="3"`,
			`data-step="1" data-exit="duplicate"`, `data-step="0" data-table="items"`,
			`st-branch-yes" .*>` + strings.ToUpper(words[0]) + `</text>`, `st-branch-no" .*>` + strings.ToUpper(words[1]) + `</text>`,
		} {
			if !regexp.MustCompile(want).MatchString(svg) {
				t.Errorf("%s flow SVG lacks %s", lang, want)
			}
		}
		if n := strings.Count(svg, "st-branch-no"); n != 1 {
			t.Errorf("%s: %d \"no\" labels, want 1 (only below the check)", lang, n)
		}
		mm := diagram.FlowMermaid(m, ep, lang)
		for _, want := range []string{"s2 -. " + words[0] + " .-> e_duplicate", "s2 -- " + words[1] + " --> s3", "s1 --> s2"} {
			if !strings.Contains(mm, want) {
				t.Errorf("%s Mermaid lacks %q:\n%s", lang, want, mm)
			}
		}
	}
}

// The frames and conditions of a sequence are translated, and components of
// two packages with the same name stay apart.
func TestSequenceWordsAndArchitectureIDs(t *testing.T) {
	m := &model.Manifest{Errors: []model.ErrorDef{{Code: "no_stock", Status: 409}}}
	ep := &model.Endpoint{Method: "POST", Path: "/x", Handler: "http.Handler.Sell", Status: 200, Flow: []model.Step{
		{Kind: model.StepUseCase, Target: "Sell.Execute"},
		{Kind: model.StepTxBegin, Target: "Tx.Do", Depth: 1},
		{Kind: model.StepGuard, Text: "Check: stock < 1", Condition: "stock < 1", Error: "no_stock", Depth: 2},
		{Kind: model.StepTxCommit, Target: "Tx.Do", Depth: 1},
		{Kind: model.StepReturn, Text: "Respond 200 OK"}}}
	svg := diagram.SequenceSVG(m, ep, "es")
	if !strings.Contains(svg, ">transacción<") || !strings.Contains(svg, ">si stock") {
		t.Error("the sequence keeps English words in Spanish")
	}
	m.Architecture.Layers = []model.Layer{{Name: "inbound", Components: []model.Component{
		{Name: "Handler", Kind: "handler", Package: "books"}, {Name: "Handler", Kind: "handler", Package: "orders"}}}}
	mmd := diagram.ArchitectureMermaid(m, "en")
	if !strings.Contains(mmd, " inbound_Handler[") || !strings.Contains(mmd, " inbound_Handler_2[") {
		t.Errorf("two components share a node:\n%s", mmd)
	}
}

// Manifests of v1.0 wrote "if " before the condition of a plain branch: the
// diagrams draw such a condition once, without "if if" or "when if".
func TestNoDoubledIf(t *testing.T) {
	m := &model.Manifest{Errors: []model.ErrorDef{{Code: "late", Status: 409}}}
	ep := &model.Endpoint{Method: "POST", Path: "/x", Handler: "http.Handler.Do", Status: 200, Flow: []model.Step{
		{Kind: model.StepUseCase, Target: "Do.Execute"},
		{Kind: model.StepCall, Text: "Notify.", Target: "Mail.Send", Layer: model.LayerOutbound, Condition: "if ready", Depth: 1},
		{Kind: model.StepGuard, Text: "Check: done", Condition: "if ready and if done", Error: "late", Depth: 1},
		{Kind: model.StepReturn, Text: "Respond 200 OK"}}}
	for name, out := range map[string]string{
		"flow SVG":         diagram.FlowSVG(m, ep, "en"),
		"flow Mermaid":     diagram.FlowMermaid(m, ep, "en"),
		"sequence SVG":     diagram.SequenceSVG(m, ep, "en"),
		"sequence Mermaid": diagram.SequenceMermaid(m, ep, "en"),
	} {
		if strings.Contains(out, "if if") || strings.Contains(out, "when if") || strings.Contains(out, "and if") {
			t.Errorf("%s doubles the if:\n%s", name, out)
		}
	}
	if svg := diagram.FlowSVG(m, ep, "en"); !strings.Contains(svg, "if ready and done") || !strings.Contains(svg, "when ready") {
		t.Errorf("flow SVG lacks the conditions:\n%s", svg)
	}
	if mm := diagram.SequenceMermaid(m, ep, "en"); !strings.Contains(mm, "(if ready and done)") {
		t.Errorf("sequence Mermaid lacks the condition:\n%s", mm)
	}
	if svg := diagram.SequenceSVG(m, ep, "en"); !strings.Contains(svg, "if ready and done") {
		t.Errorf("sequence SVG lacks the condition:\n%s", svg)
	}
}
