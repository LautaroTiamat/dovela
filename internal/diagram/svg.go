// Package diagram renders Dovela manifests as diagrams: endpoint flows,
// sequence diagrams, entity-relationship diagrams and the architecture map.
//
// Every diagram exists as SVG (laid out here, deterministically, without a
// browser or JavaScript) and as Mermaid text for embedding elsewhere.
//
// SVG output is styled only through classes (no inline styles), so that it can
// be served under a strict Content-Security-Policy; the docs UI ships CSS for
// those classes and Standalone embeds it for files.
package diagram

import (
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

// Typography assumed by the layout. The CSS uses a monospace stack whose
// advance is at most charW per character at fontSize.
const (
	fontSize  = 12.5
	charW     = 7.7
	smallSize = 10.5
	smallW    = 6.5
	lineH     = 16.0
)

// svg accumulates SVG elements.
type svg struct {
	b     strings.Builder
	w, h  float64
	title string
	class string
}

func newSVG(class, title string) *svg { return &svg{class: class, title: title} }

func (s *svg) raw(format string, a ...any) { fmt.Fprintf(&s.b, format, a...) }

func (s *svg) grow(x, y float64) {
	s.w = math.Max(s.w, x)
	s.h = math.Max(s.h, y)
}

func (s *svg) rect(x, y, w, h, r float64, class string) {
	s.grow(x+w, y+h)
	s.raw(`<rect class="%s" x="%s" y="%s" width="%s" height="%s" rx="%s"/>`, esc(class), f(x), f(y), f(w), f(h), f(r))
}

func (s *svg) line(x1, y1, x2, y2 float64, class string, arrow bool) {
	s.grow(math.Max(x1, x2), math.Max(y1, y2))
	m := ""
	if arrow {
		m = ` marker-end="url(#st-arrow)"`
	}
	s.raw(`<line class="%s" x1="%s" y1="%s" x2="%s" y2="%s"%s/>`, esc(class), f(x1), f(y1), f(x2), f(y2), m)
}

func (s *svg) path(d, class string, arrow bool) {
	m := ""
	if arrow {
		m = ` marker-end="url(#st-arrow)"`
	}
	s.raw(`<path class="%s" d="%s"%s/>`, esc(class), d, m)
}

func (s *svg) polygon(points []float64, class string) {
	var p []string
	for i := 0; i+1 < len(points); i += 2 {
		s.grow(points[i], points[i+1])
		p = append(p, f(points[i])+","+f(points[i+1]))
	}
	s.raw(`<polygon class="%s" points="%s"/>`, esc(class), strings.Join(p, " "))
}

// text writes one line of text. anchor is start, middle or end.
func (s *svg) text(x, y float64, anchor, class, text string) {
	s.raw(`<text class="%s" x="%s" y="%s" text-anchor="%s">%s</text>`, esc(class), f(x), f(y), anchor, esc(text))
}

// titled wraps the following elements in a group with a tooltip.
func (s *svg) group(class, tooltip string) {
	if tooltip != "" {
		s.raw(`<g class="%s"><title>%s</title>`, esc(class), esc(tooltip))
	} else {
		s.raw(`<g class="%s">`, esc(class))
	}
}

// item opens a group the docs UI can select: data holds name and value pairs
// written as data-* attributes, which say what the group draws.
func (s *svg) item(class, tooltip string, data ...string) {
	var attrs strings.Builder
	for i := 0; i+1 < len(data); i += 2 {
		fmt.Fprintf(&attrs, ` data-%s="%s"`, data[i], esc(data[i+1]))
	}
	if tooltip != "" {
		s.raw(`<g class="%s"%s><title>%s</title>`, esc(class), attrs.String(), esc(tooltip))
	} else {
		s.raw(`<g class="%s"%s>`, esc(class), attrs.String())
	}
}

func (s *svg) end() { s.b.WriteString(`</g>`) }

// cylinder draws a database table symbol.
func (s *svg) cylinder(x, y, w, h float64, class string) {
	ry := 5.0
	s.grow(x+w, y+h+ry)
	s.raw(`<path class="%s" d="M%s %s v%s a%s %s 0 0 0 %s 0 v-%s a%s %s 0 0 0 -%s 0 z"/>`,
		esc(class), f(x), f(y), f(h), f(w/2), f(ry), f(w), f(h), f(w/2), f(ry), f(w))
	s.raw(`<path class="%s st-cyl-top" d="M%s %s a%s %s 0 0 0 %s 0"/>`, esc(class), f(x), f(y), f(w/2), f(ry), f(w))
}

// String renders the document.
func (s *svg) String() string {
	w, h := math.Ceil(s.w+16), math.Ceil(s.h+16)
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" class="st-diagram %s" viewBox="0 0 %s %s" width="%s" height="%s" role="img" aria-label="%s">`,
		s.class, f(w), f(h), f(w), f(h), esc(s.title))
	fmt.Fprintf(&b, `<title>%s</title>`, esc(s.title))
	b.WriteString(`<defs><marker id="st-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path class="st-arrowhead" d="M0 0 L10 5 L0 10 z"/></marker></defs>`)
	b.WriteString(s.b.String())
	b.WriteString(`</svg>`)
	return b.String()
}

func f(v float64) string {
	if v == math.Trunc(v) {
		return fmt.Sprintf("%d", int64(v))
	}
	return fmt.Sprintf("%.1f", v)
}

var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")

func esc(s string) string { return escaper.Replace(s) }

// width estimates the rendered width of s.
func width(s string, small bool) float64 {
	n := float64(utf8.RuneCountInString(s))
	if small {
		return n * smallW
	}
	return n * charW
}

// wrap breaks s into lines of at most max runes, at spaces when possible,
// returning at most maxLines lines (the last one ellipsized).
func wrap(s string, max, maxLines int) []string {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return nil
	}
	var lines []string
	for s != "" && len(lines) < maxLines {
		r := []rune(s)
		if len(r) <= max {
			lines = append(lines, s)
			s = ""
			break
		}
		cut := max
		for i := max; i > max/2; i-- {
			if r[i] == ' ' {
				cut = i
				break
			}
		}
		lines = append(lines, strings.TrimSpace(string(r[:cut])))
		s = strings.TrimSpace(string(r[cut:]))
	}
	if s != "" {
		last := []rune(lines[len(lines)-1])
		if len(last) > max-1 {
			last = last[:max-1]
		}
		lines[len(lines)-1] = strings.TrimRight(string(last), " ") + "…"
	}
	return lines
}

// truncate shortens s to max runes with an ellipsis.
func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

// CSS styles every diagram class. Colors come from custom properties so the
// docs UI can theme them; the defaults below are used by Standalone.
const CSS = `
.st-diagram{--st-ink:#18181b;--st-paper:#ffffff;--st-muted:#71717a;--st-line:#a1a1aa;--st-inbound:#c2410c;--st-application:#0f766e;--st-domain:#4f46e5;--st-outbound:#be185d;--st-database:#475569;--st-error:#dc2626;--st-ok:#15803d;
 font-family:ui-monospace,"SF Mono","Cascadia Mono","JetBrains Mono",Menlo,Consolas,monospace;font-size:12.5px;max-width:100%;height:auto;color:var(--st-ink)}
.st-diagram text{fill:var(--st-ink)}
.st-diagram .st-small{font-size:10.5px;letter-spacing:.04em;fill:var(--st-muted)}
.st-diagram .st-kind{font-size:10.5px;letter-spacing:.08em;font-weight:600}
.st-diagram .st-strong{font-weight:600}
.st-diagram .st-cond{font-size:10.5px;font-style:italic;fill:var(--st-muted)}
.st-diagram .st-arrowhead{fill:var(--st-line)}
.st-diagram .st-dot{fill:var(--st-line)}
.st-diagram .st-edge{stroke:var(--st-line);stroke-width:1.4;fill:none}
.st-diagram .st-edge-err{stroke:var(--st-error);stroke-width:1.3;fill:none;stroke-dasharray:4 3}
.st-diagram .st-edge-db{stroke:var(--st-database);stroke-width:1.1;fill:none;stroke-dasharray:2 3}
.st-diagram .st-edge-return{stroke:var(--st-line);stroke-width:1.2;fill:none;stroke-dasharray:5 4}
.st-diagram .st-node{fill:var(--st-paper);stroke:var(--st-line);stroke-width:1.2}
.st-diagram .st-l-inbound .st-node{fill:color-mix(in srgb,var(--st-inbound) 9%,var(--st-paper));stroke:var(--st-inbound)}
.st-diagram .st-l-application .st-node{fill:color-mix(in srgb,var(--st-application) 9%,var(--st-paper));stroke:var(--st-application)}
.st-diagram .st-l-domain .st-node{fill:color-mix(in srgb,var(--st-domain) 9%,var(--st-paper));stroke:var(--st-domain)}
.st-diagram .st-l-outbound .st-node{fill:color-mix(in srgb,var(--st-outbound) 9%,var(--st-paper));stroke:var(--st-outbound)}
.st-diagram .st-l-database .st-node{fill:color-mix(in srgb,var(--st-database) 9%,var(--st-paper));stroke:var(--st-database)}
.st-diagram .st-l-inbound .st-kind{fill:var(--st-inbound)}
.st-diagram .st-l-application .st-kind{fill:var(--st-application)}
.st-diagram .st-l-domain .st-kind{fill:var(--st-domain)}
.st-diagram .st-l-outbound .st-kind{fill:var(--st-outbound)}
.st-diagram .st-l-database .st-kind{fill:var(--st-database)}
.st-diagram .st-guard .st-node{fill:color-mix(in srgb,var(--st-error) 6%,var(--st-paper));stroke:var(--st-error)}
.st-diagram .st-guard .st-kind{fill:var(--st-error)}
.st-diagram .st-tx .st-node{fill:var(--st-paper);stroke:var(--st-ink);stroke-dasharray:3 2}
.st-diagram .st-tx .st-kind{fill:var(--st-ink)}
.st-diagram .st-terminal{fill:var(--st-ink);stroke:none}
.st-diagram .st-terminal-text{fill:var(--st-paper);font-weight:600}
.st-diagram .st-exit{fill:color-mix(in srgb,var(--st-error) 10%,var(--st-paper));stroke:var(--st-error);stroke-width:1.1}
.st-diagram .st-exit-text{fill:var(--st-error);font-size:11px}
.st-diagram .st-branch{font-size:9.5px;font-weight:700;letter-spacing:.06em}
.st-diagram .st-branch-bg{fill:var(--st-paper);stroke-width:1}
.st-diagram .st-branch-bg-yes{stroke:var(--st-error)}
.st-diagram .st-branch-bg-no{stroke:var(--st-ok)}
.st-diagram .st-branch-yes{fill:var(--st-error)}
.st-diagram .st-branch-no{fill:var(--st-ok)}
.st-diagram .st-table{fill:color-mix(in srgb,var(--st-database) 8%,var(--st-paper));stroke:var(--st-database);stroke-width:1.1}
.st-diagram .st-cyl-top{fill:none}
.st-diagram .st-frame-uc{fill:color-mix(in srgb,var(--st-application) 4%,transparent);stroke:color-mix(in srgb,var(--st-application) 45%,transparent);stroke-width:1}
.st-diagram .st-frame-tx{fill:none;stroke:var(--st-ink);stroke-width:1;stroke-dasharray:6 4}
.st-diagram .st-frame-label{font-size:10.5px;letter-spacing:.06em;fill:var(--st-muted)}
.st-diagram .st-lifeline{stroke:var(--st-line);stroke-width:1;stroke-dasharray:3 4}
.st-diagram .st-actor{fill:var(--st-paper);stroke:var(--st-ink);stroke-width:1.2}
.st-diagram .st-band{stroke:none}
.st-diagram .st-band-inbound{fill:color-mix(in srgb,var(--st-inbound) 10%,var(--st-paper))}
.st-diagram .st-band-application{fill:color-mix(in srgb,var(--st-application) 10%,var(--st-paper))}
.st-diagram .st-band-ports{fill:color-mix(in srgb,var(--st-muted) 10%,var(--st-paper))}
.st-diagram .st-band-domain{fill:color-mix(in srgb,var(--st-domain) 12%,var(--st-paper))}
.st-diagram .st-band-outbound{fill:color-mix(in srgb,var(--st-outbound) 10%,var(--st-paper))}
.st-diagram .st-band-title{font-weight:700;letter-spacing:.1em;font-size:11px}
.st-diagram .st-chip{fill:var(--st-paper);stroke:var(--st-line);stroke-width:1}
.st-diagram .st-er-head{fill:var(--st-ink)}
.st-diagram .st-er-head-text{fill:var(--st-paper);font-weight:600}
.st-diagram .st-er-body{fill:var(--st-paper);stroke:var(--st-ink);stroke-width:1.2}
.st-diagram .st-er-sep{stroke:color-mix(in srgb,var(--st-line) 50%,transparent);stroke-width:1}
.st-diagram .st-er-key{fill:var(--st-inbound);font-weight:600;font-size:10.5px}
.st-diagram .st-er-type{fill:var(--st-muted)}
.st-diagram .st-er-rel{stroke:var(--st-ink);stroke-width:1.2;fill:none}
.st-diagram .st-er-card{font-size:10.5px;fill:var(--st-ink);font-weight:600}
.st-diagram .st-empty{fill:var(--st-muted)}
@media (prefers-color-scheme:dark){.st-diagram{--st-ink:#f4f4f5;--st-paper:#18181b;--st-muted:#a1a1aa;--st-line:#71717a;--st-inbound:#fb923c;--st-application:#2dd4bf;--st-domain:#818cf8;--st-outbound:#f472b6;--st-database:#94a3b8;--st-error:#f87171;--st-ok:#4ade80}}
`

// Standalone wraps a rendered SVG so it displays correctly on its own, with
// the diagram styles embedded.
func Standalone(svgText string) string {
	i := strings.Index(svgText, "<defs>")
	if i < 0 {
		return svgText
	}
	return `<?xml version="1.0" encoding="UTF-8"?>` + "\n" + svgText[:i] + "<style>" + CSS + "</style>" + svgText[i:] + "\n"
}

// empty renders a placeholder diagram with a message.
func empty(class, title, msg string) string {
	s := newSVG(class, title)
	s.text(8, 24, "start", "st-empty", msg)
	s.grow(width(msg, false)+8, 30)
	return s.String()
}
