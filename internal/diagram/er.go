package diagram

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/model"
)

const (
	erRowH   = 20.0
	erHeadH  = 28.0
	erGapX   = 90.0
	erGapY   = 60.0
	erPerRow = 3 // at least, while there are as many tables
)

// erColumns is how many tables a row of the diagram holds: three, or more
// for a large model, so that the drawing stays about as wide as it is tall
// (a table box is a bit wider than tall) instead of a narrow strip.
func erColumns(n int) int {
	return min(n, max(erPerRow, int(math.Ceil(math.Sqrt(1.25*float64(n))))))
}

type erBox struct {
	t     *model.Table
	x, y  float64
	w, h  float64
	colY  map[string]float64 // column name -> center y
	nameW float64
	typeW float64
}

// erLink is a relation between a child (holding the foreign key) and its parent.
type erLink struct {
	child, parent string
	fk, ref       string
	many          bool // parent has many children
}

func erLinks(m *model.Manifest) []erLink {
	seen := map[string]int{}
	var out []erLink
	add := func(l erLink) {
		key := l.child + "." + l.fk + ">" + l.parent
		if i, ok := seen[key]; ok {
			// A belongs-to cannot tell whether the parent has one or many:
			// the has-one of the other side can.
			out[i].many = out[i].many && l.many
			return
		}
		seen[key] = len(out)
		out = append(out, l)
	}
	for _, t := range m.Tables {
		for _, r := range t.Relations {
			switch r.Kind {
			case model.RelBelongsTo:
				add(erLink{child: t.Name, parent: r.Table, fk: r.ForeignKey, ref: r.References, many: true})
			case model.RelHasMany:
				add(erLink{child: r.Table, parent: t.Name, fk: r.ForeignKey, ref: r.References, many: true})
			case model.RelHasOne:
				add(erLink{child: r.Table, parent: t.Name, fk: r.ForeignKey, ref: r.References, many: false})
			}
		}
	}
	// A has-many and a belongs-to describe the same link: keep one.
	sort.SliceStable(out, func(i, j int) bool { return out[i].child+out[i].parent < out[j].child+out[j].parent })
	return out
}

// erOrder places related tables next to each other (breadth-first over links).
func erOrder(m *model.Manifest, links []erLink) []*model.Table {
	adj := map[string][]string{}
	for _, l := range links {
		adj[l.parent] = append(adj[l.parent], l.child)
		adj[l.child] = append(adj[l.child], l.parent)
	}
	byName := map[string]*model.Table{}
	for i := range m.Tables {
		byName[m.Tables[i].Name] = &m.Tables[i]
	}
	var out []*model.Table
	done := map[string]bool{}
	for i := range m.Tables {
		start := m.Tables[i].Name
		if done[start] {
			continue
		}
		queue := []string{start}
		done[start] = true
		for len(queue) > 0 {
			n := queue[0]
			queue = queue[1:]
			if t, ok := byName[n]; ok {
				out = append(out, t)
			}
			next := append([]string(nil), adj[n]...)
			sort.Strings(next)
			for _, c := range next {
				if !done[c] {
					done[c] = true
					queue = append(queue, c)
				}
			}
		}
	}
	return out
}

// ERSVG renders the persistence models as an entity-relationship diagram.
func ERSVG(m *model.Manifest, lang string) string {
	w := words(lang)
	title := w.t("Data model")
	if len(m.Tables) == 0 {
		return empty("st-er", title, w.t("No persistence models were found."))
	}
	links := erLinks(m)
	tables := erOrder(m, links)
	boxes := map[string]*erBox{}
	var list []*erBox
	for _, t := range tables {
		b := &erBox{t: t, colY: map[string]float64{}}
		b.nameW = width(t.Name, false) + 24
		for _, c := range t.Columns {
			b.nameW = math.Max(b.nameW, width(c.Name, false)+44)
			b.typeW = math.Max(b.typeW, width(truncate(c.Type, 22), true)+18)
		}
		b.w = math.Max(b.nameW+b.typeW+12, 200)
		b.h = erHeadH + float64(len(t.Columns))*erRowH + 6
		boxes[t.Name] = b
		list = append(list, b)
	}
	// Grid placement: rows of erPerRow, column widths and row heights by max.
	cols := erColumns(len(list))
	colW := make([]float64, cols)
	var rowH []float64
	for i, b := range list {
		c, r := i%cols, i/cols
		colW[c] = math.Max(colW[c], b.w)
		if r >= len(rowH) {
			rowH = append(rowH, 0)
		}
		rowH[r] = math.Max(rowH[r], b.h)
	}
	for i, b := range list {
		c, r := i%cols, i/cols
		x := 20.0
		for j := 0; j < c; j++ {
			x += colW[j] + erGapX
		}
		y := 20.0
		for j := 0; j < r; j++ {
			y += rowH[j] + erGapY
		}
		b.x, b.y = x, y
		for k, col := range b.t.Columns {
			b.colY[col.Name] = y + erHeadH + float64(k)*erRowH + erRowH/2 + 2
		}
	}

	s := newSVG("st-er", title)
	// Relations first, under the boxes.
	for _, l := range links {
		cb, pb := boxes[l.child], boxes[l.parent]
		if cb == nil || pb == nil {
			continue
		}
		cy := cb.colY[l.fk]
		if cy == 0 {
			cy = cb.y + erHeadH/2
		}
		ref := l.ref
		if ref == "" {
			ref = "id"
		}
		py := pb.colY[ref]
		if py == 0 {
			py = pb.y + erHeadH/2
		}
		var cx, px, cdir, pdir float64
		switch {
		case cb.x > pb.x+pb.w/2:
			cx, px, cdir, pdir = cb.x, pb.x+pb.w, -1, 1
		case cb.x+cb.w < pb.x+pb.w/2:
			cx, px, cdir, pdir = cb.x+cb.w, pb.x, 1, -1
		default: // same column: loop on the left side
			cx, px, cdir, pdir = cb.x, pb.x, -1, -1
		}
		var d string
		if cdir == pdir {
			out := math.Min(cx, px) - 30
			d = fmt.Sprintf("M%s %s H%s V%s H%s", f(cx), f(cy), f(out), f(py), f(px))
		} else {
			mid := (cx + px) / 2
			d = fmt.Sprintf("M%s %s H%s V%s H%s", f(cx), f(cy), f(mid), f(py), f(px))
		}
		s.group("st-rel", fmt.Sprintf("%s.%s → %s.%s", l.child, l.fk, l.parent, ref))
		s.path(d, "st-er-rel", false)
		many := "N"
		if !l.many {
			many = "1"
		}
		s.text(cx+cdir*10, cy-5, anchorFor(cdir), "st-er-card", many)
		s.text(px+pdir*10, py-5, anchorFor(pdir), "st-er-card", "1")
		s.end()
	}
	for _, b := range list {
		tip := b.t.Model
		if b.t.Doc != "" {
			tip += ": " + b.t.Doc
		}
		s.item("st-entity", tip, "entity", b.t.Name)
		s.rect(b.x, b.y, b.w, b.h, 6, "st-er-body")
		s.raw(`<path class="st-er-head" d="M%s %s h%s a6 6 0 0 1 6 6 v%s h-%s v-%s a6 6 0 0 1 6 -6 z"/>`,
			f(b.x+6), f(b.y), f(b.w-12), f(erHeadH-6), f(b.w), f(erHeadH-6))
		s.text(b.x+12, b.y+erHeadH/2+4.5, "start", "st-er-head-text", b.t.Name)
		if b.t.SoftDelete {
			s.text(b.x+b.w-10, b.y+erHeadH/2+4, "end", "st-er-head-text st-small", "soft delete")
		}
		for k, c := range b.t.Columns {
			y := b.y + erHeadH + float64(k)*erRowH
			if k > 0 {
				s.line(b.x+1, y+2, b.x+b.w-1, y+2, "st-er-sep", false)
			}
			key := ""
			switch {
			case c.PrimaryKey:
				key = "PK"
			case c.ForeignKey != "":
				key = "FK"
			case c.Unique:
				key = "UQ"
			}
			if key != "" {
				s.text(b.x+10, y+erRowH/2+6, "start", "st-er-key", key)
			}
			cls := ""
			if !c.Nullable {
				cls = "st-strong"
			}
			s.item("st-col", columnTip(c, w), "column", c.Name)
			s.text(b.x+34, y+erRowH/2+6, "start", cls, c.Name)
			s.text(b.x+b.w-10, y+erRowH/2+6, "end", "st-small st-er-type", truncate(c.Type, 22))
			s.end()
		}
		s.end()
	}
	return s.String()
}

func anchorFor(dir float64) string {
	if dir < 0 {
		return "end"
	}
	return "start"
}

func columnTip(c model.Column, w words) string {
	parts := []string{c.Name + " " + c.Type}
	if c.PrimaryKey {
		parts = append(parts, w.t("primary key"))
	}
	if c.AutoIncrement {
		parts = append(parts, w.t("auto increment"))
	}
	if c.Unique {
		parts = append(parts, w.t("unique"))
	}
	if c.Index != "" {
		parts = append(parts, w.t("index ")+c.Index)
	}
	if c.Nullable {
		parts = append(parts, w.t("nullable"))
	} else {
		parts = append(parts, w.t("not null"))
	}
	if c.Default != "" {
		parts = append(parts, w.t("default ")+c.Default)
	}
	if c.ForeignKey != "" {
		parts = append(parts, w.t("references ")+c.ForeignKey)
	}
	s := strings.Join(parts, ", ")
	if c.Description != "" {
		s += "\n" + c.Description
	}
	return s
}

// ERMermaid renders the persistence models as a Mermaid ER diagram.
func ERMermaid(m *model.Manifest, lang string) string {
	_ = lang // Mermaid ER syntax has no free text to translate.
	var b strings.Builder
	b.WriteString("erDiagram\n")
	for _, t := range m.Tables {
		fmt.Fprintf(&b, "  %s {\n", safeID(t.Name))
		for _, c := range t.Columns {
			var keys []string
			if c.PrimaryKey {
				keys = append(keys, "PK")
			}
			if c.ForeignKey != "" {
				keys = append(keys, "FK")
			}
			if c.Unique {
				keys = append(keys, "UK")
			}
			typ := safeID(strings.ReplaceAll(c.Type, " ", "_"))
			line := fmt.Sprintf("    %s %s", typ, safeID(c.Name))
			if len(keys) > 0 {
				line += " " + strings.Join(keys, ",")
			}
			b.WriteString(line + "\n")
		}
		b.WriteString("  }\n")
	}
	for _, l := range erLinks(m) {
		card := "||--o{"
		if !l.many {
			card = "||--o|"
		}
		fmt.Fprintf(&b, "  %s %s %s : %q\n", safeID(l.parent), card, safeID(l.child), l.fk)
	}
	return b.String()
}
