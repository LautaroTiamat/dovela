package codegen_test

import (
	"encoding/json"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// newParams is an endpoint with the parameter forms that came with v1.3.0:
// types that read themselves from text, dates, lists in one value and names
// with dots and brackets. Its handler answers what it was given.
const newParams = `package rest

import (
	"context"
	"errors"
	"net/netip"
	"sync/atomic"
	"time"
)

// Calls counts the calls of the UnmarshalText of Code.
var Calls atomic.Int64

// Code is four letters.
type Code [4]byte

// UnmarshalText reads four letters, and panics on "boom".
func (c *Code) UnmarshalText(b []byte) error {
	Calls.Add(1)
	if string(b) == "boom" {
		panic("boom: the secret is " + string(b))
	}
	if len(b) != 4 {
		return errors.New("not four letters: " + string(b))
	}
	copy(c[:], b)
	return nil
}

// Level is a number with UnmarshalText, which a parameter never calls.
type Level int

// UnmarshalText reads any text as 99.
func (l *Level) UnmarshalText(b []byte) error { *l = 99; return nil }

// NewInput has the parameter forms of v1.3.0.
type NewInput struct {
	// ID is in the path.
	ID Code ~path:"id"~
	// Day is in the path.
	Day time.Time ~path:"day,date"~
	// Owner is required.
	Owner Code ~query:"owner" validate:"required"~
	// Addr must be sent.
	Addr *netip.Addr ~query:"addr" validate:"required"~
	// Peer is optional.
	Peer *Code ~header:"X-Peer"~
	// From is a day with a default.
	From time.Time ~query:"from,date" default:"2024-01-31"~
	// Seen is a day in a cookie.
	Seen *time.Time ~cookie:"seen,date"~
	// IDs come in one value or in several.
	IDs []int64 ~query:"ids,comma" validate:"max=3" default:"7, 8"~
	// Codes come in one value or in several.
	Codes []Code ~query:"codes,comma" validate:"required,max=2"~
	// Peers are repeated.
	Peers []netip.Addr ~query:"peer" validate:"len=2"~
	// Tags are a header list.
	Tags []string ~header:"X-Tags" validate:"min=2,max=3" default:"x, \"y, z\""~
	// Hops are a header list of addresses.
	Hops []netip.Addr ~header:"X-Hops" validate:"max=2"~
	// Days are days.
	Days []time.Time ~query:"days,date,comma" validate:"max=3"~
	// Name has brackets in its name.
	Name string ~query:"filter[name]"~
	// Raw has brackets in its name.
	Raw []int ~query:"raw[]"~
	// Size has a dot in its name.
	Size int ~query:"page.size" default:"20"~
	// Plain is a list as before: it is not split.
	Plain []string ~query:"tag"~
	// Level is read as a number, as before.
	Level Level ~query:"level"~
	// Literal binds the header with this very name, as before.
	Literal string ~header:"X-From,date"~
}

// NewOutput is what New was given.
type NewOutput struct {
	// ID is in the path.
	ID string ~json:"id"~
	// Day is in the path.
	Day time.Time ~json:"day"~
	// Owner of it.
	Owner string ~json:"owner"~
	// Addr of it.
	Addr *netip.Addr ~json:"addr"~
	// Peer of it.
	Peer string ~json:"peer"~
	// From a day.
	From time.Time ~json:"from"~
	// Seen on a day.
	Seen *time.Time ~json:"seen"~
	// IDs of it.
	IDs []int64 ~json:"ids"~
	// Codes of it.
	Codes []string ~json:"codes"~
	// Peers of it.
	Peers []netip.Addr ~json:"peers"~
	// Tags of it.
	Tags []string ~json:"tags"~
	// Hops of it.
	Hops []netip.Addr ~json:"hops"~
	// Days of it.
	Days []time.Time ~json:"days"~
	// Name of it.
	Name string ~json:"name"~
	// Raw of it.
	Raw []int ~json:"raw"~
	// Size of it.
	Size int ~json:"size"~
	// Plain of it.
	Plain []string ~json:"plain"~
	// Level of it.
	Level int ~json:"level"~
	// Literal of it.
	Literal string ~json:"literal"~
}

// New answers its input.
//
//dovela:route GET /new/{id}/{day}
func (h *NoteHandler) New(ctx context.Context, in NewInput) (NewOutput, error) {
	out := NewOutput{ID: string(in.ID[:]), Day: in.Day, Owner: string(in.Owner[:]), Addr: in.Addr, From: in.From, Seen: in.Seen, IDs: in.IDs,
		Peers: in.Peers, Tags: in.Tags, Hops: in.Hops, Days: in.Days, Name: in.Name, Raw: in.Raw, Size: in.Size, Plain: in.Plain,
		Level: int(in.Level), Literal: in.Literal}
	if in.Peer != nil {
		out.Peer = string(in.Peer[:])
	}
	for _, c := range in.Codes {
		out.Codes = append(out.Codes, string(c[:]))
	}
	return out, nil
}
`

// newParamsE2E sends requests to the endpoint of newParams, over HTTP and
// through Server.Invoke, which is how the other transports call it.
const newParamsE2E = `package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"example.com/notes/internal/dovelagen"
	"example.com/notes/internal/rest"
)

const key = "test-key-0123456789-0123456789-0123456789"

// base is a valid request: what every case changes.
const base = "/new/abcd/2024-02-29?owner=wxyz&addr=192.0.2.1&codes=aaaa"

func server(t *testing.T) *dovela.Server {
	s, off := dovela.DefaultSettings(), false
	s.APIKeys, s.Docs.Enabled = []string{key}, &off
	srv, err := dovelagen.New(dovelagen.Deps{}, s.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func get(srv *dovela.Server, target string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", target, nil)
	r.Header.Set("X-API-Key", key)
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Add(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	return w
}

func TestNewParams(t *testing.T) {
	srv := server(t)
	for _, c := range []struct {
		target   string
		header   []string
		status   int
		contains []string
	}{
		// Text values in the path, the query, a header and a cookie; a date in each.
		{base, nil, 200, []string{~"id":"abcd"~, ~"day":"2024-02-29T00:00:00Z"~, ~"owner":"wxyz"~, ~"addr":"192.0.2.1"~, ~"peer":""~,
			~"from":"2024-01-31T00:00:00Z"~, ~"seen":null~, ~"ids":[7,8]~, ~"codes":["aaaa"]~, ~"peers":null~, ~"tags":["x","\"y, z\""]~, ~"hops":null~, ~"size":20~}},
		{base + "&from=%202024-03-01%20", []string{"X-Peer", "peer", "Cookie", "seen=2024-12-25"}, 200, []string{~"peer":"peer"~, ~"from":"2024-03-01T00:00:00Z"~, ~"seen":"2024-12-25T00:00:00Z"~}},
		// What the type or the date parser refuses is a problem of the rule type.
		{"/new/abc/2024-02-29?owner=wxyz&addr=192.0.2.1&codes=aaaa", nil, 400, []string{~"field":"id","rule":"type","message":"is not a valid value"~}},
		{"/new/abcd/2024-02-30?owner=wxyz&addr=192.0.2.1&codes=aaaa", nil, 400, []string{~"field":"day","rule":"type","message":"must be an RFC 3339 date (2006-01-02)"~}},
		{"/new/abcd/2024-02-29T00:00:00Z?owner=wxyz&addr=192.0.2.1&codes=aaaa", nil, 400, []string{~"field":"day","rule":"type"~}},
		{"/new/abcd/2024-02-29?owner=wxyz&codes=aaaa&addr=nowhere&from=2024-1-5", []string{"X-Peer", "toolong", "Cookie", "seen=yesterday"}, 400,
			[]string{~"field":"addr","rule":"type"~, ~"field":"from","rule":"type"~, ~"field":"X-Peer","rule":"type"~, ~"field":"seen","rule":"type"~}},
		// required: present and not the zero value; a pointer, not nil.
		{"/new/abcd/2024-02-29?codes=aaaa", nil, 400, []string{~"field":"owner","rule":"required"~, ~"field":"addr","rule":"required"~}},
		{"/new/abcd/2024-02-29?owner=%00%00%00%00&addr=192.0.2.1&codes=aaaa", nil, 400, []string{~"field":"owner","rule":"required"~}},
		{"/new/abcd/2024-02-29?owner=wxyz&addr=192.0.2.1", nil, 400, []string{~"field":"codes","rule":"required"~}},
		// A comma list takes one value, several, or both; empty elements are dropped.
		{base + "&ids=1,2&ids=3", nil, 200, []string{~"ids":[1,2,3]~}},
		{base + "&ids=1,,2,", nil, 200, []string{~"ids":[1,2]~}},
		{base + "&ids=%201%20,%092", nil, 200, []string{~"ids":[1,2]~}},
		{base + "&ids=,&ids=", nil, 200, []string{~"ids":[7,8]~}},
		{base + "&ids=1,x,3", nil, 400, []string{~"field":"ids[1]","rule":"type"~}},
		{base + "&ids=1,2,3,4", nil, 400, []string{~"field":"ids","rule":"max","message":"must contain at most 3 items"~}},
		{base + "&ids=1&ids=2&ids=3&ids=x", nil, 400, []string{~"field":"ids","rule":"max"~}},
		{base + "&codes=bbbb,cccc", nil, 400, []string{~"field":"codes","rule":"max"~}},
		{base + "&codes=bbb", nil, 400, []string{~"field":"codes[1]","rule":"type"~}},
		{base + "&days=2024-01-01,2024-01-02&days=2024-01-03", nil, 200, []string{~"days":["2024-01-01T00:00:00Z","2024-01-02T00:00:00Z","2024-01-03T00:00:00Z"]~}},
		{base + "&days=2024-01-01,2024-01-32", nil, 400, []string{~"field":"days[1]","rule":"type"~}},
		// A list of text values is repeated; its len is its bound.
		{base + "&peer=192.0.2.7&peer=2001:db8::1", nil, 200, []string{~"peers":["192.0.2.7","2001:db8::1"]~}},
		{base + "&peer=192.0.2.7", nil, 400, []string{~"field":"peer","rule":"len"~}},
		{base + "&peer=192.0.2.7&peer=192.0.2.8&peer=x", nil, 400, []string{~"field":"peer","rule":"len","message":"must contain exactly 2 items"~}},
		{base + "&peer=192.0.2.7&peer=192.0.2.7,192.0.2.8", nil, 400, []string{~"field":"peer[1]","rule":"type"~}},
		// A header list over one line or several; a comma in quotes does not separate.
		{base, []string{"X-Tags", "a, b", "X-Tags", "c", "X-Hops", "192.0.2.1 , 192.0.2.2"}, 200, []string{~"tags":["a","b","c"]~, ~"hops":["192.0.2.1","192.0.2.2"]~}},
		{base, []string{"X-Tags", ~"a, b", c~}, 200, []string{~"tags":["\"a, b\"","c"]~}},
		{base, []string{"X-Tags", "a"}, 400, []string{~"field":"X-Tags","rule":"min"~}},
		{base, []string{"X-Tags", "a,b", "X-Tags", "c,d"}, 400, []string{~"field":"X-Tags","rule":"max"~}},
		{base, []string{"X-Tags", " , "}, 200, []string{~"tags":["x","\"y, z\""]~}},
		{base, []string{"X-Hops", "192.0.2.1", "X-Hops", "x, 192.0.2.3"}, 400, []string{~"field":"X-Hops","rule":"max"~}},
		{base, []string{"X-Hops", "192.0.2.1, x"}, 400, []string{~"field":"X-Hops[1]","rule":"type"~}},
		// Names with brackets and dots are literal names.
		{base + "&filter%5Bname%5D=ana&raw[]=1&raw[]=2&page.size=5", nil, 200, []string{~"name":"ana"~, ~"raw":[1,2]~, ~"size":5~}},
		{base + "&filter[name]=ana&raw%5B%5D=3", nil, 200, []string{~"name":"ana"~, ~"raw":[3]~}},
		{base + "&filter=ana&raw=1&page=5&size=5", nil, 200, []string{~"name":""~, ~"raw":null~, ~"size":20~}},
		{base + "&raw[]=1&raw[]=x", nil, 400, []string{~"field":"raw[][1]","rule":"type"~}},
		// What v1.2.0 had stays: a list without the option is not split, and a
		// basic type with UnmarshalText is read as a number.
		{base + "&tag=a,b&tag=c&level=5", nil, 200, []string{~"plain":["a,b","c"]~, ~"level":5~}},
		{base + "&level=high", nil, 400, []string{~"field":"level","rule":"type","message":"must be an integer"~}},
	} {
		w := get(srv, c.target, c.header...)
		if w.Code != c.status {
			t.Errorf("%s %q: status %d, want %d: %s", c.target, c.header, w.Code, c.status, w.Body)
		}
		for _, want := range c.contains {
			if !strings.Contains(w.Body.String(), want) {
				t.Errorf("%s %q: the answer lacks %s: %s", c.target, c.header, want, w.Body)
			}
		}
	}
}

// A panic of UnmarshalText and its error are refused values: the answer is
// invalid input, and it repeats nothing of the value.
func TestTextFailuresAreNotRepeated(t *testing.T) {
	srv := server(t)
	for _, target := range []string{"/new/abcd/2024-02-29?owner=boom&addr=192.0.2.1&codes=aaaa", base + "&codes=boom", "/new/abcd/2024-02-29?owner=sixsix&addr=192.0.2.1&codes=aaaa"} {
		w := get(srv, target)
		if w.Code != 400 || !strings.Contains(w.Body.String(), ~"rule":"type","message":"is not a valid value"~) {
			t.Errorf("%s: %d %s", target, w.Code, w.Body)
		}
		for _, leak := range []string{"secret", "boom", "sixsix", "four letters"} {
			if strings.Contains(w.Body.String(), leak) {
				t.Errorf("%s: the answer repeats %q: %s", target, leak, w.Body)
			}
		}
	}
	// A value over 1024 bytes never reaches the type.
	before := rest.Calls.Load()
	w := get(srv, "/new/abcd/2024-02-29?addr=192.0.2.1&codes=aaaa&owner="+strings.Repeat("a", 1025))
	if w.Code != 400 || !strings.Contains(w.Body.String(), ~"field":"owner","rule":"type"~) {
		t.Errorf("a long value: %d %s", w.Code, w.Body)
	}
	if got := rest.Calls.Load() - before; got != 2 { // the path and codes
		t.Errorf("UnmarshalText ran %d times, want 2: not for the long value", got)
	}
}

// A list over its bound converts nothing, whatever its size: no header limit
// applies to a request that does not come over HTTP.
func TestListOverItsBoundConvertsNothing(t *testing.T) {
	srv := server(t)
	huge := strings.TrimSuffix(strings.Repeat("aaaa,", 1<<20/5), ",") // a megabyte, 209715 codes
	numbers := strings.TrimSuffix(strings.Repeat("1,", 1<<19), ",")
	path := map[string]string{"id": "abcd", "day": "2024-02-29"}
	for name, call := range map[string]dovela.Call{
		"a megabyte of codes":      {Query: url.Values{"owner": {"wxyz"}, "addr": {"192.0.2.1"}, "codes": {huge}}},
		"a megabyte of numbers":    {Query: url.Values{"owner": {"wxyz"}, "addr": {"192.0.2.1"}, "codes": {"aaaa"}, "ids": {numbers}}},
		"a megabyte in a header":   {Query: url.Values{"owner": {"wxyz"}, "addr": {"192.0.2.1"}, "codes": {"aaaa"}}, Header: http.Header{"X-Hops": {strings.Repeat("x,", 1<<19)}}},
		"many values of a list":    {Query: url.Values{"owner": {"wxyz"}, "addr": {"192.0.2.1"}, "codes": strings.Split(huge[:5000], ",")}},
		"many text values":         {Query: url.Values{"owner": {"wxyz"}, "addr": {"192.0.2.1"}, "codes": {"aaaa"}, "peer": strings.Split(strings.Repeat("x,", 1000), ",")}},
		"one over, the first bad":  {Query: url.Values{"owner": {"wxyz"}, "addr": {"192.0.2.1"}, "codes": {"boom,bbbb,cccc"}}},
	} {
		field, rule := "codes", "max"
		switch {
		case call.Query.Has("ids"):
			field = "ids"
		case call.Header != nil:
			field = "X-Hops"
		case call.Query.Has("peer"):
			field, rule = "peer", "len"
		}
		call.Operation, call.Path = "notes.new", path
		if call.Header == nil {
			call.Header = http.Header{}
		}
		call.Header.Set("X-API-Key", key)
		before := rest.Calls.Load()
		res, err := srv.Invoke(context.Background(), call)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var p struct{ Errors []struct{ Field, Rule string } }
		_ = json.Unmarshal(res.Body, &p)
		if res.Status != 400 || len(p.Errors) != 1 || p.Errors[0].Field != field || p.Errors[0].Rule != rule {
			t.Errorf("%s: %d %s, want the one problem %s of %s", name, res.Status, res.Body, rule, field)
		}
		// UnmarshalText ran for the path and the owner, and for codes when
		// it is not the list over its bound: never for an element of that list.
		want := int64(3)
		if field == "codes" {
			want = 2
		}
		if got := rest.Calls.Load() - before; got != want {
			t.Errorf("%s: UnmarshalText ran %d times, want %d", name, got, want)
		}
	}
	// The same over HTTP, with a query that no real server would read.
	before := rest.Calls.Load()
	w := get(srv, "/new/abcd/2024-02-29?owner=wxyz&addr=192.0.2.1&codes="+huge)
	if w.Code != 400 || !strings.Contains(w.Body.String(), ~"field":"codes","rule":"max"~) || rest.Calls.Load()-before != 2 {
		t.Errorf("over HTTP: %d, %d calls: %.300s", w.Code, rest.Calls.Load()-before, w.Body)
	}
}

// Server.Invoke, which gRPC and messaging use, carries lists as repeated
// values or in one value, and a header of any name.
func TestNewParamsInvoke(t *testing.T) {
	srv := server(t)
	res, err := srv.Invoke(context.Background(), dovela.Call{
		Operation: "notes.new",
		Path:      map[string]string{"id": "abcd", "day": "2024-02-29"},
		Query: url.Values{"owner": {"wxyz"}, "addr": {"2001:db8::7"}, "codes": {"aaaa", "bbbb"}, "ids": {"1", "2,3"}, "filter[name]": {"ana"}, "raw[]": {"4", "5"},
			"days": {"2024-05-01"}, "from": {"2024-06-01"}},
		Header: http.Header{"X-Api-Key": {key}, "X-Tags": {"a", "b, c"}, "X-Hops": {"192.0.2.1,192.0.2.2"}, "X-From,date": {"literal"}, "X-Peer": {"peer"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{~"codes":["aaaa","bbbb"]~, ~"ids":[1,2,3]~, ~"name":"ana"~, ~"raw":[4,5]~, ~"days":["2024-05-01T00:00:00Z"]~, ~"from":"2024-06-01T00:00:00Z"~,
		~"tags":["a","b","c"]~, ~"hops":["192.0.2.1","192.0.2.2"]~, ~"literal":"literal"~, ~"peer":"peer"~, ~"addr":"2001:db8::7"~} {
		if res.Status != 200 || !strings.Contains(string(res.Body), want) {
			t.Errorf("status %d, the answer lacks %s: %s", res.Status, want, res.Body)
		}
	}
	// The operation is described with strings and lists, as any other.
	op, ok := srv.Operation("notes.new")
	if !ok {
		t.Fatal("no operation notes.new")
	}
	kinds := map[string]string{}
	for _, p := range op.Params {
		kind := p.Schema.Type
		if p.Schema.Items != nil {
			kind += " of " + p.Schema.Items.Type
		}
		if f := p.Schema.Format; f != "" {
			kind += " " + f
		}
		kinds[p.In+" "+p.Name] = kind
	}
	for name, want := range map[string]string{"path id": "string", "path day": "string date", "query addr": "string", "query from": "string date", "query ids": "array of integer",
		"query codes": "array of string", "query peer": "array of string", "header X-Tags": "array of string", "header X-Hops": "array of string", "query days": "array of string",
		"query filter[name]": "string", "query raw[]": "array of integer", "header X-From,date": "string", "query level": "integer int64"} {
		if kinds[name] != want {
			t.Errorf("parameter %s is described as %q, want %q", name, kinds[name], want)
		}
	}
}

// The OpenAPI document says how each list is sent, and gives the formats.
func TestNewParamsOpenAPI(t *testing.T) {
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name, In, Style string
				Explode         *bool
				Required        bool
				Schema          map[string]any
			}
		}
		Components struct{ Schemas map[string]any }
	}
	if err := json.Unmarshal(dovelagen.OpenAPI(), &doc); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, p := range doc.Paths["/new/{id}/{day}"]["get"].Parameters {
		s := p.In
		if p.Style != "" {
			s += " style=" + p.Style
		}
		if p.Explode != nil {
			if *p.Explode {
				s += " explode"
			} else {
				s += " no-explode"
			}
		}
		schema, _ := json.Marshal(p.Schema)
		got[p.Name] = s + " " + string(schema)
	}
	for name, want := range map[string]string{
		"id":           ~path {"description":"Is four letters.","type":"string"}~,
		"day":          ~path {"format":"date","type":"string"}~,
		// A pointer is nullable, as the pointer parameters of v1.2.0 are.
		"addr":         ~query {"type":["string","null"]}~,
		"X-Peer":       ~header {"description":"Is four letters.","type":["string","null"]}~,
		"from":         ~query {"default":"2024-01-31","format":"date","type":"string"}~,
		"seen":         ~cookie {"format":"date","type":["string","null"]}~,
		"ids":          ~query style=form no-explode {"default":[7,8],"items":{"format":"int64","type":"integer"},"maxItems":3,"type":"array"}~,
		"codes":        ~query style=form no-explode {"items":{"description":"Is four letters.","type":"string"},"maxItems":2,"type":"array"}~,
		"peer":         ~query style=form explode {"items":{"type":"string"},"maxItems":2,"minItems":2,"type":"array"}~,
		"X-Tags":       ~header style=simple no-explode {"default":["x","\"y, z\""],"items":{"type":"string"},"maxItems":3,"minItems":2,"type":"array"}~,
		"X-Hops":       ~header style=simple no-explode {"items":{"type":"string"},"maxItems":2,"type":"array"}~,
		"days":         ~query style=form no-explode {"items":{"format":"date","type":"string"},"maxItems":3,"type":"array"}~,
		"filter[name]": ~query {"type":"string"}~,
		"raw[]":        ~query style=form explode {"items":{"format":"int64","type":"integer"},"type":"array"}~,
		"page.size":    ~query {"default":20,"format":"int64","type":"integer"}~,
		"tag":          ~query style=form explode {"items":{"type":"string"},"type":"array"}~,
		"X-From,date":  ~header {"type":"string"}~,
	} {
		if got[name] != want {
			t.Errorf("parameter %s:\n got %s\nwant %s", name, got[name], want)
		}
	}
	// No parameter type became a component: Addr is one because the output
	// has it, as before.
	for name := range doc.Components.Schemas {
		if name == "Code" || name == "Level" {
			t.Errorf("%s is a component", name)
		}
	}
}
`

// newParamsApp returns the application of the fixture, with its tests.
func newParamsApp() testmod.Files {
	f := testmod.Base()
	f["internal/rest/new.go"] = tick(newParams)
	f["internal/e2e/e2e_test.go"] = tick(newParamsE2E)
	return f
}

// TestNewParameterForms generates the fixture of the parameter forms of
// v1.3.0 and runs its requests: over HTTP, through Server.Invoke, and against
// the OpenAPI document.
func TestNewParameterForms(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	dir := testmod.Write(t, newParamsApp())
	res, err := analyzer.Run(analyzer.Options{Dir: dir, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	// The one diagnostic is the warning of the header name that no HTTP
	// request can carry, which still binds.
	if len(res.Diagnostics) != 1 || res.Diagnostics[0].Severity != analyzer.Warning || !strings.Contains(res.Diagnostics[0].Message, `the header name "X-From,date"`) {
		t.Fatalf("diagnostics: %v", res.Diagnostics)
	}
	out, err := codegen.Generate(res)
	if err != nil {
		t.Fatal(err)
	}
	if err := codegen.Write(out); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(out.Dir, codegen.RoutesFile))
	if err != nil {
		t.Fatal(err)
	}
	routes := string(data)
	for _, want := range []string{
		`rt.ParseText(v, "id", r.PathValue("id"), &in.ID)`,
		`rt.ParseDate(v, "day", r.PathValue("day"), &in.Day)`,
		"var x netip.Addr\n\t\t\t\tif rt.ParseText(v, \"addr\", raw, &x) {\n\t\t\t\t\tin.Addr = &x",
		`rt.ParseDate(v, "from", "2024-01-31", &in.From)`,
		`vals, n1 := rt.SplitValues(q, "ids", ",", 3)`,
		"if n1 == 0 {\n\t\t\t\t\tvals, n1 = []string{\"7\", \"8\"}, 2\n\t\t\t\t}",
		"if n1 > 3 {\n\t\t\t\t\trt.MaxItems(v, \"ids\", n1, 3)\n\t\t\t\t} else if n1 > 0 {\n\t\t\t\t\tin.IDs = make([]int64, 0, n1)",
		`vals, n1 := rt.SplitValues(q, "peer", "", 2)`,
		`rt.LenItems(v, "peer", n1, 2)`,
		`vals, n1 := rt.HeaderValues(r.Header, "X-Tags", 3)`,
		`vals, n1 = []string{"x", "\"y, z\""}, 2`,
		`rt.ParseText(v, rt.Index("X-Hops", i), raw, &x)`,
		`rt.ParseDate(v, rt.Index("days", i), raw, &x)`,
		`rt.Lookup(q, "filter[name]")`,
		`rt.Required(v, "owner", in.Owner)`,
		`rt.Required(v, "addr", in.Addr)`,
		`rt.RequiredLen(v, "codes", len(in.Codes))`,
		// What v1.2.0 had is generated as before.
		`vals := rt.Values(q, "raw[]")`,
		`vals := rt.Values(q, "tag")`,
		`rt.ParseInt(v, "level", raw, &in.Level)`,
		`if raw := r.Header.Get("X-From,date"); raw != "" {`,
	} {
		if !strings.Contains(routes, want) {
			t.Errorf("the routes lack:\n%s", want)
		}
	}
	// The values of a text type are never validated as structs: no validator
	// is generated for a parameter.
	if strings.Contains(routes, "dovelaValidate") {
		t.Errorf("a validator was generated for a parameter:\n%s", routes)
	}
	names := []string{}
	for _, ep := range res.Manifest.Endpoints {
		for _, p := range ep.Params {
			if p.Separator != "" {
				names = append(names, p.Name+"="+p.Separator)
			}
		}
	}
	if !slices.Equal(names, []string{"ids=,", "codes=,", "days=,"}) {
		t.Errorf("separators in the manifest: %q", names)
	}
	goRun(t, dir, "test", "-count=1", "./internal/e2e")
}

// A generated list of a form of v1.3.0 always has its bound: the generator
// refuses a field without one, which the analyzer never hands it.
func TestCountedListNeedsItsBound(t *testing.T) {
	t.Parallel()
	dir := testmod.Write(t, newParamsApp())
	res, err := analyzer.Run(analyzer.Options{Dir: dir, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range res.Routes {
		if r.Input == nil {
			continue
		}
		for _, f := range r.Input.Fields {
			if f.Param == "X-Hops" {
				f.Rules, found = nil, true
			}
		}
	}
	if !found {
		t.Fatal("no field X-Hops")
	}
	if _, err := codegen.Generate(res); err == nil || !strings.Contains(err.Error(), "needs a max or len rule") {
		t.Errorf("Generate without the bound: %v", err)
	}

	// Nor does it generate a counted list of bytes, which the documents
	// describe as one string and the analyzer refuses.
	res, err = analyzer.Run(analyzer.Options{Dir: dir, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	found = false
	for _, r := range res.Routes {
		if r.Input == nil {
			continue
		}
		for _, f := range r.Input.Fields {
			if f.Param == "X-Tags" {
				f.Type, f.Default, found = types.NewSlice(types.Typ[types.Byte]), "", true
			}
		}
	}
	if !found {
		t.Fatal("no field X-Tags")
	}
	if _, err := codegen.Generate(res); err == nil || !strings.Contains(err.Error(), "is a slice of bytes") {
		t.Errorf("Generate with a counted list of bytes: %v", err)
	}
}

// The JSON of an endpoint without the new forms has no separator.
func TestSeparatorIsOmitted(t *testing.T) {
	t.Parallel()
	out := generate(t, testmod.Write(t, oldParamsApp()))
	for _, f := range out.Files {
		if strings.HasSuffix(f.Name, ".json") {
			var doc any
			if err := json.Unmarshal(f.Data, &doc); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(f.Data), `"separator"`) || strings.Contains(string(f.Data), `"simple"`) {
				t.Errorf("%s names a separator or a header list", f.Name)
			}
		}
	}
}
