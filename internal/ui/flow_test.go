package ui

import (
	"net/url"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/internal/model"
)

// The console gets the endpoint's flow to lay a run over it: a guard keeps
// its own check apart from the condition of the block it sits in, and every
// exit carries the status it answers with.
func TestConsoleFlow(t *testing.T) {
	d := &docs{m: &model.Manifest{Errors: []model.ErrorDef{{Code: "inactive", Status: 422, Message: "The category is inactive"}}}}
	ep := &model.Endpoint{Flow: []model.Step{
		{Kind: model.StepHandler, Text: "Bind and validate the input", Target: "H.Create", Layer: model.LayerInbound, Errors: []string{"invalid_input"}},
		{Kind: model.StepCall, Text: "Load the new category.", Target: "Repo.Get", Condition: "When it changes", Depth: 1},
		{Kind: model.StepGuard, Text: "Check: !cat.Active()", Condition: "When it changes and !cat.Active()", Error: "inactive", Depth: 1},
		{Kind: model.StepGuard, Text: "Check: exists", Condition: "exists", Error: "duplicate", Depth: 1},
		{Kind: model.StepReturn, Text: "Respond 201 Created", Layer: model.LayerInbound},
	}}
	got := d.consoleFlow(ep, lang.Spanish)
	if len(got) != 5 {
		t.Fatalf("got %d steps, want 5", len(got))
	}
	if got[0].Text != "Vincula y valida la entrada" || len(got[0].Exits) != 1 || got[0].Exits[0].Status != 0 {
		t.Errorf("handler = %+v", got[0])
	}
	if got[1].When != "When it changes" || got[1].Check != "" {
		t.Errorf("conditional call = %+v", got[1])
	}
	if g := got[2]; g.Check != "!cat.Active()" || g.When != "When it changes" ||
		len(g.Exits) != 1 || g.Exits[0] != (consoleExit{Code: "inactive", Status: 422, Message: "The category is inactive"}) {
		t.Errorf("nested guard = %+v", g)
	}
	if g := got[3]; g.Check != "exists" || g.When != "" || g.Exits[0].Code != "duplicate" {
		t.Errorf("guard = %+v", g)
	}
	if !strings.HasPrefix(got[4].Text, "Responde 201") {
		t.Errorf("return = %+v", got[4])
	}
}

// Built-in errors read as the API writes them, in the console's flow and in
// the tooltips of the diagrams; the manifest itself does not change.
func TestBuiltinMessagesFollowAPILanguage(t *testing.T) {
	const english = "The API key is missing or invalid."
	m := &model.Manifest{Errors: []model.ErrorDef{{Code: "invalid_api_key", Status: 401, Message: english, Builtin: true}}}
	d := &docs{m: m, cfg: Config{APILanguage: lang.Spanish}}
	ep := &model.Endpoint{Method: "GET", Path: "/x", Flow: []model.Step{
		{Kind: model.StepHandler, Text: "Bind and validate the input", Target: "H.List", Layer: model.LayerInbound, Errors: []string{"invalid_api_key"}},
	}}
	want := lang.Builtin(lang.Spanish, "invalid_api_key", english)
	if want == english {
		t.Fatal("the message has no translation: the test proves nothing")
	}
	if got := d.consoleFlow(ep, lang.English)[0].Exits[0].Message; got != want {
		t.Errorf("console: %q, want %q", got, want)
	}
	if svg := newDiagramCache(d.diagramModel()).flow(ep, lang.English); !strings.Contains(svg, want) {
		t.Errorf("the diagram does not say %q", want)
	}
	if m.Errors[0].Message != english {
		t.Error("the manifest changed")
	}
}

// Defaults and examples are shown as a request carries them.
func TestValueText(t *testing.T) {
	for want, v := range map[string]any{
		"1000000": 1e6, "0.25": 0.25, "-3": -3.0, "new": "new", "new, paid": []any{"new", "paid"}, "true": true, `{"a":1}`: map[string]any{"a": 1.0},
	} {
		if got := valueText(v); got != want {
			t.Errorf("valueText(%v) = %q, want %q", v, got, want)
		}
	}
}

// Changing the language or the theme keeps the dead letters being read.
func TestPreferenceLinksKeepDeadLetters(t *testing.T) {
	at := func(s string) string {
		u, err := url.Parse(s)
		if err != nil {
			t.Fatal(err)
		}
		return (&page{Prefix: "/_dovela", url: u}).LangURL("es")
	}
	if got := at("/dead-letters?topic=sales&after=1-24&done=requeued&s=x"); got != "/_dovela/dead-letters?after=1-24&lang=es&topic=sales" {
		t.Errorf("dead letters: %s", got)
	}
	if got := at("/tasks?task=purge&done=run&s=x"); got != "/_dovela/tasks?lang=es&task=purge" {
		t.Errorf("tasks: %s", got)
	}
	if got := at("/errors?topic=sales"); got != "/_dovela/errors?lang=es" {
		t.Errorf("another page: %s", got)
	}
}
