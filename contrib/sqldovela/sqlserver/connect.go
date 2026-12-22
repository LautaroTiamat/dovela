package sqlserver

import (
	"context"
	"database/sql/driver"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela/internal/login"
)

// loginRetryBudget bounds how long one new connection keeps trying while the
// database is in transition. Switching READ_COMMITTED_SNAPSHOT under load
// took about 3 seconds when measured.
const loginRetryBudget = 5 * time.Second

// NewConnector returns the connector of go-mssqldb for dsn, which waits out
// the moments in which SQL Server turns logins away for a while instead of
// failing them at once.
//
// SQL Server refuses new logins for a few seconds when the database changes
// state: ALTER DATABASE … SET READ_COMMITTED_SNAPSHOT, a failover, a database
// being restored or brought online. It answers with error 18456, the error of
// a wrong password, because a server does not tell a client why a login
// failed. Once a login of this connector has succeeded, the credentials are
// known to be right, so a later 18456 is taken as one of those moments; so are
// the errors of Unavailable (the database is offline, in transition or
// recovering). The connector tries again, waiting 50 ms and then twice as long
// each time up to 500 ms, for at most 5 seconds and never past the context.
// A login refused all that time returns an error that Unavailable reports, so
// clients get 503 with Retry-After instead of 500. A server that cannot be
// reached is not retried: those failures are already fast 503s.
//
// The "dial timeout" of dsn bounds the whole login of each attempt, also when
// the server accepts the connection and does not answer. Leave "connection
// timeout" out of dsn: the driver applies it to every statement.
//
// Settings.Source and gormdovela/sqlserver's Dialector use it.
func NewConnector(dsn string) (driver.Connector, error) {
	c, err := mssql.NewConnector(dsn)
	if err != nil {
		return nil, err
	}
	cfg, err := msdsn.Parse(dsn)
	if err != nil {
		return nil, err
	}
	c.Dialer = dialer{&net.Dialer{KeepAlive: cfg.KeepAlive}}
	return &retryConnector{Connector: c, budget: loginRetryBudget, limit: cfg.DialTimeout}, nil
}

// dialer keeps the connections of a login attempt, to cut them when its time is
// over: the driver watches the context while it dials, but not in all of the
// login.
type dialer struct{ *net.Dialer }

func (d dialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	conn, err := d.Dialer.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	if a, ok := ctx.Value(attemptKey{}).(*attempt); ok {
		a.add(conn)
	}
	return conn, nil
}

type attemptKey struct{}

// attempt is a login in progress.
type attempt struct {
	mu    sync.Mutex
	conns []net.Conn
	over  bool
}

func (a *attempt) add(c net.Conn) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.conns = append(a.conns, c)
	if a.over {
		_ = c.SetDeadline(time.Unix(1, 0))
	}
}

func (a *attempt) end() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.over = true
	for _, c := range a.conns {
		_ = c.SetDeadline(time.Unix(1, 0))
	}
}

// login opens a connection, once.
func (c *retryConnector) login(ctx context.Context) (driver.Conn, error) {
	return login.Connect(ctx, c.limit, func(ctx context.Context) (driver.Conn, error) {
		a := &attempt{}
		stop := context.AfterFunc(ctx, a.end)
		conn, err := c.Connector.Connect(context.WithValue(ctx, attemptKey{}, a))
		if !stop() && err == nil {
			// The time was over as the login ended: its connection is cut.
			_ = conn.Close()
			return nil, ctx.Err()
		}
		return conn, err
	})
}

// retryConnector retries logins that SQL Server turns away for a while.
type retryConnector struct {
	driver.Connector
	budget    time.Duration
	limit     time.Duration // of each attempt; 0 is none
	loggedIn  atomic.Bool
	sleepFunc func(ctx context.Context, d time.Duration) error // tests
}

// Connect opens a connection, trying again while the database is in
// transition.
func (c *retryConnector) Connect(ctx context.Context) (driver.Conn, error) {
	deadline := time.Now().Add(c.budget)
	wait := 50 * time.Millisecond
	for {
		conn, err := c.login(ctx)
		if err == nil {
			c.loggedIn.Store(true)
			return conn, nil
		}
		refused := c.loggedIn.Load() && loginFailed(err)
		if !refused && !Unavailable(err) {
			return nil, err
		}
		if time.Now().Add(wait).After(deadline) {
			if refused {
				return nil, &inTransitionError{err: err}
			}
			return nil, err
		}
		if serr := c.sleep(ctx, wait); serr != nil {
			return nil, err
		}
		wait = min(wait*2, 500*time.Millisecond)
	}
}

func (c *retryConnector) sleep(ctx context.Context, d time.Duration) error {
	if c.sleepFunc != nil {
		return c.sleepFunc(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// loginFailed reports whether err is error 18456, a login refused.
func loginFailed(err error) bool {
	var me mssql.Error
	if errors.As(err, &me) {
		if me.Number == 18456 {
			return true
		}
		for _, e := range me.All {
			if e.Number == 18456 {
				return true
			}
		}
		return false
	}
	var se interface{ SQLErrorNumber() int32 }
	return errors.As(err, &se) && se.SQLErrorNumber() == 18456
}

// inTransitionError is a login that SQL Server kept refusing, after earlier
// logins with the same credentials had succeeded.
type inTransitionError struct{ err error }

func (e *inTransitionError) Error() string {
	return "sqlserver: the server refused logins that it accepted before (the database is changing state): " + e.err.Error()
}

func (e *inTransitionError) Unwrap() error { return e.err }

// ConnectFailed: see login.Error.
func (e *inTransitionError) ConnectFailed() bool { return true }
