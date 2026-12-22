package redisdovela

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// libraryLogInterval is the shortest time between two logs of the same kind
// of message of the go-redis library.
const libraryLogInterval = time.Minute

// maxLibraryLogKinds bounds the kinds of message remembered.
const maxLibraryLogKinds = 256

// libraryLogger receives the messages that the go-redis library writes on its
// own, such as a failed dial or a broken connection in its pool, and logs them
// as warnings through a slog.Logger instead of unstructured lines on standard
// error. While the server is down the library repeats the same message for
// every connection it tries, so each kind of message (its format) is logged at
// most once a minute, with the number of those dropped in between.
type libraryLogger struct {
	log *slog.Logger
	now func() time.Time

	mu    sync.Mutex
	kinds map[string]*libraryLogKind
}

type libraryLogKind struct {
	last    time.Time
	dropped int
}

func newLibraryLogger(log *slog.Logger) *libraryLogger {
	return &libraryLogger{log: log, now: time.Now, kinds: map[string]*libraryLogKind{}}
}

// Printf implements the logger of go-redis (redis.SetLogger).
func (l *libraryLogger) Printf(ctx context.Context, format string, v ...any) {
	if ctx == nil {
		ctx = context.Background()
	}
	now := l.now()
	l.mu.Lock()
	k := l.kinds[format]
	if k == nil {
		if len(l.kinds) >= maxLibraryLogKinds {
			clear(l.kinds)
		}
		k = &libraryLogKind{}
		l.kinds[format] = k
	}
	if !k.last.IsZero() && now.Sub(k.last) < libraryLogInterval {
		k.dropped++
		l.mu.Unlock()
		return
	}
	dropped := k.dropped
	k.last, k.dropped = now, 0
	l.mu.Unlock()
	msg := strings.TrimPrefix(fmt.Sprintf(format, v...), "redis: ")
	l.log.WarnContext(ctx, "redisdovela: message of the redis client", "message", msg, "dropped_since_last", dropped)
}
