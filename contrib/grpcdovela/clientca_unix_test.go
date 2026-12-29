//go:build unix

package grpcdovela

import (
	"crypto/x509"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// What is at the path of the CA file is read only when it is a regular file.
// Opening a FIFO waits for a writer and a device can be read for ever: on a
// handshake, that would stop the server from accepting connections.
func TestClientCAFileKinds(t *testing.T) {
	m := newMTLS(t)
	var book logBook
	base, err := tlsConfig(m.settings(0), quiet())
	if err != nil {
		t.Fatal(err)
	}
	c := newClientCAs(m.ca, 0, book.logger(), base, m.firstCA, base.ClientCAs)
	get := func(name string) *x509.CertPool {
		t.Helper()
		type answer struct {
			pool *x509.CertPool
			err  error
		}
		out := make(chan answer, 1)
		go func() {
			cfg, err := c.config(nil)
			out <- answer{cfg.ClientCAs, err}
		}()
		select {
		case a := <-out:
			if a.err != nil {
				t.Fatalf("%s: %v", name, a.err)
			}
			return a.pool
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the handshake is blocked on the file", name)
			return nil
		}
	}
	const failed = "grpcdovela: reloading the client CA failed; the current one stays in use"
	for i, kind := range []struct {
		name string
		put  func() error
		why  string
	}{
		{"a FIFO", func() error { return syscall.Mkfifo(m.ca, 0o600) }, "not a regular file"},
		{"a directory", func() error { return os.Mkdir(m.ca, 0o700) }, "not a regular file"},
		{"a link to a device", func() error { return os.Symlink("/dev/zero", m.ca) }, "not a regular file"},
		{"a link to nothing", func() error { return os.Symlink(m.ca+".gone", m.ca) }, "clients.pem"},
	} {
		_ = os.Remove(m.ca)
		if err := kind.put(); err != nil {
			t.Fatalf("%s: %v", kind.name, err)
		}
		// Each kind is another failure only when its reason changes: move the
		// time of the last log back, so that every one is logged.
		c.mu.Lock()
		c.logged = c.logged.Add(-clientCALogEvery)
		c.mu.Unlock()
		for range 2 {
			if get(kind.name) != base.ClientCAs {
				t.Fatalf("%s: the authorities changed", kind.name)
			}
		}
		if n := book.count(failed); n != i+1 || !strings.Contains(book.String()[strings.LastIndex(book.String(), failed):], kind.why) {
			t.Fatalf("%s: logged %d times, want %d:\n%s", kind.name, n, i+1, book.String())
		}
		// And it does not start a server that reloads.
		began := time.Now()
		_, err := New(m.settings(time.Second), WithLogger(quiet()))
		if err == nil || !strings.Contains(err.Error(), kind.why) || time.Since(began) > 5*time.Second {
			t.Errorf("%s at startup: %v after %s", kind.name, err, time.Since(began))
		}
	}
	// A link to a regular file is read, as before.
	_ = os.Remove(m.ca)
	other := m.ca + ".other"
	if err := os.WriteFile(other, m.otherCA, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, m.ca); err != nil {
		t.Fatal(err)
	}
	if get("a link to a file") == base.ClientCAs || book.count("grpcdovela: client CA reloaded") != 1 {
		t.Errorf("a link to a regular file was not read:\n%s", book.String())
	}
}
