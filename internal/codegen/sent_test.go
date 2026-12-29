package codegen_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// sentOnly is an application that release v1.2.0 accepted and whose validate
// tags have the words that became rules in v1.3.0. Release v1.2.0 ignored such
// a tag as a whole wherever no request reads the value, so it is still
// ignored there: the documents and the code of this application are the ones
// that v1.2.0 generated (testdata/v120/sent).
const sentOnly = `package rest

import (
	"context"

	"github.com/LautaroTiamat/dovela/live"
)

// SentTags is a named list.
type SentTags []string

// SentPart is only sent. Its tags are those of another validation library,
// which v1.2.0 did not read: it has every rule name of v1.3.0.
type SentPart struct {
	// ID of it.
	ID string ~json:"id" validate:"required,uuid"~
	// Qty of it.
	Qty int ~json:"qty" validate:"required,gt=0"~
	// Ratio of it.
	Ratio float64 ~json:"ratio" validate:"lt=1"~
	// Day of it.
	Day string ~json:"day" validate:"required,date"~
	// Addr of it.
	Addr string ~json:"addr" validate:"ip"~
	// V4 of it.
	V4 string ~json:"v4" validate:"ipv4"~
	// V6 of it.
	V6 string ~json:"v6" validate:"ipv6"~
	// Host of it.
	Host string ~json:"host" validate:"required,hostname"~
	// Word of it.
	Word string ~json:"word" validate:"alpha"~
	// Code of it.
	Code string ~json:"code" validate:"alnum,max=8"~
	// Name of it.
	Name string ~json:"name" validate:"required,maxutf16=40"~
	// Tags of it.
	Tags []string ~json:"tags" validate:"required,max=4,unique,each,min=2"~
	// Free has a rule that needs a bound where a request reads it.
	Free []string ~json:"free" validate:"required,unique"~
	// Named of it.
	Named SentTags ~json:"named" validate:"each,required"~
	// ByKey of it.
	ByKey map[string][]string ~json:"by_key" validate:"each,each,max=3"~
	// Odd has rules that do not fit it, which nothing checked.
	Odd bool ~json:"odd" validate:"uuid,each,gt=x"~
	// Loose has a tag that is not one of Dovela in any release.
	Loose string ~json:"loose" validate:"required,each"~
	// Title has rules of v1.2.0, which count as they did.
	Title string ~json:"title" validate:"required,max=5"~
	// Inner is an anonymous struct.
	Inner struct {
		// Host of it.
		Host string ~json:"host" validate:"required,hostname"~
		// Old of it.
		Old string ~json:"old" validate:"required,max=3"~
	} ~json:"inner"~
}

// SentRead is read from a request.
type SentRead struct {
	// Text of it.
	Text string ~json:"text" validate:"required,max=10"~
	// Skip is not in the JSON.
	Skip SentPart ~json:"-"~
	// hidden is not exported.
	hidden *SentShadow
}

// SentShadow is the type of a field that is not exported.
type SentShadow struct {
	// ID of it.
	ID string ~json:"id" validate:"required,uuid"~
}

// SentPage is a generic type whose argument is not the type of a field.
type SentPage[T any] struct {
	// N of it.
	N int ~json:"n" validate:"min=1"~
}

// SentMark is only a type argument of a body.
type SentMark struct {
	// ID of it.
	ID string ~json:"id" validate:"required,uuid"~
}

// SentOutput is only sent, and embeds a type that is read.
type SentOutput struct {
	SentRead
	// Part of it.
	Part SentPart ~json:"part" validate:"required"~
	// Parts of it.
	Parts []SentPart ~json:"parts" validate:"max=2,each,required"~
	// Shadow of it.
	Shadow SentShadow ~json:"shadow"~
	// Mark of it.
	Mark SentMark ~json:"mark"~
	// Anon is an anonymous struct.
	Anon struct {
		// IDs of it.
		IDs []string ~json:"ids" validate:"required,each,uuid"~
	} ~json:"anon"~
}

// SentInput is the input of PutSent.
type SentInput struct {
	// Body is read.
	Body SentRead ~body:""~
}

// PutSent reads one type and sends another.
//
//dovela:route POST /sent
func (h *NoteHandler) PutSent(ctx context.Context, in SentInput) (SentOutput, error) {
	return SentOutput{SentRead: in.Body}, nil
}

// SentPageInput is the input of PutSentPage.
type SentPageInput struct {
	// Body is read.
	Body SentPage[SentMark] ~body:""~
}

// PutSentPage reads a generic type.
//
//dovela:route POST /sent/page
func (h *NoteHandler) PutSentPage(ctx context.Context, in SentPageInput) error { return nil }

// SentEvent is the data of an event.
type SentEvent struct {
	// ID of it.
	ID string ~json:"id" validate:"required,uuid"~
	// Tags of it.
	Tags []string ~json:"tags" validate:"each,alnum"~
}

// SentEvents sends events.
//
//dovela:route GET /sent/events
func (h *NoteHandler) SentEvents(ctx context.Context) (live.Events[SentEvent], error) {
	return func(yield func(live.Event[SentEvent], error) bool) {
		_ = yield(live.Event[SentEvent]{Data: SentEvent{ID: "not a UUID", Tags: []string{"-"}}}, nil)
	}, nil
}

// OldBoth is read and sent. Its tags are of v1.2.0: one has the text each in
// the argument of a rule, and others a comma or an equals sign.
type OldBoth struct {
	// A has a pattern with commas and the word each.
	A string ~json:"a" validate:"pattern=^a,each,max=3$"~
	// B is one of two words.
	B string ~json:"b" validate:"oneof=each other"~
	// C has a pattern with an equals sign and a comma.
	C string ~json:"c" validate:"max=20,pattern=^a=b,c$"~
	// D is one of two words, one with an equals sign.
	D string ~json:"d" validate:"oneof=a=b c"~
	// E is a list with a rule of its own.
	E []string ~json:"e" validate:"max=2"~
	// F has a pattern with the names of rules of v1.3.0.
	F string ~json:"f" validate:"required,pattern=^(each|uuid),gt=1$"~
}

// OldBothInput is the input of PutBoth.
type OldBothInput struct {
	// Body is read.
	Body OldBoth ~body:""~
}

// PutBoth answers its body.
//
//dovela:route POST /both
func (h *NoteHandler) PutBoth(ctx context.Context, in OldBothInput) (OldBoth, error) {
	return in.Body, nil
}
`

// sentOnlyApp returns the application of the fixture, with its requests.
func sentOnlyApp() testmod.Files {
	f := testmod.Base()
	f["internal/rest/sent.go"] = tick(sentOnly)
	withRequests(f,
		// Nothing of what is only sent is checked, and the type that is read
		// has the rules of v1.2.0.
		"{`POST`, `/sent`, `{\"text\":\"abc\"}`, `200`}",
		"{`POST`, `/sent`, `{\"text\":\"abcdefghijk\"}`, `400 text`}",
		"{`POST`, `/sent/page`, `{\"n\":1}`, `204`}",
		"{`POST`, `/sent/page`, `{\"n\":0}`, `400 n`}",
		"{`GET`, `/sent/events`, ``, `200`}",
		// The arguments of the rules of v1.2.0 are read as they were.
		"{`POST`, `/both`, `{\"a\":\"a,each,max=3\",\"b\":\"each\",\"c\":\"a=b,c\",\"d\":\"a=b\",\"e\":[\"\",\"\"],\"f\":\"uuid,gt=1\"}`, `200`}",
		"{`POST`, `/both`, `{\"a\":\"a\",\"b\":\"all\",\"c\":\"a=b\",\"d\":\"a\",\"e\":[\"\",\"\",\"\"],\"f\":\"each\"}`, `400 a b c d e f`}",
	)
	return f
}

// TestSentOnlyTagsKeepV120Output: the rule names of v1.3.0 change nothing in
// an application that v1.2.0 accepted. Every generated file of the fixture is
// the one that the generator of v1.2.0 wrote (testdata/v120/sent, never
// recorded again), and both the old code and the new one answer the requests
// of the fixture the same way.
func TestSentOnlyTagsKeepV120Output(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	golden := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(v120Dir, "sent", name+".golden"))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	// What v1.2.0 wrote: nothing of the tags that it did not know, and the
	// rules that it knew.
	manifest := golden("dovela.manifest.json")
	for _, absent := range []string{`"format": "uuid"`, `"format": "hostname"`, `"format": "ipv4"`, `"format": "ipv6"`, `"format": "date"`, "exclusive", "unique_items", "A-Za-z",
		`"max_length": 40`, `"max_length": 8`, `"min_length": 2`, `"max_items": 4`} {
		if bytes.Contains(manifest, []byte(absent)) {
			t.Errorf("the manifest of v1.2.0 has %s", absent)
		}
	}
	for _, present := range []string{`"pattern": "^a,each,max=3$"`, `"pattern": "^a=b,c$"`, `"pattern": "^(each|uuid),gt=1$"`, `"max_length": 5`} {
		if !bytes.Contains(manifest, []byte(present)) {
			t.Errorf("the manifest of v1.2.0 lacks %s", present)
		}
	}
	for _, gen3 := range []bool{false, true} {
		dir := testmod.Write(t, sentOnlyApp())
		out := generate(t, dir)
		if len(out.Files) != 5 {
			t.Errorf("%d generated files, want 5", len(out.Files))
		}
		for i, file := range out.Files {
			keptSinceV120(t, "sent/"+file.Name, file.Data, golden(file.Name))
			if gen3 {
				out.Files[i].Data = golden(file.Name)
			}
		}
		if err := codegen.Write(out); err != nil {
			t.Fatal(err)
		}
		goRun(t, dir, "vet", "./...")
		goRun(t, dir, "test", "-count=1", "./internal/e2e")
	}
}

// misfitList is a body that is a list, with a rule of v1.2.0 that does not
// fit a list. Release v1.2.0 warned about it and stopped reading the tag
// there, so the rule after it went into the generated code unchecked.
const misfitList = `package rest

import "context"

// ListBodyInput is the input of PutListBody.
type ListBodyInput struct {
	// Body is a list.
	Body []int ~body:"" validate:"email,min=-1"~
}

// PutListBody reads a list.
//
//dovela:route POST /listbody
func (h *NoteHandler) PutListBody(ctx context.Context, in ListBodyInput) error { return nil }
`

// TestOldMisfitKeepsV120Output: a tag of v1.2.0 with a rule that does not fit
// its field is still one warning, and the documents and the code are the ones
// of v1.2.0 (testdata/v120/misfit). The same misfit in a tag of v1.3.0 is an
// error.
func TestOldMisfitKeepsV120Output(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f["internal/rest/misfit.go"] = tick(misfitList)
	res, err := analyzer.Run(analyzer.Options{Dir: testmod.Write(t, f), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Diagnostics) != 1 || res.Diagnostics[0].Severity == analyzer.Error || res.Diagnostics[0].Rule != "DOV107" ||
		!strings.Contains(res.Diagnostics[0].Message, "ListBodyInput.Body: rule email applies to strings") {
		t.Fatalf("diagnostics: %v", res.Diagnostics)
	}
	out, err := codegen.Generate(res)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Files) != 5 {
		t.Errorf("%d generated files, want 5", len(out.Files))
	}
	for _, file := range out.Files {
		want, err := os.ReadFile(filepath.Join(v120Dir, "misfit", file.Name+".golden"))
		if err != nil {
			t.Fatal(err)
		}
		keptSinceV120(t, "misfit/"+file.Name, file.Data, want)
	}
	for _, tag := range []string{"email,each,min=-1", "email,max=3,unique", "max=3,each,email"} {
		f["internal/rest/misfit.go"] = tick(strings.Replace(misfitList, "email,min=-1", tag, 1))
		res, err := analyzer.Run(analyzer.Options{Dir: testmod.Write(t, f), Version: "test"})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Diagnostics) != 1 || res.Diagnostics[0].Severity != analyzer.Error || res.Diagnostics[0].Rule != "DOV107" ||
			!strings.Contains(res.Diagnostics[0].Message, "rule email applies to strings") {
			t.Errorf("%s: %v", tag, res.Diagnostics)
		}
	}
}
