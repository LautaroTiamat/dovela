package analyzer_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

const deskTypes = `
// Order is a message.
type Order struct {
	// ID of the note.
	ID int64 ` + "`json:\"id\" validate:\"min=1\"`" + `
}
`

// conversing adds a handler whose first result is out, with result as value.
func conversing(t *testing.T, directives, out, result, more string) testmod.Files {
	f := testmod.Base()
	f.Replace(t, restFile, "import (\n\t\"context\"\n", "import (\n\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela/live\"\n")
	f[restFile] += deskTypes + more + "\nvar _ live.Kind\n\n// Desk talks about the notes.\n//\n" + directives +
		"func (h *NoteHandler) Desk(ctx context.Context) (" + out + ", error) {\n\treturn " + result + ", nil\n}\n"
	return f
}

// A handler that returns a live.Socket is a WebSocket, and its flow shows what
// it does with each message.
func TestSockets(t *testing.T) {
	t.Parallel()
	const receive = `func(ctx context.Context, o Order) error { _, err := h.notes.Note(ctx, o.ID); return err }`
	for name, c := range map[string]struct{ value, more string }{
		"literal": {"live.Socket[Order, Note]{Receive: " + receive + "}", ""},
		"method": {"live.Socket[Order, Note]{Receive: h.order}", `
func (h *NoteHandler) order(ctx context.Context, o Order) error {
	_, err := h.notes.Note(ctx, o.ID)
	return err
}
`},
		"binary": {"live.Socket[Order, Note]{Receive: h.order, ReceiveBinary: func(ctx context.Context, b []byte) error { _, err := h.notes.Note(ctx, int64(len(b))); return err }}", `
func (h *NoteHandler) order(context.Context, Order) error { return nil }
`},
	} {
		res := run(t, conversing(t, "//dovela:route GET /desk\n", "live.Socket[Order, Note]", c.value, c.more))
		for _, d := range res.Diagnostics {
			t.Errorf("%s: unexpected diagnostic: %s", name, d)
		}
		ep := endpoint(res.Manifest, "notes.desk")
		if ep == nil || !ep.Stream || ep.Status != 101 || ep.Output == nil || ep.Output.Name != "Note" || ep.Message == nil || ep.Message.Name != "Order" {
			t.Fatalf("%s: %+v", name, ep)
		}
		if !slices.ContainsFunc(res.Manifest.Schemas, func(s model.Schema) bool { return s.Name == "Order" && len(s.Properties) == 1 }) {
			t.Errorf("%s: no schema of the messages", name)
		}
		codes := map[int]string{400: "body_required invalid_input invalid_json", 403: "cors_origin_not_allowed", 404: "note_not_found", 426: "upgrade_required"}
		for _, r := range ep.Responses {
			if want := codes[r.Status]; want != "" && strings.Join(r.Codes, " ") != want {
				t.Errorf("%s: %d %v", name, r.Status, r.Codes)
			}
			delete(codes, r.Status)
		}
		if len(codes) > 0 {
			t.Errorf("%s: missing responses %v", name, codes)
		}
		found := false
		for _, s := range ep.Flow {
			found = found || s.Kind == model.StepUseCase && s.Target == "Notes.Note" && s.Condition == "for each message"
		}
		if last := ep.Flow[len(ep.Flow)-1]; !found || !strings.HasPrefix(last.Text, "Receive messages") {
			t.Errorf("%s: %+v", name, ep.Flow)
		}
		if ep.UseCases == nil || !slices.Contains(ep.Errors, "note_not_found") {
			t.Errorf("%s: %v %v", name, ep.UseCases, ep.Errors)
		}
	}
	for _, e := range run(t, testmod.Base()).Manifest.Errors {
		if e.Code == "upgrade_required" {
			t.Error("upgrade_required in an application without WebSockets")
		}
	}
}

func TestInvalidSockets(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ directives, in, out, more, rule, text string }{
		"method":     {"//dovela:route POST /desk\n", "Order", "Note", "", "DOV101", "a WebSocket is a GET"},
		"status":     {"//dovela:route GET /desk\n//dovela:status 200\n", "Order", "Note", "", "DOV101", "always answers 101"},
		"basic":      {"//dovela:route GET /desk\n", "string", "Note", "", "DOV101", "exported struct type"},
		"unexported": {"//dovela:route GET /desk\n", "order", "Note", "\ntype order struct{ ID int }\n", "DOV101", "exported struct type"},
		"pointer":    {"//dovela:route GET /desk\n", "*Order", "Note", "", "DOV101", "exported struct type"},
		"message":    {"//dovela:route GET /desk\n", "Bad", "Note", "\n// Bad is a message.\ntype Bad struct {\n\tC chan int\n}\n", "DOV106", "cannot be decoded"},
		"rule":       {"//dovela:route GET /desk\n", "Bad", "Note", "\n// Bad is a message.\ntype Bad struct {\n\tN int `validate:\"email\"`\n}\n", "DOV107", "Bad.N"},
		"new rule":   {"//dovela:route GET /desk\n", "Bad", "Note", "\n// Bad is a message.\ntype Bad struct {\n\tL []int `validate:\"each,uuid\"`\n}\n", "DOV107", "Bad.L: rule uuid applies to strings"},
		"data":       {"//dovela:route GET /desk\n", "Order", "chan int", "", "DOV111", "not JSON-encodable"},
		"secret":     {"//dovela:route GET /desk\n", "Order", "Login", "\n// Login is an event.\ntype Login struct {\n\t// Password of the user.\n\tPassword string `json:\"password\"`\n}\n", "DOV702", "password"},
	} {
		typ := "live.Socket[" + c.in + ", " + c.out + "]"
		res := run(t, conversing(t, c.directives, typ, typ+"{}", c.more))
		if !slices.ContainsFunc(res.Diagnostics, func(d analyzer.Diagnostic) bool {
			return d.Rule == c.rule && strings.Contains(strings.ToLower(d.Message), strings.ToLower(c.text))
		}) {
			t.Errorf("%s: %v", name, res.Diagnostics)
		}
	}
}
