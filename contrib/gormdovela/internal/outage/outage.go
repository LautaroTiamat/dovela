// Package outage tells apart the errors that mean "the database cannot be
// reached right now" from the errors of a statement. Dialect packages, such as
// gormdovela/sqlserver, register the server error numbers of their dialect.
package outage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"sync"
)

var (
	mu        sync.RWMutex
	dialects  = map[string]func(error) bool{}
	conflicts = map[string]func(error) bool{}
	texts     = map[string]func(error) string{}
	connects  = map[string]func(error) bool{}
)

// RegisterConnect adds the check of a dialect for an error of opening a
// connection, whatever its cause, by its gorm.Dialector name. The errors of
// sqldovela's own connectors say it themselves.
func RegisterConnect(dialect string, failed func(error) bool) {
	mu.Lock()
	defer mu.Unlock()
	connects[dialect] = failed
}

// Register adds the check of a dialect, by its gorm.Dialector name.
func Register(dialect string, down func(error) bool) {
	mu.Lock()
	defer mu.Unlock()
	dialects[dialect] = down
}

// RegisterConflict adds the check of a dialect for a transaction the server
// aborted for a conflict with another one, by its gorm.Dialector name.
func RegisterConflict(dialect string, conflict func(error) bool) {
	mu.Lock()
	defer mu.Unlock()
	conflicts[dialect] = conflict
}

// Conflict reports whether err means that the server aborted the transaction
// for a conflict with another one (a deadlock or a serialization failure) and
// rolled it back, so it may run again.
func Conflict(dialect string, err error) bool {
	if err == nil {
		return false
	}
	mu.RLock()
	conflict := conflicts[dialect]
	mu.RUnlock()
	return conflict != nil && conflict(err)
}

// Down reports whether err means that the database could not be reached: the
// connection failed or broke, or the server says the database is not available
// for now. A canceled request or one that ran out of time is not an outage:
// ctx is the one the statement ran with. A time limit of the driver itself,
// such as the one to connect, is, although the error looks the same.
func Down(ctx context.Context, dialect string, err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil {
		return false
	}
	if errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true // name resolution, connection refused or reset, network timeout
	}
	mu.RLock()
	down := dialects[dialect]
	mu.RUnlock()
	return down != nil && down(err)
}

// NotSent reports whether err certainly means that a statement never reached
// the server: the connection was found broken before anything was sent
// (drivers report it with driver.ErrBadConn), the connection was already
// closed (sql.ErrConnDone), or a new connection could not be opened (dialing
// or name resolution failed, or the server is not available for now and turned
// the login away). A connection that broke while the statement ran is not in
// this list: the server may have applied it.
func NotSent(ctx context.Context, dialect string, err error) bool {
	if errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) {
		return true
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return true
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	return connectFailed(dialect, err) && Down(ctx, dialect, err)
}

// connectFailed reports whether err is the error of opening a connection.
func connectFailed(dialect string, err error) bool {
	var c interface{ ConnectFailed() bool }
	if errors.As(err, &c) {
		return c.ConnectFailed()
	}
	mu.RLock()
	failed := connects[dialect]
	mu.RUnlock()
	return failed != nil && failed(err)
}

// RegisterText registers how the errors of a dialect are written in logs and
// traces: without the values its server repeats in some messages, such as the
// key of a duplicate.
func RegisterText(dialect string, text func(error) string) {
	mu.Lock()
	defer mu.Unlock()
	texts[dialect] = text
}

// Text is the message of err for logs and traces: the registered text of the
// dialect, or err.Error() when it has none.
func Text(dialect string, err error) string {
	mu.RLock()
	text := texts[dialect]
	mu.RUnlock()
	if text != nil {
		if s := text(err); s != "" {
			return s
		}
	}
	return err.Error()
}
