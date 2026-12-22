// Package reason holds the words with which package schedule records why a run
// of a task did not succeed. The stores keep them in English, and the docs UI
// shows them in the language of the reader, so both take them from here.
package reason

import (
	"strings"
	"time"
)

const (
	// Lost: the replica of the run stopped renewing its lease.
	Lost = "its replica stopped, or lost the database"
	// Replaced: another replica had already taken the run.
	Replaced = "another replica took its place"
	// Stopped and Unanswered interrupted the run. The error the task returned
	// follows them (see Because).
	Stopped    = "the server stopped"
	Unanswered = "the database did not answer for too long"
	// Exited: the task ended its goroutine (runtime.Goexit) instead of returning.
	Exited = "the task ended its goroutine"

	timeout = "it took longer than "
)

// Timeout says that the run took longer than d.
func Timeout(d time.Duration) string { return timeout + d.String() }

// IsTimeout returns the duration of a text of Timeout.
func IsTimeout(text string) (d string, ok bool) { return strings.CutPrefix(text, timeout) }

// Because adds the error that the task returned.
func Because(why string, err error) string { return why + ": " + err.Error() }

// Split separates the two parts of Because; cause is empty if there is none.
func Split(text string) (why, cause string) {
	why, cause, _ = strings.Cut(text, ": ")
	return why, cause
}
