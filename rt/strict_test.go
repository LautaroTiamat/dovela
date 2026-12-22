package rt

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/internal/jsonopt"
	"github.com/LautaroTiamat/dovela/internal/lang"
)

func TestCheckJSON(t *testing.T) {
	many := func(dupAt int) string {
		var b strings.Builder
		b.WriteString("{")
		for i := range 40 {
			if i > 0 {
				b.WriteString(",")
			}
			name := "k" + strconv.Itoa(i)
			if i == dupAt {
				name = "K3"
			}
			fmt.Fprintf(&b, "%q:%d", name, i)
		}
		b.WriteString("}")
		return b.String()
	}
	for _, c := range []struct {
		in    string
		want  jsonProblem
		exact jsonProblem // with case-sensitive names
		at    int         // offset of a problem, -1 to skip
	}{
		{`{"a":1,"b":2}`, jsonOK, jsonOK, -1},
		{` {"a":[1,2,{"b":null}],"c":{"d":true,"e":false}} `, jsonOK, jsonOK, -1},
		{`{"a":1,"a":2}`, jsonDuplicate, jsonDuplicate, 7},
		{`{"role":"user","Role":"admin"}`, jsonDuplicate, jsonOK, 15},
		{`{"a":{"x":1,"x":2}}`, jsonDuplicate, jsonDuplicate, 12},
		{`{"a":{"x":1},"x":2}`, jsonOK, jsonOK, -1},
		{`[{"a":1},{"a":1}]`, jsonOK, jsonOK, -1},
		{`{"a":{"b":{"c":1}},"b":{"c":2},"c":3}`, jsonOK, jsonOK, -1},
		{`{"rol\u0065":1,"role":2}`, jsonDuplicate, jsonDuplicate, 15},
		{`{"\"":1,"\u0022":2}`, jsonDuplicate, jsonDuplicate, -1},
		{"{\"K\":1,\"\\u212a\":2}", jsonDuplicate, jsonOK, -1}, // Kelvin sign
		{"{\"ſ\":1,\"S\":2}", jsonDuplicate, jsonOK, -1},       // long s
		{"{\"ñ\":1,\"Ñ\":2}", jsonDuplicate, jsonOK, -1},
		{"{\"ñ\":1,\"n\":2}", jsonOK, jsonOK, -1},
		{many(-1), jsonOK, jsonOK, -1},
		{many(20), jsonDuplicate, jsonOK, -1}, // found by the set of a large object
		{many(5), jsonDuplicate, jsonOK, -1},
		{"\"\xff\"", jsonInvalidUTF8, jsonInvalidUTF8, 1},
		{"{\"\xc3\":1}", jsonInvalidUTF8, jsonInvalidUTF8, 2},
		{"\"\xed\xa0\x80\"", jsonInvalidUTF8, jsonInvalidUTF8, 1}, // a surrogate encoded in UTF-8
		{`{"a":"\ud800"}`, jsonInvalidUTF8, jsonInvalidUTF8, 6},
		{`{"a":"\udc00"}`, jsonInvalidUTF8, jsonInvalidUTF8, 6},
		{`{"a":"\ud800\u0041"}`, jsonInvalidUTF8, jsonInvalidUTF8, 6},
		{`{"a":"\ud800x"}`, jsonInvalidUTF8, jsonInvalidUTF8, 6},
		{`{"a":"\ud83d\ude00 ok"}`, jsonOK, jsonOK, -1},
		{"\"ok ñ 日本 😀\"", jsonOK, jsonOK, -1},
		{`{"a":1} {"a":1,"a":2}`, jsonOK, jsonOK, -1}, // trailing data is for encoding/json
		{`{"a"}`, jsonSyntax, jsonSyntax, -1},
		{`{"a":1,}`, jsonSyntax, jsonSyntax, -1},
		{`[1,]`, jsonSyntax, jsonSyntax, -1},
		{`[1}`, jsonSyntax, jsonSyntax, -1},
		{`{"a":1]`, jsonSyntax, jsonSyntax, -1},
		{`{`, jsonSyntax, jsonSyntax, -1},
		{`tru`, jsonSyntax, jsonSyntax, -1},
		{`"a\x"`, jsonSyntax, jsonSyntax, -1},
		{`"\u12"`, jsonSyntax, jsonSyntax, -1},
		{"\"a\x01\"", jsonSyntax, jsonSyntax, -1},
		{``, jsonSyntax, jsonSyntax, -1},
		{strings.Repeat("[", maxDepth+1), jsonSyntax, jsonSyntax, -1},
		{strings.Repeat("[", 500) + strings.Repeat("]", 500), jsonOK, jsonOK, -1},
	} {
		for _, exact := range []bool{false, true} {
			want := c.want
			if exact {
				want = c.exact
			}
			p, at := checkJSON([]byte(c.in), exact)
			if p != want {
				t.Errorf("checkJSON(%.60q, exact=%v) = %d, want %d", c.in, exact, p, want)
				continue
			}
			if p != jsonOK && p != jsonSyntax && c.at >= 0 && p == c.want && at != c.at {
				t.Errorf("checkJSON(%.60q) at %d, want %d", c.in, at, c.at)
			}
		}
	}
}

// The checker is pooled: a problem in one body must not leak names into the
// check of the next.
func TestCheckJSONReuse(t *testing.T) {
	for range 3 {
		if p, _ := checkJSON([]byte(`{"a":{"b":{"c":1,"c":2}}}`), false); p != jsonDuplicate {
			t.Fatalf("got %d", p)
		}
		if p, _ := checkJSON([]byte(`{"c":1,"b":2,"a":3}`), false); p != jsonOK {
			t.Fatalf("names leaked from the previous check: %d", p)
		}
	}
}

func TestCheckJSONAllocs(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts are meaningless with -race")
	}
	body := []byte(`{"customer":{"id":"c1","name":"Ana","tags":["a","b"]},"items":[{"sku":"x","qty":1},{"sku":"y","qty":2}],"note":"ñandú"}`)
	checkJSON(body, false)
	if n := testing.AllocsPerRun(100, func() { checkJSON(body, false) }); n != 0 {
		t.Errorf("checkJSON allocates %v times per call", n)
	}
}

// FuzzCheckJSON compares checkJSON with encoding/json and an independent
// reference: it never reports a syntax error in valid JSON, never reports a
// duplicate the reference does not find, never misses one it finds, and
// reports invalid strings only where they are.
func FuzzCheckJSON(f *testing.F) {
	for _, s := range []string{
		`{"a":1,"b":2}`, `{"a":1,"a":2}`, `{"role":"user","Role":"admin"}`, `{"a":{"x":1,"x":2}}`,
		`[{"a":1},{"a":1}]`, `{"rol\u0065":1,"role":2}`, "{\"K\":1,\"\\u212a\":2}", "{\"ſ\":1,\"S\":2}",
		"\"\xff\"", `{"a":"\ud800"}`, `{"a":"\ud83d\ude00"}`, `{"a":1} x`, `[1,2,`, `{"a":[{"b":1,"B":2}]}`,
		`-1.5e+10`, `"\/\b\f\n\r\t"`, `{"":1,"":2}`, `{"a":{},"b":[],"c":""}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, exact := range []bool{false, true} {
			p, at := checkJSON(data, exact)
			valid := json.Valid(data)
			if valid && p == jsonSyntax {
				t.Fatalf("valid JSON %q reported as a syntax error", data)
			}
			if p == jsonInvalidUTF8 && utf8.Valid(data) && !surrogateAt(data, at) {
				t.Fatalf("%q: invalid string reported at %d, where there is none", data, at)
			}
			if !valid || !utf8.Valid(data) {
				continue
			}
			dup, err := referenceDuplicate(data, exact)
			if err != nil {
				t.Fatalf("reference: %v", err)
			}
			switch {
			case p == jsonDuplicate && !dup:
				t.Fatalf("%q (exact=%v): duplicate reported, the reference finds none", data, exact)
			case p == jsonOK && dup:
				t.Fatalf("%q (exact=%v): duplicate missed", data, exact)
			case p == jsonOK:
				var v any
				dec := json.NewDecoder(bytes.NewReader(data))
				dec.UseNumber()
				if err := dec.Decode(&v); err != nil {
					t.Fatalf("%q accepted by checkJSON, refused by encoding/json: %v", data, err)
				}
			}
		}
	})
}

// surrogateAt reports whether data has an escaped UTF-16 surrogate at i.
func surrogateAt(data []byte, i int) bool {
	if i < 0 || i+6 > len(data) || data[i] != '\\' || data[i+1] != 'u' {
		return false
	}
	n, err := strconv.ParseUint(string(data[i+2:i+6]), 16, 16)
	return err == nil && n >= 0xD800 && n <= 0xDFFF
}

// referenceDuplicate finds duplicate names with encoding/json's tokenizer,
// comparing names with bytes.EqualFold (or exactly), pairwise.
func referenceDuplicate(data []byte, exact bool) (bool, error) {
	type level struct {
		object  bool
		wantKey bool
		names   []string
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var stack []*level
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		var top *level
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		if top != nil && top.object && top.wantKey {
			if d, ok := tok.(json.Delim); ok && d == '}' {
				stack = stack[:len(stack)-1]
				continue
			}
			name := tok.(string)
			for _, n := range top.names {
				if n == name || !exact && bytes.EqualFold([]byte(n), []byte(name)) {
					return true, nil
				}
			}
			top.names = append(top.names, name)
			top.wantKey = false
			continue
		}
		if top != nil && top.object {
			top.wantKey = true
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{':
				stack = append(stack, &level{object: true, wantKey: true})
			case '[':
				stack = append(stack, &level{})
			case ']':
				stack = stack[:len(stack)-1]
			}
		}
		if len(stack) == 0 {
			return false, nil // the first value only, as checkJSON
		}
	}
}

// DecodeJSON answers both problems with invalid_json and a detail in the
// language of the request; case-sensitive names are an option of the server.
func TestDecodeJSONStrict(t *testing.T) {
	type in struct {
		Role string            `json:"role"`
		Tags map[string]string `json:"tags"`
	}
	decode := func(ctx context.Context, body string) error {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(ctx)
		r.Header.Set("Content-Type", "application/json")
		var dst in
		return DecodeJSON(r, &dst)
	}
	detail := func(err error) string {
		fe, ok := fault.As(err)
		if !ok || !errors.Is(err, ErrInvalidJSON) {
			t.Fatalf("got %v, want invalid_json", err)
		}
		return fe.Detail()
	}
	ctx := context.Background()
	if d := detail(decode(ctx, `{"role":"user","Role":"admin"}`)); d != "duplicate name in an object at byte 15" {
		t.Errorf("detail = %q", d)
	}
	if d := detail(decode(lang.With(ctx, lang.Spanish), `{"role":"user","Role":"admin"}`)); d != "nombre duplicado en un objeto en el byte 15" {
		t.Errorf("Spanish detail = %q", d)
	}
	if d := detail(decode(ctx, "{\"role\":\"\xffadmin\"}")); d != "invalid UTF-8 or unpaired surrogate in a string at byte 9" {
		t.Errorf("detail = %q", d)
	}
	if d := detail(decode(lang.With(ctx, lang.Spanish), `{"role":"\udfff"}`)); d != "UTF-8 inválido o surrogate sin par en una cadena en el byte 9" {
		t.Errorf("Spanish detail = %q", d)
	}
	// Map keys that differ only in case need the option.
	tags := `{"tags":{"a":"1","A":"2"}}`
	if err := decode(ctx, tags); !errors.Is(err, ErrInvalidJSON) {
		t.Errorf("case-insensitive: %v", err)
	}
	exact := jsonopt.WithCaseSensitiveNames(ctx)
	if err := decode(exact, tags); err != nil {
		t.Errorf("case-sensitive: %v", err)
	}
	if err := decode(exact, `{"tags":{"a":"1","a":"2"}}`); !errors.Is(err, ErrInvalidJSON) {
		t.Errorf("case-sensitive, exact duplicate: %v", err)
	}
}

func TestPlain8(t *testing.T) {
	var b [8]byte
	for v := range 256 {
		for pos := range 8 {
			for i := range b {
				b[i] = 'a'
			}
			b[pos] = byte(v)
			want := plain[byte(v)]
			if got := plain8(binary.LittleEndian.Uint64(b[:])); got != want {
				t.Fatalf("byte %#x at %d: plain8 = %v, want %v", v, pos, got, want)
			}
		}
	}
}
