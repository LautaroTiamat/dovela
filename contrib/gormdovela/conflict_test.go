package gormdovela

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/outage"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/fault"
)

var errDeadlock = errors.New("deadlock victim")

func TestConflicts(t *testing.T) {
	outage.RegisterConflict("conflicttest", func(err error) bool { return errors.Is(err, errDeadlock) })
	for name, translate := range map[string]func(context.Context, string, error) error{"read": unavailable, "write": unavailableWrite} {
		got := translate(context.Background(), "conflicttest", fmt.Errorf("x: %w", errDeadlock))
		f, ok := fault.As(got)
		if !errors.Is(got, ErrTransactionConflict) || !ok || f.RetryAfter() != time.Second || !errors.Is(got, errDeadlock) {
			t.Errorf("%s: a deadlock should become transaction_conflict with Retry-After 1 and keep its cause: %v", name, got)
		}
		if again := translate(context.Background(), "conflicttest", got); again != got {
			t.Errorf("%s: translating twice changes the error: %v", name, again)
		}
		if got := translate(context.Background(), "other", errDeadlock); got != errDeadlock {
			t.Errorf("%s: a dialect without the check keeps the error: %v", name, got)
		}
	}
	if !errors.Is(ErrTransactionConflict.Wrap(errDeadlock), sqldovela.ErrTransactionConflict) {
		t.Error("the errors of gormdovela and sqldovela must match each other")
	}
	if outage.Conflict("conflicttest", nil) {
		t.Error("nil is no conflict")
	}
}

// staleConn is a connection that the server closed after it was pooled: its
// next ping fails, then it reports itself bad.
type staleConn struct {
	mu    *sync.Mutex
	epoch *int
	born  int
	bad   bool
}

func (c *staleConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not supported") }
func (c *staleConn) Close() error                        { return nil }
func (c *staleConn) Begin() (driver.Tx, error)           { return nil, errors.New("not supported") }
func (c *staleConn) Ping(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.born != *c.epoch {
		c.bad = true
		return errors.New("read: connection reset by peer")
	}
	return nil
}
func (c *staleConn) ResetSession(context.Context) error {
	if c.bad {
		return driver.ErrBadConn
	}
	return nil
}

type staleConnector struct {
	mu    *sync.Mutex
	epoch *int
}

func (c staleConnector) Connect(context.Context) (driver.Conn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return &staleConn{mu: c.mu, epoch: c.epoch, born: *c.epoch}, nil
}
func (c staleConnector) Driver() driver.Driver { return nil }

func TestPingSkipsStaleConnections(t *testing.T) {
	var mu sync.Mutex
	epoch := 0
	db := sql.OpenDB(staleConnector{mu: &mu, epoch: &epoch})
	defer db.Close()
	db.SetMaxIdleConns(6)
	conns := make([]*sql.Conn, 6)
	for i := range conns {
		c, err := db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		conns[i] = c
	}
	for _, c := range conns {
		c.Close()
	}
	mu.Lock()
	epoch++
	mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := ping(ctx, db); err != nil {
		t.Fatalf("the database answers on a new connection: %v", err)
	}
}
