package diagram

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// Flow layout constants.
const (
	flowSpineW   = 330.0
	flowIndent   = 14.0
	flowRowGap   = 30.0
	flowPad      = 10.0
	flowExitH    = 24.0
	flowExitGap  = 6.0
	flowTableW   = 190.0
	flowTableH   = 34.0
	flowTableGap = 12.0
	flowLaneGap  = 60.0
)

var kindLabel = map[string]string{
	model.StepHandler:  "HANDLER",
	model.StepUseCase:  "USE CASE",
	model.StepCall:     "PORT",
	model.StepDomain:   "DOMAIN",
	model.StepGuard:    "CHECK",
	model.StepTxBegin:  "BEGIN UNIT OF WORK",
	model.StepTxCommit: "COMMIT",
	model.StepReturn:   "RESPONSE",
}

type flowRow struct {
	step    model.Step
	kind    string
	text    []string
	cond    []string
	exits   []string // error codes
	tables  []model.TableAccess
	x, w    float64
	y, h    float64 // node box
	rowY    float64
	rowH    float64
	cx, cy  float64
	isGuard bool
}

// ExitCodes returns the error codes a step can end the request with: the
// error exits the flow diagram draws for it.
func ExitCodes(s model.Step) []string { return exitCodes(s) }

// exitCodes returns the error exits drawn for a step.
func exitCodes(s model.Step) []string {
	switch s.Kind {
	case model.StepGuard:
		if s.Error != "" {
			return []string{s.Error}
		}
	case model.StepCall, model.StepDomain, model.StepHandler:
		return s.Errors
	}
	return nil
}

func errorStatus(m *model.Manifest, code string) string {
	if e, ok := m.ErrorByCode(code); ok {
		return strconv.Itoa(e.Status) + " "
	}
	return ""
}

// FlowSVG renders an endpoint's flow top to bottom: a straight spine of steps,
// error exits branching left and the tables each step touches on the right.
func FlowSVG(m *model.Manifest, ep *model.Endpoint, lang string) string {
	w := words(lang)
	title := fmt.Sprintf(w.t("Flow of %s"), ep.Method+" "+ep.Path)
	if len(ep.Flow) == 0 {
		return empty("st-flow", title, w.t("This endpoint has no recorded flow."))
	}
	rows := make([]*flowRow, 0, len(ep.Flow))
	exitW, hasTables := 0.0, false
	for _, st := range ep.Flow {
		st.Text = w.step(st.Text)
		r := &flowRow{step: st, isGuard: st.Kind == model.StepGuard}
		label := w.t(kindLabel[st.Kind])
		if st.Target != "" && st.Kind != model.StepReturn && st.Kind != model.StepGuard {
			label += " · " + st.Target
		}
		r.kind = label
		inner := flowSpineW - 2*float64(st.Depth)*flowIndent - 34
		if st.Kind == model.StepGuard {
			inner -= 14
		}
		chars, small := int(inner/charW), int(inner/smallW)
		r.text = wrap(st.Text, chars, 3)
		if st.Condition != "" && st.Kind != model.StepGuard {
			r.cond = wrap(w.when(st.Condition), small, 2)
		} else if cond := condText(st.Condition); st.Kind == model.StepGuard && cond != "" && !strings.Contains(st.Text, cond) {
			r.cond = wrap(w.t("if ")+cond, small, 2)
		}
		r.exits = exitCodes(st)
		r.tables = st.Tables
		for _, c := range r.exits {
			exitW = math.Max(exitW, width(errorStatus(m, c)+c, false)*0.9+24)
		}
		if len(r.tables) > 0 {
			hasTables = true
		}
		rows = append(rows, r)
	}
	if exitW > 0 {
		exitW = math.Max(exitW, 120)
	}
	start := fmt.Sprintf("%s %s", ep.Method, ep.Path)
	spineX := 16.0
	if exitW > 0 {
		spineX = 16 + exitW + flowLaneGap
	}
	centerX := spineX + flowSpineW/2
	tableX := spineX + flowSpineW + flowLaneGap

	// Vertical layout.
	y := 16.0
	startH := 30.0
	startW := math.Max(width(start, false)+32, 180)
	y += startH + flowRowGap
	for _, r := range rows {
		if r.step.Kind == model.StepReturn {
			r.h = 30
		} else {
			r.h = flowPad*2 + 13 + float64(len(r.text))*lineH + float64(len(r.cond))*14
		}
		exitsH := float64(len(r.exits))*(flowExitH+flowExitGap) - flowExitGap
		tablesH := float64(len(r.tables))*(flowTableH+flowTableGap) - flowTableGap
		r.rowH = math.Max(r.h, math.Max(exitsH, tablesH+8))
		r.rowY = y
		r.y = y + (r.rowH-r.h)/2
		r.cy = r.y + r.h/2
		inset := float64(r.step.Depth) * flowIndent
		r.x, r.w = spineX+inset, flowSpineW-2*inset
		r.cx = centerX
		y += r.rowH + flowRowGap
	}

	s := newSVG("st-flow", title)

	// Frames behind the nodes: use cases and units of work.
	for i, r := range rows {
		var end int
		var class, label string
		switch r.step.Kind {
		case model.StepUseCase:
			end = i
			for j := i + 1; j < len(rows) && rows[j].step.Depth > r.step.Depth; j++ {
				end = j
			}
			class, label = "st-frame-uc", w.t("use case")
		case model.StepTxBegin:
			end = i
			for j := i + 1; j < len(rows); j++ {
				if rows[j].step.Kind == model.StepTxCommit && rows[j].step.Depth == r.step.Depth {
					end = j
					break
				}
			}
			class, label = "st-frame-tx", w.t("transaction")
		default:
			continue
		}
		if end == i {
			continue
		}
		deepest := r.step.Depth
		for j := i + 1; j <= end; j++ {
			deepest = max(deepest, rows[j].step.Depth)
		}
		top := rows[i].rowY - 21
		bottom := rows[end].rowY + rows[end].rowH + 6 + 7*math.Max(0, float64(deepest-r.step.Depth-1))
		fx := r.x - 7
		s.rect(fx, top, r.w+14, bottom-top, 8, class)
		s.text(fx+r.w+14-8, top+13, "end", "st-frame-label", label)
	}

	// Start terminal.
	s.item("st-start", "", "step", "start")
	s.rect(centerX-startW/2, 16, startW, startH, startH/2, "st-terminal")
	s.text(centerX, 16+startH/2+4.5, "middle", "st-terminal-text", start)
	s.end()
	prevBottom := 16 + startH
	prevGuard := false

	for i, r := range rows {
		step := strconv.Itoa(i)
		// Spine connector. Below a check it is the "no" branch: the
		// condition did not hold and the request goes on.
		s.line(centerX, prevBottom, centerX, r.y-2, "st-edge", true)
		if prevGuard {
			branch(s, centerX, (prevBottom+r.y-2)/2, "no", w.t("no"))
		}
		prevBottom, prevGuard = r.y+r.h, r.isGuard

		layer := r.step.Layer
		if layer == "" {
			layer = model.LayerApplication
		}
		class := "st-step st-l-" + layer
		switch r.step.Kind {
		case model.StepGuard:
			class = "st-step st-guard"
		case model.StepTxBegin, model.StepTxCommit:
			class = "st-step st-tx"
		}
		tip := r.step.Text
		if r.step.Source != "" {
			tip += "\n" + r.step.Source
		}
		if r.step.Impl != "" {
			tip += "\n" + w.t("implemented by ") + r.step.Impl
		}
		s.item(class, tip, "step", step)
		switch {
		case r.step.Kind == model.StepReturn:
			w := math.Max(width(r.step.Text, false)+32, 160)
			s.rect(centerX-w/2, r.y, w, r.h, r.h/2, "st-terminal")
			s.text(centerX, r.y+r.h/2+4.5, "middle", "st-terminal-text", r.step.Text)
		case r.isGuard:
			k := 12.0
			s.polygon([]float64{r.x + k, r.y, r.x + r.w - k, r.y, r.x + r.w, r.cy, r.x + r.w - k, r.y + r.h, r.x + k, r.y + r.h, r.x, r.cy}, "st-node")
			r.drawText(s)
		default:
			s.rect(r.x, r.y, r.w, r.h, 6, "st-node")
			r.drawText(s)
		}
		s.end()

		// Error exits on the left.
		if n := len(r.exits); n > 0 {
			stackH := float64(n)*(flowExitH+flowExitGap) - flowExitGap
			top := r.cy - stackH/2
			right := spineX - flowLaneGap + 8
			mid := spineX - flowLaneGap/2
			for i, code := range r.exits {
				ey := top + float64(i)*(flowExitH+flowExitGap)
				ecy := ey + flowExitH/2
				label := errorStatus(m, code) + code
				ew := width(label, false)*0.9 + 20
				x := right - ew
				s.path(fmt.Sprintf("M%s %s H%s V%s H%s", f(r.x), f(r.cy), f(mid), f(ecy), f(right+2)), "st-edge-err", true)
				if r.isGuard && i == 0 {
					branch(s, (r.x+mid)/2, r.cy, "yes", w.t("yes"))
				}
				s.item("st-exit-g", exitTooltip(m, code, w), "step", step, "exit", code)
				s.rect(x, ey, ew, flowExitH, flowExitH/2, "st-exit")
				s.text(x+ew/2, ecy+4, "middle", "st-exit-text", label)
				s.end()
			}
		}

		// Tables on the right.
		if n := len(r.tables); n > 0 {
			stackH := float64(n)*(flowTableH+flowTableGap) - flowTableGap
			top := r.cy - stackH/2
			for i, t := range r.tables {
				ty := top + float64(i)*(flowTableH+flowTableGap)
				tcy := ty + flowTableH/2
				mid := r.x + r.w + flowLaneGap/2
				s.path(fmt.Sprintf("M%s %s H%s V%s H%s", f(r.x+r.w), f(r.cy), f(mid), f(tcy), f(tableX-2)), "st-edge-db", true)
				s.item("st-l-database", t.Table+": "+strings.Join(t.Operations, ", "), "step", step, "table", t.Table)
				s.cylinder(tableX, ty-2, flowTableW, flowTableH-4, "st-table")
				s.text(tableX+12, ty+14, "start", "st-strong", truncate(t.Table, 24))
				s.text(tableX+12, ty+27, "start", "st-small", truncate(strings.ToUpper(strings.Join(t.Operations, " · ")), 28))
				s.end()
			}
		}
	}
	if !hasTables {
		s.grow(spineX+flowSpineW, 0)
	}
	return s.String()
}

// branch labels an edge that leaves a check: a chip on the line that says
// which way the request goes, "yes" to the check's error, "no" onwards.
func branch(s *svg, cx, cy float64, way, label string) {
	label = strings.ToUpper(label)
	w := float64(len([]rune(label)))*6.5 + 10
	s.rect(cx-w/2, cy-7.5, w, 15, 7.5, "st-branch-bg st-branch-bg-"+way)
	s.text(cx, cy+3.6, "middle", "st-branch st-branch-"+way, label)
}

func exitTooltip(m *model.Manifest, code string, w words) string {
	if e, ok := m.ErrorByCode(code); ok {
		return fmt.Sprintf("%s (%d %s): %s", code, e.Status, w.status(e.Status), e.Message)
	}
	return code
}

func (r *flowRow) drawText(s *svg) {
	x := r.x + 14
	if r.isGuard {
		x += 6
	}
	y := r.y + flowPad + 9
	s.text(x, y, "start", "st-kind", truncate(r.kind, int((r.w-28)/smallW)))
	y += 4
	for _, l := range r.text {
		y += lineH
		s.text(x, y, "start", "", l)
	}
	for _, l := range r.cond {
		y += 14
		s.text(x, y, "start", "st-cond", l)
	}
}

// FlowMermaid renders an endpoint's flow as a Mermaid flowchart.
func FlowMermaid(m *model.Manifest, ep *model.Endpoint, lang string) string {
	w := words(lang)
	var b strings.Builder
	b.WriteString("flowchart TB\n")
	fmt.Fprintf(&b, "  start([%s])\n", mq(ep.Method+" "+ep.Path))
	prev, prevGuard := "start", false
	var links []string
	errDefs := map[string]bool{}
	tableDefs := map[string]bool{}
	for i, st := range ep.Flow {
		st.Text = w.step(st.Text)
		id := fmt.Sprintf("s%d", i+1)
		label := w.t(kindLabel[st.Kind])
		if st.Target != "" && st.Kind != model.StepReturn && st.Kind != model.StepGuard {
			label += " · " + st.Target
		}
		text := label + "<br/>" + st.Text
		if st.Condition != "" && st.Kind != model.StepGuard {
			text += "<br/><i>" + w.when(st.Condition) + "</i>"
		}
		switch st.Kind {
		case model.StepReturn:
			fmt.Fprintf(&b, "  %s([%s])\n", id, mq(st.Text))
		case model.StepGuard:
			fmt.Fprintf(&b, "  %s{{%s}}\n", id, mq(text))
		default:
			fmt.Fprintf(&b, "  %s[%s]\n", id, mq(text))
		}
		fmt.Fprintf(&b, "  class %s %s\n", id, mermaidClass(st))
		if prevGuard {
			links = append(links, fmt.Sprintf("  %s -- %s --> %s\n", prev, w.t("no"), id))
		} else {
			links = append(links, fmt.Sprintf("  %s --> %s\n", prev, id))
		}
		prev, prevGuard = id, st.Kind == model.StepGuard
		for _, code := range exitCodes(st) {
			eid := "e_" + safeID(code)
			if !errDefs[eid] {
				errDefs[eid] = true
				fmt.Fprintf(&b, "  %s([%s])\n  class %s error\n", eid, mq(errorStatus(m, code)+code), eid)
			}
			label := w.t("error")
			if st.Kind == model.StepGuard {
				label = w.t("yes")
			}
			links = append(links, fmt.Sprintf("  %s -. %s .-> %s\n", id, label, eid))
		}
		for _, t := range st.Tables {
			tid := "t_" + safeID(t.Table)
			if !tableDefs[tid] {
				tableDefs[tid] = true
				fmt.Fprintf(&b, "  %s[(%s)]\n  class %s table\n", tid, mq(t.Table), tid)
			}
			links = append(links, fmt.Sprintf("  %s -. %s .-> %s\n", id, mq(strings.Join(t.Operations, ", ")), tid))
		}
	}
	for _, l := range links {
		b.WriteString(l)
	}
	b.WriteString(mermaidClassDefs)
	return b.String()
}

const mermaidClassDefs = `  classDef inbound fill:#ffedd5,stroke:#c2410c,color:#18181b
  classDef application fill:#ccfbf1,stroke:#0f766e,color:#18181b
  classDef domain fill:#e0e7ff,stroke:#4f46e5,color:#18181b
  classDef outbound fill:#fce7f3,stroke:#be185d,color:#18181b
  classDef guard fill:#fee2e2,stroke:#dc2626,color:#18181b
  classDef tx fill:#ffffff,stroke:#18181b,stroke-dasharray:4 3,color:#18181b
  classDef error fill:#fee2e2,stroke:#dc2626,color:#b91c1c
  classDef table fill:#f1f5f9,stroke:#475569,color:#18181b
`

func mermaidClass(st model.Step) string {
	switch st.Kind {
	case model.StepGuard:
		return "guard"
	case model.StepTxBegin, model.StepTxCommit:
		return "tx"
	}
	if st.Layer == "" {
		return "application"
	}
	return st.Layer
}

// mq quotes a Mermaid label.
func mq(s string) string {
	s = strings.NewReplacer(`"`, "#quot;", "<br/>", "\x00", "<i>", "\x01", "</i>", "\x02").Replace(s)
	s = strings.NewReplacer("<", "#lt;", ">", "#gt;").Replace(s)
	s = strings.NewReplacer("\x00", "<br/>", "\x01", "<i>", "\x02", "</i>").Replace(s)
	return `"` + s + `"`
}

func safeID(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}
