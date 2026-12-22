package sqlserver

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
)

// A server that accepts the connection and never answers is unreachable once
// the time to connect is over, and a request that ends first is not held.
func TestSilentServer(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	src, err := Settings{Host: "127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port, Name: "x", User: "u", Password: "p", Encrypt: "disable", ConnectTimeout: time.Second}.Source("test")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sqldovela.Open(t.Context(), src, sqldovela.Settings{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	start := time.Now()
	_, err = db.ExecContext(t.Context(), "SELECT 1")
	if took := time.Since(start); !errors.Is(err, sqldovela.ErrUnavailable) || took > 5*time.Second {
		t.Errorf("after %s: %v", took, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start = time.Now()
	_, err = db.ExecContext(ctx, "SELECT 1")
	if took := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, sqldovela.ErrUnavailable) || took > 800*time.Millisecond {
		t.Errorf("the request's own time, after %s: %v", took, err)
	}
}
