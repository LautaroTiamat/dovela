package analyzer_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// The inputs of the handlers of these tests: a JSON body, a file, and none.
const (
	jsonBody   = "\t// Body is the note.\n\tBody Note `body:\"\"`"
	uploadBody = "\t// File is the file to import.\n\tFile dovela.Upload `body:\"\"`"
	noBody     = "\t// Name filters.\n\tName string `query:\"name\"`"
	accepts    = "//dovela:accepts text/csv\n"
	public     = "//dovela:security none\n"
)

// postedStream is the test application with a POST event stream that reads a
// body, with the directives given.
func postedStream(t *testing.T, directives string) testmod.Files {
	f := watching(t, "//dovela:route POST /watch\n"+directives, "live.Events[Note]")
	f.Replace(t, restFile, "Watch(ctx context.Context) (", "Watch(ctx context.Context, in WatchInput) (")
	f[restFile] += "\n// WatchInput is the input of Watch.\ntype WatchInput struct {\n" + jsonBody + "\n}\n"
	return f
}

// //dovela:timeout and //dovela:maxbody travel in the manifest as the limits
// of their endpoint, and an endpoint without them has none.
func TestLimitDirectives(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		directives string
		fields     string
		want       model.Limits
	}{
		{"seconds", "//dovela:timeout 2s\n", noBody, model.Limits{TimeoutMS: 2000}},
		{"mixed units", "//dovela:timeout 1m30s\n", noBody, model.Limits{TimeoutMS: 90_000}},
		{"milliseconds", "//dovela:timeout 1ms\n", noBody, model.Limits{TimeoutMS: 1}},
		{"an hour", "//dovela:timeout 1h\n", noBody, model.Limits{TimeoutMS: 3_600_000}},
		{"read", "//dovela:timeout 5m read=5m\n", jsonBody, model.Limits{TimeoutMS: 300_000, ReadTimeoutMS: 300_000}},
		{"write", "//dovela:timeout 2m write=3m\n", noBody, model.Limits{TimeoutMS: 120_000, WriteTimeoutMS: 180_000}},
		{"read then write", "//dovela:timeout 2m read=1m write=3m\n", jsonBody, model.Limits{TimeoutMS: 120_000, ReadTimeoutMS: 60_000, WriteTimeoutMS: 180_000}},
		{"write then read", "//dovela:timeout 2m   write=3m  read=1m\n", jsonBody, model.Limits{TimeoutMS: 120_000, ReadTimeoutMS: 60_000, WriteTimeoutMS: 180_000}},
		{"read of an upload", accepts + "//dovela:timeout 10m read=10m\n", uploadBody, model.Limits{TimeoutMS: 600_000, ReadTimeoutMS: 600_000}},
		{"one byte", "//dovela:maxbody 1\n", jsonBody, model.Limits{MaxBodyBytes: 1}},
		{"bytes", "//dovela:maxbody 65536\n", jsonBody, model.Limits{MaxBodyBytes: 65536}},
		{"KiB", "//dovela:maxbody 1KiB\n", jsonBody, model.Limits{MaxBodyBytes: 1 << 10}},
		{"largest JSON", "//dovela:maxbody 32MiB\n", jsonBody, model.Limits{MaxBodyBytes: 32 << 20}},
		{"upload", accepts + "//dovela:maxbody 200MiB\n", uploadBody, model.Limits{MaxBodyBytes: 200 << 20}},
		{"largest upload", accepts + "//dovela:maxbody 1GiB\n", uploadBody, model.Limits{MaxBodyBytes: 1 << 30}},
		{"both", accepts + "//dovela:maxbody 200MiB\n//dovela:timeout 10m read=10m\n", uploadBody, model.Limits{TimeoutMS: 600_000, ReadTimeoutMS: 600_000, MaxBodyBytes: 200 << 20}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := run(t, withRest("", importHandler(c.directives, c.fields)))
			onlyRules(t, res)
			ep := endpoint(res.Manifest, "notes.import")
			if ep == nil {
				t.Fatal("no endpoint notes.import")
			}
			if ep.Limits == nil || !sameLimits(*ep.Limits, c.want) {
				t.Errorf("limits %+v, want %+v", ep.Limits, c.want)
			}
			for _, other := range res.Manifest.Endpoints {
				if other.ID != "notes.import" && other.Limits != nil {
					t.Errorf("%s has limits it did not declare: %+v", other.ID, other.Limits)
				}
			}
		})
	}
}

func sameLimits(a, b model.Limits) bool {
	return a.TimeoutMS == b.TimeoutMS && a.ReadTimeoutMS == b.ReadTimeoutMS && a.WriteTimeoutMS == b.WriteTimeoutMS &&
		a.MaxBodyBytes == b.MaxBodyBytes && len(a.RateLimits) == 0 && len(b.RateLimits) == 0
}

// The body limit is also accepted on a POST event stream that reads a body,
// where it bounds the request body.
func TestBodyLimitOnPostedStream(t *testing.T) {
	t.Parallel()
	res := run(t, postedStream(t, "//dovela:maxbody 4KiB\n"))
	onlyRules(t, res)
	if ep := endpoint(res.Manifest, "notes.watch"); ep == nil || ep.Limits == nil || ep.Limits.MaxBodyBytes != 4096 {
		t.Errorf("the stream: %+v", ep)
	}
}

// DOV118 reports every directive that cannot work, in its own words, and
// such a directive sets nothing.
func TestLimitRules(t *testing.T) {
	t.Parallel()
	json := func(directives string) testmod.Files { return withRest("", importHandler(directives, jsonBody)) }
	upload := func(directives string) testmod.Files {
		return withRest("", importHandler(accepts+directives, uploadBody))
	}
	bare := func(directives string) testmod.Files { return withRest("", importHandler(directives, noBody)) }
	desk := func(directives string) testmod.Files {
		return conversing(t, "//dovela:route GET /desk\n"+directives, "live.Socket[Order, Note]",
			"live.Socket[Order, Note]{Receive: func(ctx context.Context, o Order) error { _, err := h.notes.Note(ctx, o.ID); return err }}", "")
	}
	for _, c := range []struct {
		name  string
		files testmod.Files
		want  string // the whole message
	}{
		{"timeout: not a duration", json("//dovela:timeout soon\n"), `invalid //dovela:timeout "soon"`},
		{"timeout: empty", json("//dovela:timeout\n"), `invalid //dovela:timeout ""`},
		{"timeout: no unit", json("//dovela:timeout 30\n"), `invalid //dovela:timeout "30"`},
		{"timeout: unknown option", json("//dovela:timeout 2m idle=1m\n"), `invalid //dovela:timeout "2m idle=1m"`},
		{"timeout: option twice", json("//dovela:timeout 2m read=1m read=1m\n"), `invalid //dovela:timeout "2m read=1m read=1m"`},
		{"timeout: no duration", json("//dovela:timeout read=1m\n"), `invalid //dovela:timeout "read=1m"`},
		{"timeout: two durations", json("//dovela:timeout 2m 3m\n"), `invalid //dovela:timeout "2m 3m"`},
		{"timeout: option without a value", json("//dovela:timeout 2m read=\n"), `invalid //dovela:timeout "2m read="`},
		{"timeout: zero", json("//dovela:timeout 0s\n"), "//dovela:timeout: 0s is out of range"},
		{"timeout: negative", json("//dovela:timeout -5s\n"), "//dovela:timeout: -5s is out of range"},
		{"timeout: over an hour", json("//dovela:timeout 61m\n"), "//dovela:timeout: 61m is out of range"},
		{"timeout: not whole milliseconds", json("//dovela:timeout 1500us\n"), "//dovela:timeout: 1500us is out of range"},
		{"timeout: read out of range", json("//dovela:timeout 2m read=0s\n"), "//dovela:timeout: 0s is out of range"},
		{"timeout: write out of range", json("//dovela:timeout 2m write=2h\n"), "//dovela:timeout: 2h is out of range"},
		{"timeout: read over it", json("//dovela:timeout 1m read=2m\n"), "read=2m is longer than the timeout of the endpoint (1m)"},
		{"timeout: write equal", json("//dovela:timeout 2m write=2m\n"), "write=2m must be longer than the timeout of the endpoint (2m)"},
		{"timeout: write under it", json("//dovela:timeout 1m30s write=1m\n"), "write=1m must be longer than the timeout of the endpoint (1m30s)"},
		{"timeout: read without a body", bare("//dovela:timeout 2m read=1m\n"), "NoteHandler.Import: read= on an endpoint that reads no body"},
		{"timeout: stream", watching(t, "//dovela:route GET /watch\n//dovela:timeout 2m\n", "live.Events[Note]"), "NoteHandler.Watch: //dovela:timeout on an event stream or a WebSocket"},
		{"timeout: posted stream", postedStream(t, "//dovela:timeout 2m read=1m\n"), "NoteHandler.Watch: //dovela:timeout on an event stream or a WebSocket"},
		{"timeout: WebSocket", desk("//dovela:timeout 2m\n"), "NoteHandler.Desk: //dovela:timeout on an event stream or a WebSocket"},
		{"timeout: twice", json("//dovela:timeout 2m\n//dovela:timeout 3m\n"), "NoteHandler.Import declares //dovela:timeout twice"},

		{"maxbody: decimal unit", json("//dovela:maxbody 10MB\n"), `invalid //dovela:maxbody "10MB"`},
		{"maxbody: zero", json("//dovela:maxbody 0\n"), `invalid //dovela:maxbody "0"`},
		{"maxbody: zero with a unit", json("//dovela:maxbody 0MiB\n"), `invalid //dovela:maxbody "0MiB"`},
		{"maxbody: decimals", json("//dovela:maxbody 1.5MiB\n"), `invalid //dovela:maxbody "1.5MiB"`},
		{"maxbody: text after the unit", json("//dovela:maxbody 1GiB1\n"), `invalid //dovela:maxbody "1GiB1"`},
		{"maxbody: a space", json("//dovela:maxbody 10 MiB\n"), `invalid //dovela:maxbody "10 MiB"`},
		{"maxbody: lower case", json("//dovela:maxbody 10mib\n"), `invalid //dovela:maxbody "10mib"`},
		{"maxbody: negative", json("//dovela:maxbody -1\n"), `invalid //dovela:maxbody "-1"`},
		{"maxbody: empty", json("//dovela:maxbody\n"), `invalid //dovela:maxbody ""`},
		{"maxbody: too many digits", json("//dovela:maxbody 99999999999999999999\n"), `invalid //dovela:maxbody "99999999999999999999"`},
		{"maxbody: JSON over its bound", json("//dovela:maxbody 33MiB\n"), "//dovela:maxbody 33MiB is more than a JSON body may take (32MiB)"},
		{"maxbody: JSON at 2GiB", json("//dovela:maxbody 2GiB\n"), "//dovela:maxbody 2GiB is more than a JSON body may take (32MiB)"},
		{"maxbody: upload over its bound", upload("//dovela:maxbody 2GiB\n"), "//dovela:maxbody 2GiB is more than a dovela.Upload may take (1GiB)"},
		{"maxbody: one byte over", upload("//dovela:maxbody 1073741825\n"), "//dovela:maxbody 1073741825 is more than a dovela.Upload may take (1GiB)"},
		{"maxbody: no body", bare("//dovela:maxbody 1MiB\n"), "NoteHandler.Import: //dovela:maxbody on an endpoint that reads no body"},
		{"maxbody: stream without a body", watching(t, "//dovela:route GET /watch\n//dovela:maxbody 1MiB\n", "live.Events[Note]"), "NoteHandler.Watch: //dovela:maxbody on an endpoint that reads no body"},
		{"maxbody: WebSocket", desk("//dovela:maxbody 1MiB\n"), "NoteHandler.Desk: //dovela:maxbody on an endpoint that reads no body"},
		{"maxbody: twice", json("//dovela:maxbody 1MiB\n//dovela:maxbody 2MiB\n"), "NoteHandler.Import declares //dovela:maxbody twice"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := run(t, c.files)
			if got := diagnostics(res, "DOV118"); !slices.Contains(got, "error: "+c.want) {
				t.Errorf("want the DOV118 error %q, got %q (all: %v)", c.want, got, res.Diagnostics)
			}
			for _, ep := range res.Manifest.Endpoints {
				if ep.Limits != nil {
					t.Errorf("%s has limits after an error: %+v", ep.ID, ep.Limits)
				}
			}
		})
	}
}

// One wrong directive does not take the other with it.
func TestLimitRuleKeepsTheOtherDirective(t *testing.T) {
	t.Parallel()
	res := run(t, withRest("", importHandler("//dovela:timeout soon\n//dovela:maxbody 4KiB\n", jsonBody)))
	if got := diagnostics(res, "DOV118"); len(got) != 1 {
		t.Errorf("DOV118: %q", got)
	}
	if ep := endpoint(res.Manifest, "notes.import"); ep == nil || ep.Limits == nil || !sameLimits(*ep.Limits, model.Limits{MaxBodyBytes: 4096}) {
		t.Errorf("the limits: %+v", ep)
	}
}

// An upload without //dovela:accepts is not an upload yet (DOV117 says so):
// the limits of its body are not reported as limits without a body.
func TestLimitRulesLeaveBrokenUploads(t *testing.T) {
	t.Parallel()
	res := run(t, withRest("", importHandler("//dovela:maxbody 5MiB\n//dovela:timeout 2m read=1m\n", uploadBody)))
	if len(diagnostics(res, "DOV117")) == 0 {
		t.Fatalf("no DOV117: %v", res.Diagnostics)
	}
	if got := diagnostics(res, "DOV118"); len(got) != 0 {
		t.Errorf("DOV118 on top of DOV117: %q", got)
	}
}

// A public endpoint that gives any client a long time or much memory is a
// warning; with authentication, or within a minute and 1 MiB, it is not.
func TestLimitWarnings(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		directives string
		fields     string
		want       []string
	}{
		{"public timeout", public + "//dovela:timeout 2m\n", noBody, []string{"warning: NoteHandler.Import is public and gives the client up to 2m to send or receive"}},
		{"public write", public + "//dovela:timeout 30s write=1m30s\n", noBody, []string{"warning: NoteHandler.Import is public and gives the client up to 1m30s to send or receive"}},
		{"public read", public + "//dovela:timeout 5m read=5m\n", jsonBody, []string{"warning: NoteHandler.Import is public and gives the client up to 5m to send or receive"}},
		{"public within a minute", public + "//dovela:timeout 1m read=1m\n", jsonBody, nil},
		{"secured timeout", "//dovela:timeout 1h\n", noBody, nil},
		{"public body", public + "//dovela:maxbody 2MiB\n", jsonBody, []string{"warning: NoteHandler.Import is public and takes bodies of up to 2MiB"}},
		{"public body by a byte", public + "//dovela:maxbody 1048577\n", jsonBody, []string{"warning: NoteHandler.Import is public and takes bodies of up to 1048577"}},
		{"public body at 1 MiB", public + "//dovela:maxbody 1MiB\n", jsonBody, nil},
		{"secured body", accepts + "//dovela:maxbody 1GiB\n", uploadBody, nil},
		{"public both", public + accepts + "//dovela:maxbody 5MiB\n//dovela:timeout 10m read=10m\n", uploadBody, []string{
			"warning: NoteHandler.Import is public and gives the client up to 10m to send or receive",
			"warning: NoteHandler.Import is public and takes bodies of up to 5MiB"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := run(t, withRest("", importHandler(c.directives, c.fields)))
			got := diagnostics(res, "DOV118")
			slices.Sort(got)
			if !slices.Equal(got, c.want) {
				t.Errorf("DOV118: %q, want %q", got, c.want)
			}
			if ep := endpoint(res.Manifest, "notes.import"); ep == nil || ep.Limits == nil {
				t.Errorf("a warning dropped the limits: %+v", ep)
			}
			for _, d := range res.Diagnostics {
				if d.Rule == "DOV118" && !strings.Contains(d.Hint, "require authentication or add //dovela:ratelimit") {
					t.Errorf("the hint: %q", d.Hint)
				}
			}
		})
	}
}
