package diagram

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// Architecture bands, top to bottom: adapters, use cases, ports, domain. The
// picture reads like geological dovela: everything rests on the domain.
var archBands = [][]string{
	{model.LayerInbound, model.LayerOutbound},
	{model.LayerApplication},
	{model.LayerPorts},
	{model.LayerDomain},
}

var layerTitle = map[string]string{
	model.LayerInbound:     "INBOUND ADAPTERS",
	model.LayerOutbound:    "OUTBOUND ADAPTERS",
	model.LayerApplication: "APPLICATION",
	model.LayerPorts:       "PORTS",
	model.LayerDomain:      "DOMAIN",
}

const (
	archW      = 880.0
	archGutter = 120.0
	archChipH  = 40.0
	archChipG  = 10.0
	archPad    = 14.0
)

// ArchitectureSVG renders the layers, their components and the imports
// between layers.
func ArchitectureSVG(m *model.Manifest, lang string) string {
	w := words(lang)
	s := newSVG("st-arch", fmt.Sprintf(w.t("Architecture of %s"), m.App.Name))
	layers := map[string]model.Layer{}
	for _, l := range m.Architecture.Layers {
		layers[l.Name] = l
	}
	x0 := 16 + archGutter
	y := 16.0
	bandSpan := map[string][2]float64{}
	for _, band := range archBands {
		cellW := archW / float64(len(band))
		bandH := 0.0
		type cell struct {
			name  string
			x     float64
			chips [][4]float64 // x, y, w, index
		}
		var cells []cell
		for i, name := range band {
			cx := x0 + float64(i)*cellW
			c := cell{name: name, x: cx}
			comps := layers[name].Components
			px, py := cx+archPad, y+archPad+20
			rowEnd := py
			for k, comp := range comps {
				cw := math.Max(width(comp.Name, false), width(w.t(comp.Kind), true)) + 24
				cw = math.Min(cw, cellW-2*archPad)
				if px+cw > cx+cellW-archPad && px > cx+archPad {
					px = cx + archPad
					py += archChipH + archChipG
				}
				c.chips = append(c.chips, [4]float64{px, py, cw, float64(k)})
				px += cw + archChipG
				rowEnd = py + archChipH
			}
			if len(comps) == 0 {
				rowEnd = py + 18
			}
			bandH = math.Max(bandH, rowEnd-y+archPad)
			cells = append(cells, c)
		}
		for _, c := range cells {
			s.rect(c.x, y, cellW-4, bandH, 4, "st-band st-band-"+c.name)
			s.text(c.x+archPad, y+archPad+6, "start", "st-band-title", w.t(layerTitle[c.name]))
			pk := layers[c.name].Packages
			if len(pk) > 0 {
				s.text(c.x+cellW-4-archPad, y+archPad+6, "end", "st-small", truncate(strings.Join(pk, ", "), 48))
			}
			comps := layers[c.name].Components
			if len(comps) == 0 {
				s.text(c.x+archPad, y+archPad+34, "start", "st-small", w.t("nothing here yet"))
			}
			for _, ch := range c.chips {
				comp := comps[int(ch[3])]
				tip := w.t(comp.Kind) + " " + comp.Package + "." + comp.Name
				if comp.Doc != "" {
					tip += "\n" + comp.Doc
				}
				s.group("st-comp st-l-"+c.name, tip)
				s.rect(ch[0], ch[1], ch[2], archChipH, 5, "st-chip")
				s.text(ch[0]+12, ch[1]+16, "start", "st-small", w.t(comp.Kind))
				s.text(ch[0]+12, ch[1]+31, "start", "st-strong", truncate(comp.Name, int((ch[2]-24)/charW)))
				s.end()
			}
			bandSpan[c.name] = [2]float64{y, y + bandH}
		}
		y += bandH + 8
	}

	// Import edges in the left gutter: one lane per edge, with staggered
	// start and end points so that no two edges share a segment.
	type edge struct {
		e      model.DepEdge
		y1, y2 float64
	}
	var edges []edge
	outN, inN := map[float64]int{}, map[float64]int{}
	for _, e := range m.Architecture.Edges {
		from, okF := bandSpan[e.From]
		to, okT := bandSpan[e.To]
		if !okF || !okT || e.From == e.To {
			continue
		}
		y1 := from[0] + 22 + float64(outN[from[0]])*9
		outN[from[0]]++
		y2 := to[1] - 12 - float64(inN[to[0]])*9
		inN[to[0]]++
		edges = append(edges, edge{e, y1, y2})
	}
	lane := x0 - 16
	step := math.Min(13, (archGutter-24)/math.Max(1, float64(len(edges))))
	for _, ed := range edges {
		s.group("st-dep", fmt.Sprintf(w.t("%s imports %s (%d package imports)"), w.layer(ed.e.From), w.layer(ed.e.To), ed.e.Count))
		s.path(fmt.Sprintf("M%s %s H%s V%s H%s", f(x0), f(ed.y1), f(lane), f(ed.y2), f(x0-2)), "st-edge", true)
		s.raw(`<circle class="st-dot" cx="%s" cy="%s" r="2.5"/>`, f(x0), f(ed.y1))
		s.end()
		lane -= step
	}
	s.text(16, y+14, "start", "st-small", w.t("Arrows on the left: imports between layers. Dependencies point inward, toward the domain."))
	s.grow(x0+archW, y+20)
	return s.String()
}

// ArchitectureMermaid renders the architecture as a Mermaid flowchart.
func ArchitectureMermaid(m *model.Manifest, lang string) string {
	w := words(lang)
	var b strings.Builder
	b.WriteString("flowchart TB\n")
	ids := map[string]int{} // components of two packages may share a name
	for _, l := range m.Architecture.Layers {
		fmt.Fprintf(&b, "  subgraph %s[%s]\n", safeID(l.Name), mq(w.t(layerTitle[l.Name])))
		if len(l.Components) == 0 {
			fmt.Fprintf(&b, "    %s_empty[%s]\n", safeID(l.Name), mq(w.t("(empty)")))
		}
		for _, c := range l.Components {
			id := safeID(l.Name) + "_" + safeID(c.Name)
			if ids[id]++; ids[id] > 1 {
				id += "_" + strconv.Itoa(ids[id])
			}
			fmt.Fprintf(&b, "    %s[%s]\n", id, mq(w.t(c.Kind)+"<br/>"+c.Name))
		}
		b.WriteString("  end\n")
	}
	for _, e := range m.Architecture.Edges {
		if e.From != e.To {
			fmt.Fprintf(&b, "  %s -->|%d| %s\n", safeID(e.From), e.Count, safeID(e.To))
		}
	}
	return b.String()
}
