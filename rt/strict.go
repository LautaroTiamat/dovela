package rt

import (
	"bytes"
	"encoding/binary"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Strict JSON: what encoding/json accepts silently but other parsers read
// differently. A body that one component (a gateway, a signature check, an
// audit log, another service) reads one way and the handler another is the
// root of parser-differential attacks, so DecodeJSON refuses:
//
//   - duplicate names in an object, at any depth. encoding/json keeps the last
//     one, other parsers the first. Names are compared after unescaping and
//     case-insensitively, as encoding/json matches them to struct fields:
//     {"role":"user","Role":"admin"} sets Role to "admin".
//   - invalid UTF-8 and unpaired surrogate escapes ("\ud800") in strings,
//     which encoding/json silently replaces with U+FFFD (RFC 7493, I-JSON).
//
// checkJSON runs before encoding/json, in a single pass over the bytes, and
// only looks for these two problems: it stops at the first syntax error and
// leaves its report to encoding/json, so error messages do not change.

// jsonProblem is what checkJSON found.
type jsonProblem uint8

const (
	jsonOK jsonProblem = iota
	jsonDuplicate
	jsonInvalidUTF8
	jsonSyntax // reported by encoding/json
)

const (
	// linearKeys is how many names of one object are compared one by one;
	// a larger object switches to a set, so a huge object stays linear.
	linearKeys = 16
	// maxDepth matches the nesting limit of encoding/json; deeper input is
	// left to encoding/json to refuse.
	maxDepth = 10000
	// maxPooledKeys bounds the buffers kept for reuse between requests.
	maxPooledKeys   = 64 << 10
	maxPooledFrames = 1 << 10
)

// frame is an open array or object.
type frame struct {
	object  bool
	first   int // index in checker.spans of the object's first name
	keysLen int // len(checker.keys) when the object opened
	set     map[string]struct{}
}

type span struct{ start, end int }

// checker holds the state of checkJSON; it is pooled so a check allocates
// nothing for objects of up to linearKeys names.
type checker struct {
	data  []byte
	i     int
	stack []frame
	keys  []byte // folded names of the open objects, back to back
	spans []span // one per name in keys
	sets  []map[string]struct{}
	errAt int  // offset of the problem
	exact bool // compare names case-sensitively
}

var checkers = sync.Pool{New: func() any { return new(checker) }}

// checkJSON reports the first duplicate name or invalid string in the JSON
// value at the start of data, and its byte offset.
// With caseSensitive, names that differ only in case are not duplicates.
func checkJSON(data []byte, caseSensitive bool) (jsonProblem, int) {
	c := checkers.Get().(*checker)
	c.data, c.i, c.errAt, c.exact = data, 0, 0, caseSensitive
	p := c.value()
	at := c.errAt
	c.reset()
	checkers.Put(c)
	return p, at
}

func (c *checker) reset() {
	for _, f := range c.stack {
		if f.set != nil {
			clear(f.set)
			c.sets = append(c.sets, f.set)
		}
	}
	c.data, c.stack, c.spans, c.keys = nil, c.stack[:0], c.spans[:0], c.keys[:0]
	if cap(c.keys) > maxPooledKeys || cap(c.stack) > maxPooledFrames {
		c.keys, c.spans, c.sets, c.stack = nil, nil, nil, nil
	}
}

func (c *checker) ws() {
	data, i := c.data, c.i
	for i < len(data) && (data[i] == ' ' || data[i] == '\n' || data[i] == '\t' || data[i] == '\r') {
		i++
	}
	c.i = i
}

// value checks one value and, iteratively, everything nested in it.
func (c *checker) value() jsonProblem {
	c.ws()
	for {
		// A value starts at c.i.
		if c.i >= len(c.data) {
			return jsonSyntax
		}
		switch b := c.data[c.i]; {
		case b == '{':
			if len(c.stack) >= maxDepth {
				return jsonSyntax
			}
			c.i++
			c.stack = append(c.stack, frame{object: true, first: len(c.spans), keysLen: len(c.keys)})
			c.ws()
			if c.i < len(c.data) && c.data[c.i] == '}' {
				c.i++
				c.pop()
				break
			}
			if p := c.name(); p != jsonOK {
				return p
			}
			continue
		case b == '[':
			if len(c.stack) >= maxDepth {
				return jsonSyntax
			}
			c.i++
			c.stack = append(c.stack, frame{})
			c.ws()
			if c.i < len(c.data) && c.data[c.i] == ']' {
				c.i++
				c.pop()
				break
			}
			continue
		case b == '"':
			if p := c.str(false); p != jsonOK {
				return p
			}
		case b == 't':
			if !c.literal("true") {
				return jsonSyntax
			}
		case b == 'f':
			if !c.literal("false") {
				return jsonSyntax
			}
		case b == 'n':
			if !c.literal("null") {
				return jsonSyntax
			}
		case b == '-' || b >= '0' && b <= '9':
			// encoding/json checks the grammar of numbers.
			data, i := c.data, c.i+1
			for i < len(data) && (data[i] >= '0' && data[i] <= '9' || data[i] == '.' || data[i] == 'e' || data[i] == 'E' || data[i] == '+' || data[i] == '-') {
				i++
			}
			c.i = i
		default:
			return jsonSyntax
		}

		// After a value: close the containers it ends, or move to the next
		// element or name.
		for {
			c.ws()
			if len(c.stack) == 0 {
				return jsonOK // trailing data is for encoding/json
			}
			if c.i >= len(c.data) {
				return jsonSyntax
			}
			top := &c.stack[len(c.stack)-1]
			switch c.data[c.i] {
			case ',':
				c.i++
				c.ws()
				if top.object {
					if p := c.name(); p != jsonOK {
						return p
					}
				}
			case '}':
				if !top.object {
					return jsonSyntax
				}
				c.i++
				c.pop()
				continue
			case ']':
				if top.object {
					return jsonSyntax
				}
				c.i++
				c.pop()
				continue
			default:
				return jsonSyntax
			}
			break
		}
	}
}

func (c *checker) literal(s string) bool {
	if len(c.data)-c.i < len(s) || string(c.data[c.i:c.i+len(s)]) != s {
		return false
	}
	c.i += len(s)
	return true
}

// pop closes the innermost container, forgetting the names of an object.
func (c *checker) pop() {
	f := c.stack[len(c.stack)-1]
	c.stack = c.stack[:len(c.stack)-1]
	if f.object {
		c.spans, c.keys = c.spans[:f.first], c.keys[:f.keysLen]
		if f.set != nil {
			clear(f.set)
			c.sets = append(c.sets, f.set)
		}
	}
}

// name checks the name of an object member and the colon after it, leaving
// c.i at the start of the member's value.
func (c *checker) name() jsonProblem {
	if c.i >= len(c.data) || c.data[c.i] != '"' {
		return jsonSyntax
	}
	start, at := len(c.keys), c.i
	if p := c.str(true); p != jsonOK {
		return p
	}
	f := &c.stack[len(c.stack)-1]
	key := c.keys[start:]
	if f.set == nil {
		for _, s := range c.spans[f.first:] {
			if bytes.Equal(c.keys[s.start:s.end], key) {
				c.errAt = at
				return jsonDuplicate
			}
		}
		c.spans = append(c.spans, span{start, len(c.keys)})
		if len(c.spans)-f.first > linearKeys {
			f.set = c.newSet()
			for _, s := range c.spans[f.first:] {
				f.set[string(c.keys[s.start:s.end])] = struct{}{}
			}
		}
	} else {
		if _, dup := f.set[string(key)]; dup {
			c.errAt = at
			return jsonDuplicate
		}
		f.set[string(key)] = struct{}{}
		// The set has the name; its bytes are not needed any more.
		c.keys = c.keys[:start]
	}
	c.ws()
	if c.i >= len(c.data) || c.data[c.i] != ':' {
		return jsonSyntax
	}
	c.i++
	c.ws()
	return jsonOK
}

func (c *checker) newSet() map[string]struct{} {
	if n := len(c.sets); n > 0 {
		m := c.sets[n-1]
		c.sets = c.sets[:n-1]
		return m
	}
	return make(map[string]struct{}, 2*linearKeys)
}

// str checks the string at c.i (which is '"') and moves past it. For a
// name, it appends the name to c.keys unescaped and, unless c.exact,
// case-folded.
func (c *checker) str(name bool) jsonProblem {
	c.i++
	fold := name && !c.exact
	for c.i < len(c.data) {
		// Take plain ASCII at once: most of a body.
		data, i := c.data, c.i
		for i+8 <= len(data) && plain8(binary.LittleEndian.Uint64(data[i:])) {
			i += 8
		}
		for i < len(data) && plain[data[i]] {
			i++
		}
		if name {
			n := len(c.keys)
			c.keys = append(c.keys, data[c.i:i]...)
			if fold {
				for j, b := range c.keys[n:] {
					if 'a' <= b && b <= 'z' {
						c.keys[n+j] = b - ('a' - 'A')
					}
				}
			}
		}
		if c.i = i; i == len(data) {
			break
		}
		b := data[i]
		switch {
		case b == '"':
			c.i++
			return jsonOK
		case b < 0x20:
			return jsonSyntax
		case b == '\\':
			r, p := c.escape()
			if p != jsonOK {
				return p
			}
			switch {
			case fold:
				c.keys = appendFolded(c.keys, r)
			case name:
				c.keys = utf8.AppendRune(c.keys, r)
			}
		default: // non-ASCII
			r, n := utf8.DecodeRune(c.data[c.i:])
			if r == utf8.RuneError && n == 1 {
				c.errAt = c.i
				return jsonInvalidUTF8
			}
			switch {
			case fold:
				c.keys = appendFolded(c.keys, r)
			case name:
				c.keys = append(c.keys, c.data[c.i:c.i+n]...)
			}
			c.i += n
		}
	}
	return jsonSyntax
}

// escape decodes the escape sequence at c.i and moves past it.
func (c *checker) escape() (rune, jsonProblem) {
	at := c.i
	if c.i+1 >= len(c.data) {
		return 0, jsonSyntax
	}
	e := c.data[c.i+1]
	c.i += 2
	switch e {
	case '"', '\\', '/':
		return rune(e), jsonOK
	case 'b':
		return '\b', jsonOK
	case 'f':
		return '\f', jsonOK
	case 'n':
		return '\n', jsonOK
	case 'r':
		return '\r', jsonOK
	case 't':
		return '\t', jsonOK
	case 'u':
	default:
		return 0, jsonSyntax
	}
	r, ok := c.hex4()
	if !ok {
		return 0, jsonSyntax
	}
	if !utf16Surrogate(r) {
		return r, jsonOK
	}
	// A high surrogate must be followed by an escaped low one.
	if r < 0xDC00 && c.i+1 < len(c.data) && c.data[c.i] == '\\' && c.data[c.i+1] == 'u' {
		c.i += 2
		lo, ok := c.hex4()
		if !ok {
			return 0, jsonSyntax
		}
		if lo >= 0xDC00 && lo <= 0xDFFF {
			return (r-0xD800)<<10 | (lo - 0xDC00) + 0x10000, jsonOK
		}
	}
	c.errAt = at
	return 0, jsonInvalidUTF8
}

// plain marks the bytes a string holds as they are: printable ASCII other
// than the quote and the backslash.
var plain = func() (t [256]bool) {
	for b := 0x20; b < utf8.RuneSelf; b++ {
		t[b] = b != '"' && b != '\\'
	}
	return t
}()

// plain8 reports whether the 8 bytes packed in x are all plain, testing
// them at once: no byte has its high bit set (non-ASCII), is below 0x20, or
// equals the quote or the backslash.
func plain8(x uint64) bool {
	const lsb, msb = 0x0101010101010101, 0x8080808080808080
	ctl := (x - lsb*0x20) &^ x
	q := x ^ (lsb * '"')
	q = (q - lsb) &^ q
	bs := x ^ (lsb * '\\')
	bs = (bs - lsb) &^ bs
	return (x|ctl|q|bs)&msb == 0
}

func utf16Surrogate(r rune) bool { return r >= 0xD800 && r <= 0xDFFF }

func (c *checker) hex4() (rune, bool) {
	if c.i+4 > len(c.data) {
		return 0, false
	}
	var r rune
	for _, h := range c.data[c.i : c.i+4] {
		switch {
		case h >= '0' && h <= '9':
			h -= '0'
		case h >= 'a' && h <= 'f':
			h -= 'a' - 10
		case h >= 'A' && h <= 'F':
			h -= 'A' - 10
		default:
			return 0, false
		}
		r = r<<4 | rune(h)
	}
	c.i += 4
	return r, true
}

// appendFolded appends r folded as encoding/json folds field names: ASCII
// letters in upper case, any other rune as the smallest rune of its case
// folding orbit (so "K", "k" and the Kelvin sign are one name).
func appendFolded(b []byte, r rune) []byte {
	if r < utf8.RuneSelf {
		if 'a' <= r && r <= 'z' {
			r -= 'a' - 'A'
		}
		return append(b, byte(r))
	}
	for {
		r2 := unicode.SimpleFold(r)
		if r2 <= r {
			r = r2
			break
		}
		r = r2
	}
	return utf8.AppendRune(b, r)
}
