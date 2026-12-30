package codegen_test

import (
	"encoding/json"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// eachHandlers are endpoints whose validate tags have rules for the elements
// of lists and for the values of maps.
const eachHandlers = `package rest

import (
	"context"
	"net/netip"
)

// Tags is a named list.
type Tags []string

// Word is a named string.
type Word string

// Line is a struct with a rule.
type Line struct {
	// Qty is how many.
	Qty int ~json:"qty" validate:"gt=0"~
}

// EachBody is a body with rules for its elements.
type EachBody struct {
	// Tags are short, lower case and different.
	Tags []string ~json:"tags" validate:"max=4,unique,each,min=2,max=5,pattern=^[a-z-]+$"~
	// Prices are positive, by currency.
	Prices map[string]int64 ~json:"prices" validate:"max=3,each,gt=0"~
	// Grid is three rows of three digits.
	Grid [][]int ~json:"grid" validate:"max=3,each,len=3,each,min=1,max=9"~
	// IDs are UUIDs, or null.
	IDs []*string ~json:"ids" validate:"each,uuid"~
	// Names are present.
	Names []string ~json:"names" validate:"each,required,max=3"~
	// Owners are set.
	Owners []*Word ~json:"owners" validate:"each,required,alpha"~
	// Pair is two hosts.
	Pair [2]string ~json:"pair" validate:"each,hostname"~
	// Trio is three words.
	Trio [3]string ~json:"trio" validate:"len=3,each,alpha"~
	// Named is a named list.
	Named Tags ~json:"named" validate:"max=2,each,alnum"~
	// Opt is a list that may be absent.
	Opt *[]string ~json:"opt" validate:"max=2,each,ipv4"~
	// Lines have their own rules, and none is empty.
	Lines []Line ~json:"lines" validate:"each,required"~
	// ByDay are lists of dates, by name.
	ByDay map[string][]string ~json:"by_day" validate:"each,max=2,unique,each,date"~
	// Codes are different numbers.
	Codes [3]int ~json:"codes" validate:"unique"~
	// Inner is an anonymous struct with a list.
	Inner struct {
		// Limits are below ten.
		Limits []float64 ~json:"limits" validate:"each,lt=10"~
	} ~json:"inner"~
}

// EachInput is the input of PutEach.
type EachInput struct {
	// Body has lists.
	Body EachBody ~body:""~
	// IDs are positive and different.
	IDs []int64 ~query:"id" validate:"max=4,unique,each,gt=0"~
	// Days are dates.
	Days []string ~query:"day,comma" validate:"max=3,each,date"~
	// Hosts are host names.
	Hosts []string ~header:"X-Hosts" validate:"max=3,unique,each,hostname"~
	// Addrs are set.
	Addrs []netip.Addr ~query:"addr" validate:"max=3,each,required"~
	// Words are different.
	Words []Word ~query:"word" validate:"max=3,unique"~
}

// PutEach checks them.
//
//dovela:route POST /each
func (h *NoteHandler) PutEach(ctx context.Context, in EachInput) error { return nil }

// ListInput is the input of PutList.
type ListInput struct {
	// Body is a list itself.
	Body []string ~body:"" validate:"required,max=3,unique,each,uuid"~
}

// PutList checks a body that is a list.
//
//dovela:route POST /list
func (h *NoteHandler) PutList(ctx context.Context, in ListInput) error { return nil }
`

// eachRequests sends each {method, URL, body, header, want}, where want is
// the status and, for each problem, its field and its rule.
const eachRequests = `package e2e

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"example.com/notes/internal/dovelagen"
)

const key = "test-key-0123456789-0123456789-0123456789"

func TestEach(t *testing.T) {
	s, off := dovela.DefaultSettings(), false
	s.APIKeys, s.Docs.Enabled = []string{key}, &off
	s.HTTP.RateLimitRPS = 0 // the cases are many
	srv, err := dovelagen.New(dovelagen.Deps{}, s.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range [][5]string{
CASES
	} {
		r := httptest.NewRequest(c[0], c[1], strings.NewReader(c[2]))
		r.Header.Set("X-API-Key", key)
		r.Header.Set("Content-Type", "application/json")
		if name, value, ok := strings.Cut(c[3], ": "); ok {
			r.Header.Set(name, value)
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		got := fmt.Sprint(w.Code)
		var p struct{ Errors []struct{ Field, Rule string } }
		_ = json.Unmarshal(w.Body.Bytes(), &p)
		for _, e := range p.Errors {
			got += " " + e.Field + ":" + e.Rule
		}
		if got != c[4] {
			t.Errorf("%s %s %s %s = %s, want %s\n%s", c[0], c[1], c[2], c[3], got, c[4], w.Body)
		}
	}
}
`

// withEachRequests adds the test of eachRequests with the cases.
func withEachRequests(f testmod.Files, cases ...string) {
	f["internal/e2e/e2e_test.go"] = strings.Replace(eachRequests, "CASES", strings.Join(cases, ",\n")+",", 1)
}

// TestElementRules: the rules after each apply to every element of a list and
// to every value of a map, at any depth, in a body, in the body itself and in
// list parameters, and a problem names its element.
func TestElementRules(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	const lines = `"lines":[{"qty":1}]`
	body := func(members string) string {
		// An array always has all its elements: one that is not sent is the
		// zero value, which the rules of the elements and unique refuse here.
		for name, value := range map[string]string{"pair": `["a.example","b.example"]`, "codes": "[1,2,3]", "trio": `["a","b","c"]`} {
			if !strings.Contains(members, `"`+name+`"`) {
				members = strings.TrimSuffix(`"`+name+`":`+value+","+members, ",")
			}
		}
		return "{" + members + "}"
	}
	c := func(url, members, header, want string) string {
		return "{" + strings.Join([]string{`"POST"`, "`" + url + "`", "`" + body(members) + "`", "`" + header + "`", "`" + want + "`"}, ", ") + "}"
	}
	f := testmod.Base()
	f["internal/rest/each.go"] = tick(eachHandlers)
	withEachRequests(f,
		c("/each", ``, "", "204"),
		c("/each", `"tags":["ab","cd-e"],"prices":{"eur":1},"grid":[[1,2,3],[4,5,6]],"ids":["123e4567-e89b-12d3-a456-426614174000",null],"names":["a"],"named":["a1"],"opt":["192.0.2.1"],`+lines+`,"by_day":{"x":["2024-02-29"]},"inner":{"limits":[9.5]}`, "", "204"),
		// An element that is present is checked, empty or not; the rules of
		// the list itself are skipped for an empty list.
		c("/each", `"tags":["ab",""]`, "", "400 tags[1]:min"),
		c("/each", `"tags":[]`, "", "204"),
		c("/each", `"tags":["ab","ab"]`, "", "400 tags:unique"),
		c("/each", `"tags":["ab","AB","abcdef","c"]`, "", "400 tags[1]:pattern tags[2]:max tags[3]:min"),
		// Over its bound, a list is refused for that: it is not compared, and
		// its elements are not checked.
		c("/each", `"tags":["ab","ab","ab","ab","a"]`, "", "400 tags:max"),
		c("/each", `"prices":{"eur":0,"usd":2}`, "", "400 prices[eur]:gt"),
		// A key is chosen by the client: the path of its value has 64 bytes of
		// it at most, at any depth.
		c("/each", `"prices":{"`+strings.Repeat("k", 100)+`":0}`, "", "400 prices["+strings.Repeat("k", 64)+"…]:gt"),
		c("/each", `"by_day":{"`+strings.Repeat("d", 100)+`":["x"]}`, "", "400 by_day["+strings.Repeat("d", 64)+"…][0]:date"),
		c("/each", `"grid":[[1,2,3],[1,2],[0,5,10]]`, "", "400 grid[1]:len grid[2][0]:min grid[2][2]:max"),
		c("/each", `"grid":[[]]`, "", "400 grid[0]:len"),
		// null is the absent form of an element; an empty string is present.
		c("/each", `"ids":[null,"",  "x"]`, "", "400 ids[1]:uuid ids[2]:uuid"),
		// required on an element: an empty one is reported once.
		c("/each", `"names":["","abcd"]`, "", "400 names[0]:required names[1]:max"),
		c("/each", `"owners":[null,"","a1","ab"]`, "", "400 owners[0]:required owners[1]:alpha owners[2]:alpha"),
		c("/each", `"pair":["a.example","127.0.0.1"]`, "", "400 pair[1]:hostname"),
		c("/each", `"pair":["a.example"]`, "", "400 pair[1]:hostname"),
		c("/each", `"trio":["a","1","b"]`, "", "400 trio[1]:alpha"),
		c("/each", `"named":["a1","b_2","c3"]`, "", "400 named:max"),
		c("/each", `"opt":null`, "", "204"),
		c("/each", `"opt":["192.0.2.1","::1","1.2.3.4"]`, "", "400 opt:max"),
		// The element level of a struct, then the rules of its own fields.
		c("/each", `"lines":[{"qty":0},{"qty":2}]`, "", "400 lines[0]:required lines[0].qty:gt"),
		c("/each", `"by_day":{"x":["2024-02-29","2024-02-29"]}`, "", "400 by_day[x]:unique"),
		c("/each", `"by_day":{"y":["2024-01-05","2024-02-30"]}`, "", "400 by_day[y][1]:date"),
		c("/each", `"by_day":{"x":["2024-01-01","2024-01-01","2024-01-01"]}`, "", "400 by_day[x]:max"),
		c("/each", `"codes":[1,2,1]`, "", "400 codes:unique"),
		c("/each", `"codes":[1]`, "", "400 codes:unique"),
		c("/each", `"inner":{"limits":[1,10]}`, "", "400 inner.limits[1]:lt"),
		// Parameters: the rules of the elements, with the index of each.
		c("/each?id=1&id=2&day=2024-01-05,2024-02-29&word=a&word=b&addr=192.0.2.1", ``, "X-Hosts: a.example, b.example", "204"),
		c("/each?id=1&id=0&id=1", ``, "", "400 id:unique id[1]:gt"),
		c("/each?day=2024-01-05,,2024-02-30&day=x", ``, "", "400 day[1]:date day[2]:date"),
		c("/each", ``, "X-Hosts: a.example, 127.0.0.1, a.example", "400 X-Hosts:unique X-Hosts[1]:hostname"),
		c("/each?word=a&word=a", ``, "", "400 word:unique"),
		// An element that cannot be converted is reported, and the rules of
		// the elements and unique are then not checked: the indexes of the
		// list that was bound are not the ones that the client sent.
		c("/each?id=x&id=0&id=0", ``, "", "400 id[0]:type"),
		c("/each?id=1&id=1&id=1&id=1&id=1", ``, "", "400 id:max"),
		// Over its bound, a list parameter and a map are refused for that alone.
		c("/each?id=0&id=1&id=2&id=3&id=0", ``, "", "400 id:max"),
		c("/each", `"prices":{"a":0,"b":0,"c":0,"d":0}`, "", "400 prices:max"),
		c("/each", `"prices":{"a":1,"b":0,"c":3}`, "", "400 prices[b]:gt"),
		c("/each?addr=192.0.2.1&addr=x", ``, "", "400 addr[1]:type"),
		c("/each?addr=192.0.2.1", ``, "", "204"),
		// The body field itself.
		"{`POST`, `/list`, `[\"123e4567-e89b-12d3-a456-426614174000\"]`, ``, `204`}",
		"{`POST`, `/list`, `[]`, ``, `400 :required`}",
		"{`POST`, `/list`, `[\"x\",\"x\"]`, ``, `400 :unique [0]:uuid [1]:uuid`}",
	)
	dir := testmod.Write(t, f)
	out := generate(t, dir)
	if err := codegen.Write(out); err != nil {
		t.Fatal(err)
	}
	goRun(t, dir, "vet", "./...")
	goRun(t, dir, "test", "-count=1", "./internal/e2e")

	// The loop over the elements, whose cost TestElementLoopCost of package
	// rt measures: unique within its bound, one collector for the list, no
	// path for an element that passes, and an end when v is full.
	var routes string
	for _, file := range out.Files {
		if file.Name == codegen.RoutesFile {
			routes = regexp.MustCompile(`\b(ok|[ceik])\d+\b`).ReplaceAllString(string(file.Data), "${1}N")
		}
	}
	for _, want := range []string{
		"\tif len(x.Tags) > 0 {\n\t\trt.MaxItems(v, rt.Field(p, \"tags\"), len(x.Tags), 4)\n\t}\n" +
			"\tif len(x.Tags) <= 4 {\n\t\trt.Unique(v, rt.Field(p, \"tags\"), x.Tags)\n\t}\n" +
			"\tif len(x.Tags) <= 4 {\n\t\tcN := v.Elem()\n\t\tfor iN := range x.Tags {\n\t\t\tif v.Full() {\n\t\t\t\tbreak\n\t\t\t}\n" +
			"\t\t\trt.MinLen(cN, \"\", x.Tags[iN], 2)\n\t\t\trt.MaxLen(cN, \"\", x.Tags[iN], 5)\n\t\t\trt.Pattern(cN, \"\", x.Tags[iN], dovelaPattern1)\n" +
			"\t\t\tif cN.Len() > 0 {\n\t\t\t\tv.Take(cN, rt.Index(rt.Field(p, \"tags\"), iN))\n\t\t\t}\n\t\t}\n\t}\n",
		// A map, and a list in it: both collectors before the outer loop.
		"\tcN := v.Elem()\n\tcN := v.Elem()\n\tfor kN, eN := range x.ByDay {\n\t\tif v.Full() {\n\t\t\tbreak\n\t\t}\n\t\trt.MaxItems(cN, \"\", len(eN), 2)\n" +
			"\t\tif len(eN) <= 2 {\n\t\t\trt.Unique(cN, \"\", eN)\n\t\t}\n",
		// The elements of a list within its bound only.
		"\t\tif len(eN) <= 2 {\n\t\t\tfor iN := range eN {\n",
		// An array has all its elements: its loop needs no bound.
		"\tcN := v.Elem()\n\tfor iN := range x.Trio {\n",
		// An array is compared whole: its length is its bound.
		"\trt.Unique(v, rt.Field(p, \"codes\"), x.Codes[:])\n",
		// A list parameter whose elements may not convert.
		"\t\t\tokN := true\n", "\t\t\t\t\t} else {\n\t\t\t\t\t\tokN = false\n",
		"\t\t\tif okN {\n\t\t\t\tif len(in.IDs) <= 4 {\n\t\t\t\t\trt.Unique(v, \"id\", in.IDs)\n\t\t\t\t}\n\t\t\t\tif len(in.IDs) <= 4 {\n\t\t\t\t\tcN := v.Elem()\n",
	} {
		if !strings.Contains(routes, want) {
			t.Errorf("the routes lack:\n%s\nin:\n%s", want, routes)
		}
	}

	// The documents say the same, one level down for each level of rules.
	var m *model.Manifest
	_, m, files := analyzed(t, f)
	b := schemaNamed(t, m, "EachBody")
	prop := func(s model.Schema, name string) model.Schema {
		t.Helper()
		for _, p := range s.Properties {
			if p.Name == name {
				return p.Schema
			}
		}
		t.Fatalf("no property %s", name)
		return model.Schema{}
	}
	tags := prop(b, "tags")
	if !tags.UniqueItems || *tags.MaxItems != 4 || tags.Items == nil || *tags.Items.MinLength != 2 || *tags.Items.MaxLength != 5 || tags.Items.Pattern != "^[a-z-]+$" {
		t.Errorf("tags: %+v, items %+v", tags, tags.Items)
	}
	if p := prop(b, "prices"); *p.MaxProperties != 3 || p.AdditionalProperties == nil || *p.AdditionalProperties.ExclusiveMinimum != 0 {
		t.Errorf("prices: %+v", p)
	}
	if g := prop(b, "grid"); *g.MaxItems != 3 || *g.Items.MinItems != 3 || *g.Items.MaxItems != 3 || *g.Items.Items.Minimum != 1 || *g.Items.Items.Maximum != 9 {
		t.Errorf("grid: %+v", g)
	}
	if ids := prop(b, "ids"); ids.Items.Format != "uuid" || !ids.Items.Nullable {
		t.Errorf("ids: %+v", ids.Items)
	}
	// required on an element: it is not null.
	if o := prop(b, "owners"); o.Items.Nullable || o.Items.Pattern != "^[A-Za-z]+$" {
		t.Errorf("owners: %+v", o.Items)
	}
	if l := prop(b, "lines"); l.Items.Ref != "Line" || l.Items.Nullable {
		t.Errorf("lines: %+v", l.Items)
	}
	if d := prop(b, "by_day"); !d.AdditionalProperties.UniqueItems || *d.AdditionalProperties.MaxItems != 2 || d.AdditionalProperties.Items.Format != "date" {
		t.Errorf("by_day: %+v", d.AdditionalProperties)
	}
	if c := prop(b, "codes"); !c.UniqueItems {
		t.Errorf("codes: %+v", c)
	}
	if l := prop(prop(b, "inner"), "limits"); *l.Items.ExclusiveMaximum != 10 {
		t.Errorf("inner.limits: %+v", l.Items)
	}
	for _, ep := range m.Endpoints {
		switch ep.Path {
		case "/each":
			for _, p := range ep.Params {
				switch p.Name {
				case "id":
					if !p.Schema.UniqueItems || *p.Schema.Items.ExclusiveMinimum != 0 {
						t.Errorf("id: %+v", p.Schema)
					}
				case "day":
					if p.Schema.Items.Format != "date" {
						t.Errorf("day: %+v", p.Schema.Items)
					}
				case "X-Hosts":
					if !p.Schema.UniqueItems || p.Schema.Items.Format != "hostname" {
						t.Errorf("X-Hosts: %+v", p.Schema)
					}
				}
			}
		case "/list":
			if s := ep.Body.Schema; s == nil || !s.UniqueItems || *s.MaxItems != 3 || s.Items.Format != "uuid" {
				t.Errorf("the body of /list: %+v", ep.Body)
			}
		}
	}

	// The OpenAPI document states them with the keywords of JSON Schema.
	var doc map[string]any
	if err := json.Unmarshal([]byte(files["dovela.openapi.json"]), &doc); err != nil {
		t.Fatal(err)
	}
	props := []string{"components", "schemas", "EachBody", "properties"}
	for _, c := range []struct {
		path []string
		want any
	}{
		{[]string{"tags", "uniqueItems"}, true},
		{[]string{"tags", "items", "pattern"}, "^[a-z-]+$"},
		{[]string{"prices", "additionalProperties", "exclusiveMinimum"}, 0.0},
		{[]string{"by_day", "additionalProperties", "uniqueItems"}, true},
		{[]string{"by_day", "additionalProperties", "items", "format"}, "date"},
		{[]string{"codes", "uniqueItems"}, true},
	} {
		var got any = doc
		for _, name := range append(slices.Clone(props), c.path...) {
			object, _ := got.(map[string]any)
			got = object[name]
		}
		if got != c.want {
			t.Errorf("OpenAPI: %s is %v, want %v", strings.Join(c.path, "."), got, c.want)
		}
	}
}
