//go:build unix

package dovela

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A named pipe at the path of the authorities: opening one waits for a
// writer, so New and the handshake that reloads would wait for ever. It is
// refused as what it is, at the start and at a reload; a link to a regular
// file, as mounted secrets are, is followed.
func TestClientCANamedPipe(t *testing.T) {
	pipeAt := func(path string) {
		t.Helper()
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Skip("no named pipes here:", err)
		}
		// A reader that waits in open, as before the check, ends with the test.
		t.Cleanup(func() {
			if f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				_ = f.Close()
			}
		})
	}
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	writeCert(t, certFile, keyFile, 1, time.Now().Add(time.Hour))
	pipe, link := filepath.Join(dir, "pipe.pem"), filepath.Join(dir, "link.pem")
	pipeAt(pipe)
	if err := os.Symlink(pipe, link); err != nil {
		t.Fatal(err)
	}
	for name, file := range map[string]string{"a named pipe": pipe, "a link to a named pipe": link, "a directory": dir} {
		errc := make(chan error, 1)
		go func() {
			_, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withTLS(certFile, keyFile), withClientCA(file, "", 0))
			errc <- err
		}()
		select {
		case err := <-errc:
			if err == nil || !strings.Contains(err.Error(), "HTTP_TLS_CLIENT_CA_FILE") || !strings.Contains(err.Error(), file+" is not a regular file") {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: New waits for the file", name)
		}
	}

	// At a reload: the handshake goes on with the authorities in use, and
	// the failure is logged.
	old, fresh := newTestCA(t, "old"), newTestCA(t, "new")
	v := newVault(t, "", time.Hour, []*testCA{old}).serve(t)
	alice := old.client(t, "alice")
	if err := os.Remove(v.caFile); err != nil {
		t.Fatal(err)
	}
	pipeAt(v.caFile)
	v.due()
	if a := v.get(t, v.client(t, alice, false), "/who"); a.status != 200 || a.body != "cert=alice" {
		t.Fatalf("with a named pipe in place of the file: %+v", a)
	}
	if logged := v.log.logged(); strings.Count(logged, "dovela: reloading the client CA failed; the current one stays in use") != 1 || !strings.Contains(logged, "is not a regular file") {
		t.Errorf("the log:\n%s", logged)
	}

	// A link to a regular file is read.
	target := filepath.Join(filepath.Dir(v.caFile), "mounted.pem")
	if err := os.WriteFile(target, append(append([]byte{}, old.pem...), fresh.pem...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(v.caFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, v.caFile); err != nil {
		t.Fatal(err)
	}
	v.due()
	if a := v.get(t, v.client(t, fresh.client(t, "bob"), false), "/who"); a.status != 200 || a.body != "cert=bob" {
		t.Errorf("with a link to a file: %+v", a)
	}
}
