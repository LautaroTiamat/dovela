package main

import (
	"fmt"
	"html/template"
	"path/filepath"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/diagram"
)

// diagramTab is one diagram of the home page.
type diagramTab struct {
	ID    string
	Label string
	SVG   template.HTML
}

// showcase draws the diagrams of the endpoint of the README (POST
// /api/v1/books of examples/bookstore) in each language, with the same
// analyzer and renderer the docs UI uses: what the home page shows is what
// Dovela makes of that code.
func showcase(root, version string) (map[string][]diagramTab, error) {
	res, err := analyzer.Run(analyzer.Options{Dir: filepath.Join(root, "examples", "bookstore"), Version: version})
	if err != nil {
		return nil, fmt.Errorf("examples/bookstore: %w", err)
	}
	for _, d := range res.Diagnostics {
		if d.Severity == analyzer.Error {
			return nil, fmt.Errorf("examples/bookstore: %s", d)
		}
	}
	m := res.Manifest
	var ep = -1
	for i, e := range m.Endpoints {
		if e.Method == "POST" && e.Path == "/api/v1/books" {
			ep = i
		}
	}
	if ep < 0 {
		return nil, fmt.Errorf("examples/bookstore has no POST /api/v1/books, the endpoint of the README")
	}
	out := map[string][]diagramTab{}
	for _, lang := range []string{"en", "es"} {
		e := &m.Endpoints[ep]
		for _, t := range []struct{ id, svg string }{
			{"flow", diagram.FlowSVG(m, e, lang)},
			{"sequence", diagram.SequenceSVG(m, e, lang)},
			{"arch", diagram.ArchitectureSVG(m, lang)},
			{"er", diagram.ERSVG(m, lang)},
		} {
			// One page holds several diagrams: each keeps its own marker.
			svg := strings.ReplaceAll(t.svg, "st-arrow", "st-arrow-"+t.id)
			out[lang] = append(out[lang], diagramTab{ID: t.id, Label: ui[lang]["tab."+t.id], SVG: template.HTML(svg)}) //nolint:gosec // drawn by package diagram, which escapes every text
		}
	}
	return out, nil
}

// diagramCSS styles the diagrams; site.css gives their colors the theme's.
var diagramCSS = diagram.CSS
