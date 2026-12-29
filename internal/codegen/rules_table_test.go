package codegen_test

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/openapi"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// ruleRow is one type with rules of v1.3.0, the keywords that the documents
// must state for it, and values that the service accepts and refuses.
type ruleRow struct {
	typ, tag string
	// keys are the keywords of the OpenAPI schema that the rules give, as
	// "keyword=value" (the schema may have others, of the type).
	keys []string
	// valid is a JSON value that passes; accept are others.
	valid  string
	accept []string
	// refuse are JSON values with the rule that refuses each.
	refuse [][2]string
	// looser are the refused values that the schema accepts, each for a
	// reason that docs/VALIDATION.md states.
	looser []string
	// bodyOnly leaves the parameters out.
	bodyOnly bool
}

const tableUUID = `"123e4567-e89b-12d3-a456-426614174000"`

var ruleRows = []ruleRow{
	{typ: "string", tag: "uuid", keys: []string{"format=uuid"}, valid: tableUUID, accept: []string{`"123E4567-E89B-12D3-A456-426614174000"`, `"00000000-0000-0000-0000-000000000000"`},
		refuse: [][2]string{{`"x"`, "uuid"}, {`"123e4567e89b12d3a456426614174000"`, "uuid"}, {`"{123e4567-e89b-12d3-a456-426614174000}"`, "uuid"}, {`"123e4567-e89b-12d3-a456-42661417400g"`, "uuid"}}},
	{typ: "string", tag: "date", keys: []string{"format=date"}, valid: `"2024-02-29"`, accept: []string{`"0000-01-01"`, `"9999-12-31"`},
		refuse: [][2]string{{`"2023-02-29"`, "date"}, {`"2024-01-05T00:00:00Z"`, "date"}, {`"2024-1-5"`, "date"}, {`"2024-13-01"`, "date"}}},
	// The rule ip has no format: JSON Schema names each family, not both.
	{typ: "string", tag: "ip", valid: `"192.0.2.1"`, accept: []string{`"::1"`, `"::ffff:192.0.2.1"`, `"2001:DB8::a"`},
		refuse: [][2]string{{`"x"`, "ip"}, {`"fe80::1%eth0"`, "ip"}, {`"01.2.3.4"`, "ip"}, {`"[::1]"`, "ip"}}, looser: []string{`"x"`, `"fe80::1%eth0"`, `"01.2.3.4"`, `"[::1]"`}},
	{typ: "string", tag: "ipv4", keys: []string{"format=ipv4"}, valid: `"192.0.2.1"`, accept: []string{`"0.0.0.0"`, `"255.255.255.255"`},
		refuse: [][2]string{{`"::1"`, "ipv4"}, {`"01.2.3.4"`, "ipv4"}, {`"1.2.3"`, "ipv4"}, {`"::ffff:192.0.2.1"`, "ipv4"}, {`"256.0.0.1"`, "ipv4"}}},
	{typ: "string", tag: "ipv6", keys: []string{"format=ipv6"}, valid: `"2001:db8::1"`, accept: []string{`"::1"`, `"::ffff:192.0.2.1"`, `"2001:DB8::A"`},
		refuse: [][2]string{{`"192.0.2.1"`, "ipv6"}, {`"fe80::1%eth0"`, "ipv6"}, {`"[::1]"`, "ipv6"}, {`"1::2::3"`, "ipv6"}}},
	// A name whose last label is a number is a host name for JSON Schema,
	// and the rule refuses it, since a client reads it as an address.
	{typ: "string", tag: "hostname", keys: []string{"format=hostname"}, valid: `"example.com"`, accept: []string{`"xn--bcher-kva.example"`, `"A.b-c.D"`, `"1.2.3.a"`},
		refuse: [][2]string{{`"a_b"`, "hostname"}, {`"example.com."`, "hostname"}, {`"-a.example"`, "hostname"}, {`"bücher.example"`, "hostname"}, {`"127.0.0.1"`, "hostname"}, {`"a.123"`, "hostname"}, {`"0x7f.1"`, "hostname"}},
		looser: []string{`"127.0.0.1"`, `"a.123"`, `"0x7f.1"`}},
	{typ: "string", tag: "alpha", keys: []string{"pattern=^[A-Za-z]+$"}, valid: `"abc"`, accept: []string{`"Z"`}, refuse: [][2]string{{`"a1"`, "alpha"}, {`"a b"`, "alpha"}, {`"é"`, "alpha"}}},
	{typ: "string", tag: "alnum", keys: []string{"pattern=^[A-Za-z0-9]+$"}, valid: `"a1"`, accept: []string{`"0"`}, refuse: [][2]string{{`"a-1"`, "alnum"}, {`"a b"`, "alnum"}}},
	// A pattern rule is the pattern of the schema, and both rules are checked.
	{typ: "string", tag: "alpha,pattern=^[a-c]+$", keys: []string{"pattern=^[a-c]+$"}, valid: `"abc"`, refuse: [][2]string{{`"abd"`, "pattern"}, {`"ab1"`, "alpha"}}},
	// maxLength counts characters, so it admits what maxutf16 refuses for
	// its characters of two code units.
	{typ: "string", tag: "maxutf16=4", keys: []string{"maxLength=4"}, valid: `"abcd"`, accept: []string{`"😀😀"`, `"ñ日"`},
		refuse: [][2]string{{`"abcde"`, "maxutf16"}, {`"😀😀a"`, "maxutf16"}, {`"😀😀😀"`, "maxutf16"}}, looser: []string{`"😀😀a"`, `"😀😀😀"`}},
	{typ: "string", tag: "max=3,maxutf16=10", keys: []string{"maxLength=3"}, valid: `"abc"`, accept: []string{`"😀😀😀"`}, refuse: [][2]string{{`"abcd"`, "max"}}},
	{typ: "string", tag: "maxutf16=2,max=5", keys: []string{"maxLength=2"}, valid: `"ab"`, accept: []string{`"😀"`}, refuse: [][2]string{{`"abc"`, "maxutf16"}, {`"😀a"`, "maxutf16"}}, looser: []string{`"😀a"`}},
	{typ: "string", tag: "min=2,maxutf16=4,alnum", keys: []string{"minLength=2", "maxLength=4", "pattern=^[A-Za-z0-9]+$"}, valid: `"ab1"`,
		refuse: [][2]string{{`"a"`, "min"}, {`"abcde"`, "maxutf16"}, {`"a-b"`, "alnum"}}},
	{typ: "Word", tag: "uuid", keys: []string{"format=uuid"}, valid: tableUUID, refuse: [][2]string{{`"x"`, "uuid"}}},
	{typ: "Word", tag: "hostname,maxutf16=8", keys: []string{"format=hostname", "maxLength=8"}, valid: `"a.b"`, refuse: [][2]string{{`"a_b"`, "hostname"}, {`"abcde.fgh"`, "maxutf16"}}},
	{typ: "int", tag: "gt=0", keys: []string{"exclusiveMinimum=0"}, valid: "1", accept: []string{"100"}, refuse: [][2]string{{"0", "gt"}, {"-1", "gt"}}},
	{typ: "int", tag: "gt=0,lt=10", keys: []string{"exclusiveMinimum=0", "exclusiveMaximum=10"}, valid: "1", accept: []string{"9"}, refuse: [][2]string{{"0", "gt"}, {"10", "lt"}, {"11", "lt"}}},
	{typ: "float64", tag: "lt=1.5", keys: []string{"exclusiveMaximum=1.5"}, valid: "1.25", accept: []string{"-3", "0"}, refuse: [][2]string{{"1.5", "lt"}, {"2", "lt"}}},
	{typ: "float32", tag: "gt=-0.5,lt=0.5", keys: []string{"exclusiveMinimum=-0.5", "exclusiveMaximum=0.5"}, valid: "0.25", accept: []string{"0", "-0.25"}, refuse: [][2]string{{"-0.5", "gt"}, {"0.5", "lt"}}},
	{typ: "uint16", tag: "gt=1", keys: []string{"exclusiveMinimum=1"}, valid: "2", accept: []string{"65535"}, refuse: [][2]string{{"1", "gt"}, {"0", "gt"}}},
	{typ: "int64", tag: "min=1,lt=5", keys: []string{"minimum=1", "exclusiveMaximum=5"}, valid: "1", accept: []string{"4"}, refuse: [][2]string{{"0", "min"}, {"5", "lt"}}},
	{typ: "int8", tag: "gt=-128,max=7", keys: []string{"exclusiveMinimum=-128", "maximum=7"}, valid: "7", accept: []string{"-127"}, refuse: [][2]string{{"-128", "gt"}, {"8", "max"}}},
	{typ: "Count", tag: "gt=2", keys: []string{"exclusiveMinimum=2"}, valid: "3", refuse: [][2]string{{"2", "gt"}}},
	// required: the empty value is reported once, as required.
	{typ: "string", tag: "required,uuid", keys: []string{"format=uuid"}, valid: tableUUID, refuse: [][2]string{{`""`, "required"}, {`"x"`, "uuid"}}, bodyOnly: true},
	{typ: "int", tag: "required,gt=1", keys: []string{"exclusiveMinimum=1"}, valid: "2", refuse: [][2]string{{"0", "required"}, {"1", "gt"}}, bodyOnly: true},
	{typ: "*string", tag: "hostname", keys: []string{"format=hostname"}, valid: `"a.example"`, accept: []string{"null"}, refuse: [][2]string{{`"a..b"`, "hostname"}, {`""`, "hostname"}}, bodyOnly: true},
	{typ: "*int", tag: "required,gt=0", keys: []string{"exclusiveMinimum=0"}, valid: "5", refuse: [][2]string{{"null", "required"}, {"0", "gt"}}, bodyOnly: true},
}

// tableKeywords are the keywords of a schema that state a rule.
var tableKeywords = []string{"format", "pattern", "minLength", "maxLength", "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum"}

// tableFormats are the formats that state a rule, each with what JSON Schema
// says it accepts, written apart from the rules of package rt.
var tableFormats = map[string]func(s string) bool{
	"uuid": regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`).MatchString,
	"date": func(s string) bool { _, err := time.Parse(time.DateOnly, s); return err == nil },
	"ipv4": func(s string) bool { a, err := netip.ParseAddr(s); return err == nil && a.Is4() },
	"ipv6": func(s string) bool { a, err := netip.ParseAddr(s); return err == nil && a.Is6() && a.Zone() == "" },
	"hostname": func(s string) bool {
		label := regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
		for _, l := range strings.Split(s, ".") {
			if !label.MatchString(l) {
				return false
			}
		}
		return len(s) <= 253
	},
}

// schemaAccepts reports whether the JSON value is valid against the OpenAPI
// schema s, for the keywords that state a rule.
func schemaAccepts(t *testing.T, s map[string]any, value string) bool {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(value), &v); err != nil {
		t.Fatalf("%s: %v", value, err)
	}
	typeNames := func() []string {
		switch x := s["type"].(type) {
		case string:
			return []string{x}
		case []any:
			var out []string
			for _, n := range x {
				out = append(out, n.(string))
			}
			return out
		}
		return nil
	}()
	limit := func(key string) (float64, bool) { f, ok := s[key].(float64); return f, ok }
	switch x := v.(type) {
	case nil:
		return slices.Contains(typeNames, "null")
	case string:
		if !slices.Contains(typeNames, "string") {
			return false
		}
		n := float64(utf8.RuneCountInString(x))
		if min, ok := limit("minLength"); ok && n < min {
			return false
		}
		if max, ok := limit("maxLength"); ok && n > max {
			return false
		}
		if p, ok := s["pattern"].(string); ok && !regexp.MustCompile(p).MatchString(x) {
			return false
		}
		if f, ok := s["format"].(string); ok && tableFormats[f] != nil && !tableFormats[f](x) {
			return false
		}
		return true
	case float64:
		if !slices.Contains(typeNames, "number") && !(slices.Contains(typeNames, "integer") && x == float64(int64(x))) {
			return false
		}
		if min, ok := limit("minimum"); ok && x < min {
			return false
		}
		if max, ok := limit("maximum"); ok && x > max {
			return false
		}
		if min, ok := limit("exclusiveMinimum"); ok && x <= min {
			return false
		}
		if max, ok := limit("exclusiveMaximum"); ok && x >= max {
			return false
		}
		return true
	}
	t.Fatalf("a value of another type: %s", value)
	return false
}

// keywordsOf returns the keywords of the OpenAPI schema s that state a rule,
// as sorted "keyword=value".
func keywordsOf(s map[string]any) []string {
	var out []string
	for _, k := range tableKeywords {
		v, ok := s[k]
		if !ok {
			continue
		}
		if f, isString := v.(string); k == "format" && isString && tableFormats[f] == nil {
			continue // int64, double: the format of the type
		}
		out = append(out, fmt.Sprintf("%s=%v", k, v))
	}
	sort.Strings(out)
	return out
}

// modelKeywords is keywordsOf for a schema of the manifest.
func modelKeywords(s model.Schema) []string {
	var out []string
	add := func(k string, v any) { out = append(out, fmt.Sprintf("%s=%v", k, v)) }
	if tableFormats[s.Format] != nil {
		add("format", s.Format)
	}
	if s.Pattern != "" {
		add("pattern", s.Pattern)
	}
	if s.MinLength != nil {
		add("minLength", *s.MinLength)
	}
	if s.MaxLength != nil {
		add("maxLength", *s.MaxLength)
	}
	if s.Minimum != nil {
		add("minimum", *s.Minimum)
	}
	if s.Maximum != nil {
		add("maximum", *s.Maximum)
	}
	if s.ExclusiveMinimum != nil {
		add("exclusiveMinimum", *s.ExclusiveMinimum)
	}
	if s.ExclusiveMaximum != nil {
		add("exclusiveMaximum", *s.ExclusiveMaximum)
	}
	sort.Strings(out)
	return out
}

// TestRulesSayWhatTheyCheck walks every rule of v1.3.0 through every place
// that takes it: a field of a body, an element of a list, a value of a map, a
// parameter and an element of a list parameter. For each place it compares the
// three things that are built apart from the tag: the schema of the manifest,
// the schema of the OpenAPI document and the generated validation, which runs
// on values that it must accept and refuse.
//
// What the service accepts is valid against the schema that documents it, and
// what it refuses is not, but for the differences that docs/VALIDATION.md
// states, which the rows name one by one (looser).
func TestRulesSayWhatTheyCheck(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()

	// The places of a row: the name of the member or of the parameter, the
	// path of the value in a problem, and how its JSON value is sent.
	type place struct {
		name, path string
		param      bool
		wrap       func(v string) string
		schema     func(doc map[string]any) map[string]any
	}
	props := func(doc map[string]any) map[string]any {
		return doc["components"].(map[string]any)["schemas"].(map[string]any)["TableBody"].(map[string]any)["properties"].(map[string]any)
	}
	params := func(doc map[string]any, name string) map[string]any {
		op := doc["paths"].(map[string]any)["/table"].(map[string]any)["post"].(map[string]any)
		for _, p := range op["parameters"].([]any) {
			if p := p.(map[string]any); p["name"] == name {
				return p["schema"].(map[string]any)
			}
		}
		t.Fatalf("no parameter %s", name)
		return nil
	}
	places := func(i int, r ruleRow) []place {
		n := strconv.Itoa(i)
		out := []place{
			{name: "f" + n, path: "f" + n, wrap: func(v string) string { return v },
				schema: func(doc map[string]any) map[string]any { return props(doc)["f"+n].(map[string]any) }},
			{name: "l" + n, path: "l" + n + "[1]", wrap: func(v string) string { return "[" + r.valid + "," + v + "]" },
				schema: func(doc map[string]any) map[string]any {
					return props(doc)["l"+n].(map[string]any)["items"].(map[string]any)
				}},
			{name: "m" + n, path: "m" + n + "[k]", wrap: func(v string) string { return `{"k":` + v + "}" },
				schema: func(doc map[string]any) map[string]any {
					return props(doc)["m"+n].(map[string]any)["additionalProperties"].(map[string]any)
				}},
			{name: "g" + n, path: "g" + n + "[0][k][0]", wrap: func(v string) string { return `[{"k":[` + v + "]}]" },
				schema: func(doc map[string]any) map[string]any {
					return props(doc)["g"+n].(map[string]any)["items"].(map[string]any)["additionalProperties"].(map[string]any)["items"].(map[string]any)
				}},
		}
		if !r.bodyOnly {
			out = append(out,
				place{name: "q" + n, path: "q" + n, param: true, schema: func(doc map[string]any) map[string]any { return params(doc, "q"+n) }},
				place{name: "p" + n, path: "p" + n + "[0]", param: true, schema: func(doc map[string]any) map[string]any { return params(doc, "p"+n)["items"].(map[string]any) }},
			)
		}
		return out
	}

	var body, input strings.Builder
	for i, r := range ruleRows {
		fmt.Fprintf(&body, "\t// F%d is documented.\n\tF%d %s `json:\"f%d\" validate:%q`\n", i, i, r.typ, i, r.tag)
		fmt.Fprintf(&body, "\t// L%d is documented.\n\tL%d []%s `json:\"l%d\" validate:%q`\n", i, i, r.typ, i, "each,"+r.tag)
		fmt.Fprintf(&body, "\t// M%d is documented.\n\tM%d map[string]%s `json:\"m%d\" validate:%q`\n", i, i, r.typ, i, "max=2,each,"+r.tag)
		fmt.Fprintf(&body, "\t// G%d is documented.\n\tG%d []map[string][]%s `json:\"g%d\" validate:%q`\n", i, i, r.typ, i, "each,each,max=3,each,"+r.tag)
		if r.bodyOnly {
			continue
		}
		fmt.Fprintf(&input, "\t// Q%d is documented.\n\tQ%d %s `query:\"q%d\" validate:%q`\n", i, i, r.typ, i, r.tag)
		fmt.Fprintf(&input, "\t// P%d is documented.\n\tP%d []%s `query:\"p%d\" validate:%q`\n", i, i, r.typ, i, "each,"+r.tag)
	}
	f := testmod.Base()
	f["internal/rest/table.go"] = "package rest\n\nimport \"context\"\n\n// Word is a named string.\ntype Word string\n\n// Count is a named number.\ntype Count int32\n\n" +
		"// TableBody has a field for every rule.\ntype TableBody struct {\n" + body.String() + "}\n\n" +
		"// TableInput has a parameter for every rule.\ntype TableInput struct {\n\t// Body of it.\n\tBody TableBody `body:\"\"`\n" + input.String() + "}\n\n" +
		"// PutTable checks them.\n//\n//dovela:route POST /table\nfunc (h *NoteHandler) PutTable(ctx context.Context, in TableInput) error { return nil }\n"

	// One request for each value in each place; everything else is valid.
	raw := func(v string) string {
		var s string
		if json.Unmarshal([]byte(v), &s) == nil {
			return s
		}
		return v
	}
	request := func(at string, value string) (target, payload, header string) {
		members := map[string]json.RawMessage{}
		query := url.Values{}
		for i, r := range ruleRows {
			for _, p := range places(i, r) {
				v := r.valid
				if p.name == at {
					v = value
				}
				switch {
				case p.param:
					query.Set(p.name, raw(v))
				default:
					members[p.name] = json.RawMessage(p.wrap(v))
				}
			}
		}
		data, err := json.Marshal(members)
		if err != nil {
			t.Fatal(err)
		}
		return "/table?" + query.Encode(), string(data), header
	}
	var cases []string
	add := func(at, value, want string) {
		target, payload, header := request(at, value)
		cases = append(cases, fmt.Sprintf("{%q, %q, %q, %q, %q}", "POST", target, payload, header, want))
	}
	add("", "", "204")
	for i, r := range ruleRows {
		for _, p := range places(i, r) {
			for _, v := range r.accept {
				add(p.name, v, "204")
			}
			for _, bad := range r.refuse {
				rule := bad[1]
				if p.name == "f"+strconv.Itoa(i) && bad[0] == `""` && rule != "required" && !strings.HasPrefix(r.typ, "*") {
					// The rules of a field skip an empty string that is not
					// required; an element or a pointer that is present has it.
					add(p.name, bad[0], "204")
					continue
				}
				add(p.name, bad[0], "400 "+p.path+":"+rule)
			}
		}
	}
	withEachRequests(f, cases...)

	dir, m, _ := analyzed(t, f)
	out := generate(t, dir)
	if err := codegen.Write(out); err != nil {
		t.Fatal(err)
	}
	goRun(t, dir, "vet", "./...")
	goRun(t, dir, "test", "-count=1", "./internal/e2e")

	// The documents.
	spec, err := openapi.Generate(m)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatal(err)
	}
	tableBody := schemaNamed(t, m, "TableBody")
	for i, r := range ruleRows {
		want := slices.Clone(r.keys)
		sort.Strings(want)
		var first []string
		for j, p := range places(i, r) {
			s := p.schema(doc)
			got := keywordsOf(s)
			for _, k := range want {
				if !slices.Contains(got, k) {
					t.Errorf("%s %q, %s: the OpenAPI schema lacks %s: %v", r.typ, r.tag, p.name, k, got)
				}
			}
			if len(want) == 0 && slices.ContainsFunc(got, func(k string) bool { return strings.HasPrefix(k, "format=") || strings.HasPrefix(k, "pattern=") }) {
				t.Errorf("%s %q, %s: the OpenAPI schema has %v", r.typ, r.tag, p.name, got)
			}
			// The same in every place.
			if j == 0 {
				first = got
			} else if !slices.Equal(got, first) {
				t.Errorf("%s %q: %s has %v, and the field has %v", r.typ, r.tag, p.name, got, first)
			}
			// What the service accepts is valid for the schema, and what it
			// refuses is not, but for the values that the row names.
			for _, v := range append([]string{r.valid}, r.accept...) {
				if !schemaAccepts(t, s, v) {
					t.Errorf("%s %q, %s: the service accepts %s and the schema does not: %v", r.typ, r.tag, p.name, v, s)
				}
			}
			for _, bad := range r.refuse {
				if bad[1] == "required" {
					continue // null and the empty value: not a keyword of the value
				}
				if got, loose := schemaAccepts(t, s, bad[0]), slices.Contains(r.looser, bad[0]); got != loose {
					t.Errorf("%s %q, %s: the service refuses %s, and the schema accepts it = %v, want %v", r.typ, r.tag, p.name, bad[0], got, loose)
				}
			}
		}
		// The manifest says what the OpenAPI document says.
		for _, p := range tableBody.Properties {
			if p.Name == "f"+strconv.Itoa(i) {
				if got := modelKeywords(p.Schema); !slices.Equal(got, first) {
					t.Errorf("%s %q: the manifest has %v, and the OpenAPI document %v", r.typ, r.tag, got, first)
				}
			}
			if p.Name == "l"+strconv.Itoa(i) {
				if got := modelKeywords(*p.Schema.Items); !slices.Equal(got, first) {
					t.Errorf("%s %q: the manifest has %v for an element, and the OpenAPI document %v", r.typ, r.tag, got, first)
				}
			}
		}
	}
}
