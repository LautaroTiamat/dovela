package sqldovela

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
)

var errDeadlock = errors.New("transaction was deadlocked and has been chosen as the deadlock victim")

// A transaction the server aborted for a conflict becomes
// ErrTransactionConflict, even when it was a write whose outcome would
// otherwise be in doubt: the server rolled it back.
func TestConflictsBecomeTransactionConflict(t *testing.T) {
	in := &instrumentation{
		down:     func(error) bool { return false },
		conflict: func(err error) bool { return errors.Is(err, errDeadlock) },
	}
	for name, translate := range map[string]func(error) error{"read": in.translate, "write": in.translateWrite} {
		got := translate(fmt.Errorf("exec: %w", errDeadlock))
		f, ok := fault.As(got)
		if !errors.Is(got, ErrTransactionConflict) || !ok || f.RetryAfter() != time.Second || !errors.Is(got, errDeadlock) || f.Kind() != fault.KindUnavailable {
			t.Errorf("%s: a deadlock should become transaction_conflict with Retry-After 1 and keep its cause: %v", name, got)
		}
		if again := translate(got); again != got {
			t.Errorf("%s: translating twice changes the error: %v", name, again)
		}
		if other := errors.New("syntax error"); translate(other) != other {
			t.Errorf("%s: other errors are kept", name)
		}
	}
	if (&instrumentation{}).translate(errDeadlock) != errDeadlock {
		t.Error("without Source.Conflict nothing is a conflict")
	}
	if !errors.Is(ErrTransactionConflict.Wrap(errDeadlock), ErrTransactionConflict) || errors.Is(ErrTransactionConflict, ErrUnavailable) {
		t.Error("codes")
	}
}

// staleServer stands for a database server whose sessions can be closed: a
// connection opened before restart() fails its next ping, then reports
// itself bad, like the drivers do after a broken connection.
type staleServer struct {
	mu     sync.Mutex
	epoch  int
	down   bool
	pings  int
	opened int
}

func (s *staleServer) restart() { s.mu.Lock(); s.epoch++; s.mu.Unlock() }

type staleConnector struct{ s *staleServer }

func (c staleConnector) Connect(context.Context) (driver.Conn, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if c.s.down {
		return nil, errors.New("dial tcp: connection refused")
	}
	c.s.opened++
	return &staleConn{s: c.s, epoch: c.s.epoch}, nil
}

func (c staleConnector) Driver() driver.Driver { return staleDriver{} }

type staleDriver struct{}

func (staleDriver) Open(string) (driver.Conn, error) { return nil, errors.New("use the connector") }

type staleConn struct {
	s     *staleServer
	epoch int
	bad   bool
}

func (c *staleConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not supported") }
func (c *staleConn) Close() error                        { return nil }
func (c *staleConn) Begin() (driver.Tx, error)           { return nil, errors.New("not supported") }

func (c *staleConn) Ping(context.Context) error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.pings++
	if c.s.down || c.epoch != c.s.epoch {
		c.bad = true
		return errors.New("read tcp: connection reset by peer")
	}
	return nil
}

func (c *staleConn) ResetSession(context.Context) error {
	if c.bad {
		return driver.ErrBadConn
	}
	return nil
}

// fillPool leaves n idle connections in the pool of db.
func fillPool(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	db.SetMaxIdleConns(n)
	conns := make([]*sql.Conn, n)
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
	if idle := db.Stats().Idle; idle != n {
		t.Fatalf("idle = %d", idle)
	}
}

// After the server closed every session, the idle connections fail one by
// one; the health check goes past them instead of reporting the database down.
func TestHealthCheckSkipsStaleConnections(t *testing.T) {
	s := &staleServer{}
	db := sql.OpenDB(staleConnector{s})
	defer db.Close()
	fillPool(t, db, 8)
	s.restart()
	if err := HealthCheck(db)(context.Background()); err != nil {
		t.Fatalf("the database answers on a new connection: %v", err)
	}
	if err := HealthCheck(db)(context.Background()); err != nil {
		t.Fatalf("second check: %v", err)
	}

	// A plain ping fails on a stale connection: the case the retries are for.
	fillPool(t, db, 4)
	s.restart()
	if err := db.PingContext(context.Background()); err == nil {
		t.Fatal("the fake does not reproduce stale connections")
	}

	// A server that is down is still reported, after a bounded number of pings.
	fillPool(t, db, 4)
	s.mu.Lock()
	s.down, s.pings = true, 0
	s.mu.Unlock()
	if err := HealthCheck(db)(context.Background()); err == nil {
		t.Fatal("a server that is down must fail the check")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pings > 4+1 {
		t.Errorf("%d pings for 4 idle connections", s.pings)
	}
}
