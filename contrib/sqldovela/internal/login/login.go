// Package login bounds how long opening a connection takes, from dialing to the
// end of the login, and marks the errors of doing it.
package login

import (
	"context"
	"database/sql/driver"
	"errors"
	"net"
	"time"
)

// Error is a connection that could not be opened: nothing was sent on it.
type Error struct{ err error }

func (e *Error) Error() string { return e.err.Error() }
func (e *Error) Unwrap() error { return e.err }

// ConnectFailed tells gormdovela, which sees the error of a statement, that it
// is the one of its connection.
func (e *Error) ConnectFailed() bool { return true }

// timeoutError is a login that took longer than the time to connect.
type timeoutError struct{ limit time.Duration }

func (e timeoutError) Error() string {
	return "the server did not complete the login in " + e.limit.String()
}
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

// Connect opens a connection with open in at most limit; 0 is no limit. When
// the time is over, and ctx is not, the error is a network timeout: the server
// is unreachable, not the request late.
func Connect(ctx context.Context, limit time.Duration, open func(ctx context.Context) (driver.Conn, error)) (driver.Conn, error) {
	own := ctx
	if limit > 0 {
		var cancel context.CancelFunc
		own, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	conn, err := open(own)
	switch {
	case err == nil:
		return conn, nil
	case ctx.Err() != nil: // the request is over, whatever the driver made of it
		return nil, ctx.Err()
	case errors.Is(err, context.DeadlineExceeded), own.Err() != nil:
		err = &net.OpError{Op: "dial", Net: "tcp", Err: timeoutError{limit}}
	}
	return nil, &Error{err}
}
