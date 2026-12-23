package diagram

import (
	"fmt"
	"math"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/model"
)

type seqMsg struct {
	from, to int
	label    string
	class    string // st-edge, st-edge-err, st-edge-return, st-edge-db
	note     string
}

type seqActor struct {
	name  string
	layer string
}

// participant names a component from an implementation string such as
// "*store.BookStore.Save" (-> "BookStore").
func participant(impl, target string) string {
	s := impl
	if s == "" {
		s = target
	}
	if i := strings.Index(s, ","); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimPrefix(strings.TrimSpace(s), "*")
	parts := strings.Split(s, ".")
	switch len(parts) {
	case 0:
		return s
	case 1:
		return parts[0]
	default:
		return parts[len(parts)-2]
	}
}

func method(target string) string {
	if i := strings.LastIndex(target, "."); i >= 0 {
		return target[i+1:]
	}
	return target
}

// sequence turns a flow into actors and messages.
func sequence(m *model.Manifest, ep *model.Endpoint, w words) ([]seqActor, []seqMsg, [][2]int) {
	actors := []seqActor{{w.t("Client"), ""}}
	index := map[string]int{}
	actor := func(name, layer string) int {
		if i, ok := index[name]; ok {
			return i
		}
		index[name] = len(actors)
		actors = append(actors, seqActor{name, layer})
		return len(actors) - 1
	}
	handler := actor(participant("", ep.Handler), model.LayerInbound)
	var msgs []seqMsg
	msgs = append(msgs, seqMsg{from: 0, to: handler, label: ep.Method + " " + ep.Path, class: "st-edge"})

	type frame struct {
		depth int
		who   int
	}
	stack := []frame{{-1, handler}}
	var txs [][2]int
	var txStart []int
	db := -1
	for _, st := range ep.Flow {
		for len(stack) > 1 && stack[len(stack)-1].depth >= st.Depth {
			stack = stack[:len(stack)-1]
		}
		caller := stack[len(stack)-1].who
		switch st.Kind {
		case model.StepUseCase:
			to := actor(participant(st.Impl, st.Target), model.LayerApplication)
			msgs = append(msgs, seqMsg{from: caller, to: to, label: method(st.Target) + "()", class: "st-edge"})
			stack = append(stack, frame{st.Depth, to})
		case model.StepCall:
			to := actor(participant(st.Impl, st.Target), model.LayerOutbound)
			msgs = append(msgs, seqMsg{from: caller, to: to, label: method(st.Target) + "()", class: "st-edge"})
			for _, t := range st.Tables {
				if db < 0 {
					db = -2 // assigned after the loop so the database is the last column
				}
				msgs = append(msgs, seqMsg{from: to, to: -1, label: strings.ToUpper(strings.Join(t.Operations, ", ")) + " " + t.Table, class: "st-edge-db"})
			}
		case model.StepDomain:
			name := participant("", st.Target)
			if !strings.Contains(st.Target, ".") || strings.ToLower(name[:1]) == name[:1] {
				name = w.t("domain")
			}
			to := actor(name, model.LayerDomain)
			msgs = append(msgs, seqMsg{from: caller, to: to, label: method(st.Target) + "()", class: "st-edge"})
		case model.StepTxBegin:
			to := actor(participant(st.Impl, st.Target), model.LayerOutbound)
			txStart = append(txStart, len(msgs))
			msgs = append(msgs, seqMsg{from: caller, to: to, label: w.t("begin"), class: "st-edge"})
		case model.StepTxCommit:
			to := actor(participant(st.Impl, st.Target), model.LayerOutbound)
			msgs = append(msgs, seqMsg{from: caller, to: to, label: w.t("commit"), class: "st-edge"})
			if n := len(txStart); n > 0 {
				txs = append(txs, [2]int{txStart[n-1], len(msgs) - 1})
				txStart = txStart[:n-1]
			}
		case model.StepGuard:
			label := errorStatus(m, st.Error) + st.Error
			msgs = append(msgs, seqMsg{from: caller, to: 0, label: label, class: "st-edge-err", note: condText(st.Condition)})
		case model.StepReturn:
			msgs = append(msgs, seqMsg{from: handler, to: 0, label: fmt.Sprintf("%d %s", ep.Status, w.status(ep.Status)), class: "st-edge-return"})
		}
	}
	if db == -2 {
		db = len(actors)
		actors = append(actors, seqActor{w.t("Database"), "database"})
		for i := range msgs {
			if msgs[i].to == -1 {
				msgs[i].to = db
			}
		}
	}
	return actors, msgs, txs
}

// SequenceSVG renders an endpoint's flow as a sequence diagram.
func SequenceSVG(m *model.Manifest, ep *model.Endpoint, lang string) string {
	w := words(lang)
	title := fmt.Sprintf(w.t("Sequence of %s"), ep.Method+" "+ep.Path)
	actors, msgs, txs := sequence(m, ep, w)
	const top, actorH, rowH = 16.0, 34.0, 38.0
	// Column widths fit the widest label between neighbours.
	colW := make([]float64, len(actors))
	for i, a := range actors {
		colW[i] = math.Max(width(a.name, false)+36, 120)
	}
	gap := make([]float64, len(actors))
	for _, msg := range msgs {
		lo, hi := msg.from, msg.to
		if lo > hi {
			lo, hi = hi, lo
		}
		if lo == hi || lo < 0 {
			continue
		}
		need := width(msg.label, true) + 40
		if hi-lo == 1 {
			gap[lo] = math.Max(gap[lo], need)
		}
	}
	xs := make([]float64, len(actors))
	x := 16.0
	for i := range actors {
		xs[i] = x + colW[i]/2
		if i+1 < len(actors) {
			step := math.Max(colW[i]/2+colW[i+1]/2+30, gap[i])
			x = xs[i] + step - colW[i+1]/2
		}
	}
	bottom := top + actorH + 24 + float64(len(msgs))*rowH + 8

	s := newSVG("st-sequence", title)
	// Transaction boxes behind everything.
	for _, t := range txs {
		y1 := top + actorH + 24 + float64(t[0])*rowH - 22
		y2 := top + actorH + 24 + float64(t[1])*rowH + 10
		s.rect(10, y1, xs[len(xs)-1]+colW[len(colW)-1]/2-4, y2-y1, 6, "st-frame-tx")
		s.text(18, y1+12, "start", "st-frame-label", w.t("transaction"))
	}
	for i, a := range actors {
		s.line(xs[i], top+actorH, xs[i], bottom, "st-lifeline", false)
		class := "st-step"
		if a.layer != "" {
			class += " st-l-" + a.layer
		}
		for _, y := range []float64{top, bottom} {
			s.group(class, a.name)
			if a.layer == "" {
				s.rect(xs[i]-colW[i]/2, y, colW[i], actorH, actorH/2, "st-actor")
			} else {
				s.rect(xs[i]-colW[i]/2, y, colW[i], actorH, 6, "st-node")
			}
			s.text(xs[i], y+actorH/2+4.5, "middle", "st-strong", a.name)
			s.end()
		}
	}
	for i, msg := range msgs {
		y := top + actorH + 24 + float64(i)*rowH
		x1, x2 := xs[msg.from], xs[msg.to]
		cls := "st-small"
		if msg.class == "st-edge-err" {
			cls = "st-exit-text"
		}
		if msg.from == msg.to {
			s.path(fmt.Sprintf("M%s %s h32 v16 h-29", f(x1), f(y-8)), msg.class, true)
			s.text(x1+40, y+3, "start", cls, msg.label)
			continue
		}
		dir := 1.0
		if x2 < x1 {
			dir = -1
		}
		s.line(x1, y, x2-dir*3, y, msg.class, true)
		mid := (x1 + x2) / 2
		s.text(mid, y-6, "middle", cls, msg.label)
		if msg.note != "" {
			s.text(mid, y+12, "middle", "st-cond", w.t("if ")+truncate(msg.note, 48))
		}
	}
	s.grow(0, bottom+actorH)
	return s.String()
}

// SequenceMermaid renders an endpoint's flow as a Mermaid sequence diagram.
func SequenceMermaid(m *model.Manifest, ep *model.Endpoint, lang string) string {
	w := words(lang)
	actors, msgs, txs := sequence(m, ep, w)
	var b strings.Builder
	b.WriteString("sequenceDiagram\n")
	for i, a := range actors {
		kind := "participant"
		if i == 0 {
			kind = "actor"
		}
		fmt.Fprintf(&b, "  %s A%d as %s\n", kind, i, a.name)
	}
	opens, closes := map[int]bool{}, map[int]int{}
	for _, t := range txs {
		opens[t[0]] = true
		closes[t[1]]++
	}
	for i, msg := range msgs {
		if opens[i] {
			b.WriteString("  rect rgba(120,120,120,0.08)\n  Note over A1: " + w.t("transaction") + "\n")
		}
		arrow := "->>"
		switch msg.class {
		case "st-edge-err", "st-edge-return":
			arrow = "-->>"
		}
		label := strings.NewReplacer(";", ",", "#", "").Replace(msg.label)
		if msg.note != "" {
			label += " (" + w.t("if ") + strings.NewReplacer(";", ",", "#", "").Replace(msg.note) + ")"
		}
		fmt.Fprintf(&b, "  A%d%sA%d: %s\n", msg.from, arrow, msg.to, label)
		for j := 0; j < closes[i]; j++ {
			b.WriteString("  end\n")
		}
	}
	return b.String()
}
