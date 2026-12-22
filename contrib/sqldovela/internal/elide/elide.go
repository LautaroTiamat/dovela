// Package elide finds the values that database servers repeat in their error
// messages, so that the dialects can leave them out of logs and traces.
//
// Servers quote such a value without escaping the quotes inside it
// (PostgreSQL, MySQL and SQL Server all write Duplicate entry 'o'x' as is),
// so the end of a value cannot be found by its closing quote. A value runs
// from its opening quote to the text that follows it in the message's
// template, searched from the end of the message: a value that holds that
// text too is still cut whole. Without that text the value runs to the end
// of the message.
package elide

import "strings"

// Split returns the text of msg before position from, where a value starts
// with its opening quote or parenthesis, and the text after the value: from
// the last occurrence of one of ends after from, the end itself included. ok
// is false when none of ends occurs after from: the value may then run to
// the end of msg, and after is empty.
func Split(msg string, from int, ends ...string) (before, after string, ok bool) {
	if from < 0 || from >= len(msg) {
		return msg, "", false
	}
	end := -1
	rest := msg[from+1:]
	for _, e := range ends {
		if i := strings.LastIndex(rest, e); i >= 0 && e != "" && from+1+i > end {
			end = from + 1 + i
		}
	}
	if end < 0 {
		return msg[:from], "", false
	}
	return msg[:from], msg[end:], true
}
