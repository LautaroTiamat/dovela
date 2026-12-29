package rt

import (
	"encoding"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/LautaroTiamat/dovela/internal/lang"
)

// Helpers of the parameter forms that came with generation 4: types that read
// themselves from text, dates without a time, and lists sent in one value.

// maxTextParam is the longest value, in bytes, that ParseText gives to a
// type. The cost of an UnmarshalText that the application or a library wrote
// is not known: big.Int takes a second for a megabyte of digits. Identifiers,
// addresses, decimals and dates are far shorter.
const maxTextParam = 1024

// ParseText reads raw into dst with its UnmarshalText, recording a violation
// (rule "type") if the method fails. Generated code calls it for a parameter
// whose type is neither a basic type nor time.Time.
//
// The method gets a copy of raw, as it is: spaces are not removed. A value
// longer than 1024 bytes is refused before the method runs. The error of the
// method is neither sent to the client nor logged, since it may quote the
// value. A panic of the method is a refused value too: the request is answered
// as invalid input, and the first panic for each type is logged at ERROR, once,
// with the name of the type and nothing of the value or of the panic.
func ParseText(v *Violations, field, raw string, dst encoding.TextUnmarshaler) (ok bool) {
	if len(raw) > maxTextParam {
		v.Add(field, "type", v.msg(lang.TypeText))
		return false
	}
	defer func() {
		if recover() != nil {
			reportTextPanic(dst)
			v.Add(field, "type", v.msg(lang.TypeText))
			ok = false
		}
	}()
	if err := dst.UnmarshalText([]byte(raw)); err != nil {
		v.Add(field, "type", v.msg(lang.TypeText))
		return false
	}
	return true
}

// textPanics holds the types whose UnmarshalText has panicked, by
// reflect.Type: a program has a fixed number of them.
var textPanics sync.Map

// reportTextPanic logs once that the UnmarshalText of the type of dst panics.
func reportTextPanic(dst encoding.TextUnmarshaler) {
	if _, seen := textPanics.LoadOrStore(reflect.TypeOf(dst), true); seen {
		return
	}
	slog.Default().Error("dovela: UnmarshalText panicked; the value was refused", "type", fmt.Sprintf("%T", dst))
}

// ParseDate parses an RFC 3339 full date (2006-01-02) into dst, as midnight
// UTC of that day. The year has four digits, the month and the day two, and
// the day must exist: 2024-02-30 is refused. Spaces around the date are
// ignored.
func ParseDate(v *Violations, field, raw string, dst *time.Time) bool {
	t, err := time.Parse(time.DateOnly, strings.TrimSpace(raw))
	if err != nil {
		v.Add(field, "type", v.msg(lang.TypeDate))
		return false
	}
	*dst = t
	return true
}

// SplitValues returns the elements of every value of name in q, split on sep,
// and their number n. Spaces and tabs around an element are removed and empty
// elements are dropped, so ?ids=1,2&ids=3 and ?ids=1,,2, 3 are the same three
// elements. It counts before it allocates and stops counting at limit+1: with
// more than limit elements it returns nil and n > limit, and nothing was
// allocated. The elements are substrings of the values.
//
// With an empty sep the values are not split: SplitValues then returns the
// non-empty ones as they are, like Values, counted in the same way.
func SplitValues(q url.Values, name, sep string, limit int) (vals []string, n int) {
	values := q[name]
	for _, s := range values {
		for more := true; more; {
			var elem string
			if elem, s, more = cutElem(s, sep); elem != "" {
				if n++; n > limit {
					return nil, n
				}
			}
		}
	}
	if n == 0 {
		return nil, 0
	}
	vals = make([]string, 0, n)
	for _, s := range values {
		for more := true; more; {
			var elem string
			if elem, s, more = cutElem(s, sep); elem != "" {
				vals = append(vals, elem)
			}
		}
	}
	return vals, n
}

// cutElem returns the first element of s, the text after its separator, and
// whether there was a separator.
func cutElem(s, sep string) (elem, rest string, more bool) {
	if sep == "" {
		return s, "", false
	}
	if i := strings.Index(s, sep); i >= 0 {
		return strings.Trim(s[:i], " \t"), s[i+len(sep):], true
	}
	return strings.Trim(s, " \t"), "", false
}

// HeaderValues returns the elements of the list header name of h, and their
// number n. The header is read as a list of RFC 9110 over all its field
// lines: several lines and one line that joins them with commas are the same
// list. A comma inside a quoted string does not separate; spaces and tabs
// around an element are removed, empty elements are dropped, and an element is
// returned as it was sent, with its quotes. Like SplitValues, it counts first
// and stops at limit+1: with more than limit elements it returns nil and
// n > limit, and nothing was allocated.
func HeaderValues(h http.Header, name string, limit int) (vals []string, n int) {
	lines := h.Values(name)
	for _, s := range lines {
		for more := true; more; {
			var elem string
			if elem, s, more = cutListElem(s); elem != "" {
				if n++; n > limit {
					return nil, n
				}
			}
		}
	}
	if n == 0 {
		return nil, 0
	}
	vals = make([]string, 0, n)
	for _, s := range lines {
		for more := true; more; {
			var elem string
			if elem, s, more = cutListElem(s); elem != "" {
				vals = append(vals, elem)
			}
		}
	}
	return vals, n
}

// cutListElem returns the first element of the header list s, the text after
// its comma, and whether there was a comma. A double quote opens a quoted
// string (RFC 9110, section 5.6.4), in which a backslash escapes the next
// byte; one that is never closed runs to the end of the line.
func cutListElem(s string) (elem, rest string, more bool) {
	quoted := false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case quoted && c == '\\':
			i++
		case c == '"':
			quoted = !quoted
		case c == ',' && !quoted:
			return strings.Trim(s[:i], " \t"), s[i+1:], true
		}
	}
	return strings.Trim(s, " \t"), "", false
}
