package dovela

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// h2cClient speaks HTTP/2 without TLS from its first byte (prior knowledge).
func h2cClient(t *testing.T) *http.Client {
	t.Helper()
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	tr := &http.Transport{Protocols: p}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 5 * time.Second}
}

// http1Client speaks HTTP/1.1 only.
func http1Client(t *testing.T) *http.Client {
	t.Helper()
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 5 * time.Second}
}

// maxStreamsOf starts HTTP/2 on conn and returns the
// SETTINGS_MAX_CONCURRENT_STREAMS that the server announces.
func maxStreamsOf(t *testing.T, conn net.Conn) uint32 {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte{0, 0, 0, 4, 0, 0, 0, 0, 0}); err != nil { // an empty SETTINGS frame
		t.Fatal(err)
	}
	for {
		head := make([]byte, 9)
		if _, err := io.ReadFull(conn, head); err != nil {
			t.Fatalf("no SETTINGS frame: %v", err)
		}
		payload := make([]byte, int(head[0])<<16|int(head[1])<<8|int(head[2]))
		if _, err := io.ReadFull(conn, payload); err != nil {
			t.Fatal(err)
		}
		if head[3] != 4 || head[4]&1 != 0 { // not SETTINGS, or its acknowledgement
			continue
		}
		for ; len(payload) >= 6; payload = payload[6:] {
			if binary.BigEndian.Uint16(payload) == 3 {
				return binary.BigEndian.Uint32(payload[2:])
			}
		}
		t.Fatal("the SETTINGS frame has no SETTINGS_MAX_CONCURRENT_STREAMS")
	}
}

func TestH2MaxConcurrentStreams(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	cert := writeCert(t, certFile, keyFile, 1, time.Now().Add(time.Hour))
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	for name, c := range map[string]struct {
		opts []Option
		want uint32
	}{
		"default":   {nil, 100},
		"0 by hand": {[]Option{withH2Streams(0)}, 100},
		"250":       {[]Option{withH2Streams(250), withMaxConnections(10)}, 250},
		"1":         {[]Option{withH2Streams(1)}, 1},
	} {
		// Over TLS.
		srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, append([]Option{quiet(), withAPIKeys(testKey), withTLS(certFile, keyFile)}, c.opts...)...)
		if err != nil {
			t.Fatal(name, err)
		}
		conn, err := tls.Dial("tcp", serveOn(t, srv), &tls.Config{RootCAs: pool, NextProtos: []string{"h2"}, MinVersion: tls.VersionTLS12})
		if err != nil {
			t.Fatal(name, err)
		}
		if got := maxStreamsOf(t, conn); got != c.want {
			t.Errorf("%s over TLS: %d streams, want %d", name, got, c.want)
		}
		_ = conn.Close()
		// And without it.
		srv, err = New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, append([]Option{quiet(), withAPIKeys(testKey), withH2C()}, c.opts...)...)
		if err != nil {
			t.Fatal(name, err)
		}
		plain, err := net.Dial("tcp", serveOn(t, srv))
		if err != nil {
			t.Fatal(name, err)
		}
		if got := maxStreamsOf(t, plain); got != c.want {
			t.Errorf("%s over h2c: %d streams, want %d", name, got, c.want)
		}
		_ = plain.Close()
	}
	s := defaultSettings()
	withH2Streams(251)(&s)
	withH2Streams(-1)(&s)
	if len(s.errs) != 2 || !strings.Contains(s.errs[0].Error(), "HTTP_H2_MAX_CONCURRENT_STREAMS must be from 1 to 250") || s.h2Streams != 100 {
		t.Errorf("%v, %d", s.errs, s.h2Streams)
	}
}

func TestH2C(t *testing.T) {
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withH2C())
	if err != nil {
		t.Fatal(err)
	}
	addr := serveOn(t, srv)
	for name, c := range map[string]struct {
		client *http.Client
		major  int
	}{"prior knowledge": {h2cClient(t), 2}, "HTTP/1.1": {http1Client(t), 1}} {
		resp, err := c.client.Get("http://" + addr + "/items")
		if err != nil {
			t.Fatal(name, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != 200 || resp.ProtoMajor != c.major || string(body) != "[]" {
			t.Errorf("%s: %d %s %q", name, resp.StatusCode, resp.Proto, body)
		}
	}
	// The Upgrade handshake is not offered: such a request is one of HTTP/1.1.
	req, _ := http.NewRequest("GET", "http://"+addr+"/items", nil)
	req.Header.Set("Connection", "Upgrade, HTTP2-Settings")
	req.Header.Set("Upgrade", "h2c")
	req.Header.Set("HTTP2-Settings", "AAMAAABkAAQAoAAAAAIAAAAA")
	resp, err := http1Client(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || resp.ProtoMajor != 1 {
		t.Errorf("Upgrade: h2c: %d %s", resp.StatusCode, resp.Proto)
	}
}

// Without the setting, a plain port speaks HTTP/1.1 only, as in v1.2.0.
func TestH2COffByDefault(t *testing.T) {
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey))
	if err != nil {
		t.Fatal(err)
	}
	if hs := srv.httpServer(t.Context()); hs.Protocols != nil {
		t.Errorf("protocols %v", hs.Protocols)
	}
	addr := serveOn(t, srv)
	if resp, err := h2cClient(t).Get("http://" + addr + "/items"); err == nil {
		_ = resp.Body.Close()
		t.Errorf("HTTP/2 without TLS answered: %d %s", resp.StatusCode, resp.Proto)
	}
	if resp, err := http1Client(t).Get("http://" + addr + "/items"); err != nil || resp.StatusCode != 200 || resp.ProtoMajor != 1 {
		t.Errorf("HTTP/1.1: %v", err)
	} else {
		_ = resp.Body.Close()
	}
}

// With TLS the setting changes nothing, and says so.
func TestH2CWithTLS(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	cert := writeCert(t, certFile, keyFile, 1, time.Now().Add(time.Hour))
	rec := &records{}
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, WithLogger(slog.New(slog.NewTextHandler(rec, nil))), withAPIKeys(testKey),
		withTLS(certFile, keyFile), withH2C())
	if err != nil {
		t.Fatal(err)
	}
	if hs := srv.httpServer(t.Context()); hs.Protocols != nil {
		t.Errorf("protocols %v", hs.Protocols)
	}
	if !strings.Contains(rec.logged(), "HTTP_H2C has no effect with HTTP_TLS_CERT_FILE") || strings.Contains(rec.logged(), "HTTP_TRUSTED_PROXIES is empty") {
		t.Errorf("the log:\n%s", rec.logged())
	}
	addr := serveOn(t, srv)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true}
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Get("https://" + addr + "/items")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || resp.ProtoMajor != 2 {
		t.Errorf("%d %s", resp.StatusCode, resp.Proto)
	}
	if resp, err := h2cClient(t).Get("http://" + addr + "/items"); err == nil {
		_ = resp.Body.Close()
		t.Error("the TLS port answered HTTP/2 without TLS")
	}
}

func TestRuntimeWarnings(t *testing.T) {
	const h2cNoProxy, h2cTLS, streams = "HTTP_H2C serves HTTP/2 without TLS", "HTTP_H2C has no effect", "set HTTP_MAX_IN_FLIGHT"
	production := func(s *settings) { s.production = true }
	for name, c := range map[string]struct {
		opts []Option
		want []string
	}{
		"defaults":                       {nil, nil},
		"h2c":                            {[]Option{withH2C()}, []string{h2cNoProxy}},
		"h2c behind a proxy":             {[]Option{withH2C(), withTrustedProxies("10.0.0.0/8")}, nil},
		"h2c behind a unix socket":       {[]Option{withH2C(), withTrustedProxies("unix")}, nil},
		"streams, development":           {[]Option{withH2C(), withTrustedProxies("10.0.0.1"), withH2Streams(250), withMaxConnections(10)}, nil},
		"streams, production":            {[]Option{production, withH2C(), withTrustedProxies("10.0.0.1"), withH2Streams(250), withMaxConnections(10)}, []string{streams}},
		"streams 100, production":        {[]Option{production, withH2C(), withTrustedProxies("10.0.0.1"), withH2Streams(100)}, nil},
		"streams, production, in flight": {[]Option{production, withH2C(), withTrustedProxies("10.0.0.1"), withH2Streams(250), withMaxConnections(10), withMaxInFlight(50, time.Second)}, nil},
		// Raised streams say that a listener of the application speaks HTTP/2.
		"streams, production, own listener": {[]Option{production, withTrustedProxies("10.0.0.1"), withH2Streams(250), withMaxConnections(10)}, []string{streams}},
	} {
		rec := &records{}
		_, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, append([]Option{WithLogger(slog.New(slog.NewTextHandler(rec, nil))), withAPIKeys(testKey)}, c.opts...)...)
		if err != nil {
			t.Fatal(name, err)
		}
		logged := rec.logged()
		for _, w := range []string{h2cNoProxy, h2cTLS, streams} {
			if got, want := strings.Contains(logged, w), strings.Contains(strings.Join(c.want, "\n"), w); got != want {
				t.Errorf("%s: warning %q: %t, want %t\n%s", name, w, got, want, logged)
			}
		}
	}
}

// An event stream works over h2c, and a WebSocket still needs HTTP/1.1.
func TestH2CStreamsAndSockets(t *testing.T) {
	srv, _ := streamServer(t, forever(1), withH2C())
	addr := serveOn(t, srv)
	req, _ := http.NewRequestWithContext(t.Context(), "GET", "http://"+addr+"/items/events", nil)
	client := h2cClient(t)
	client.Timeout = 0
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	r := bufio.NewReader(resp.Body)
	block(t, r)
	if b := block(t, r); resp.ProtoMajor != 2 || resp.Header.Get("Content-Type") != "text/event-stream" || !strings.Contains(b, `data: {"n":0}`) {
		t.Errorf("%s %v %q", resp.Proto, resp.Header, b)
	}

	sockets, _, _ := socketServer(t, receiving(func(context.Context, item) error { return nil }), withH2C())
	addr = serveOn(t, sockets)
	got, err := h2cClient(t).Get("http://" + addr + "/items/desk")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(got.Body)
	_ = got.Body.Close()
	if got.StatusCode != http.StatusUpgradeRequired || got.ProtoMajor != 2 || !strings.Contains(string(body), "upgrade_required") {
		t.Errorf("a socket over HTTP/2: %d %s %s", got.StatusCode, got.Proto, body)
	}
}

// The cap on connections counts an HTTP/2 connection once, however many
// requests it carries.
func TestH2CConnectionCap(t *testing.T) {
	const requests = 5
	var mu sync.Mutex
	peers := map[string]int{}
	arrived := make(chan struct{}, requests)
	release := make(chan struct{})
	srv, err := New(App{Manifest: []byte(testManifest), Routes: []Route{
		{ID: "items.get", Method: "GET", Path: "/items/{id}", Security: "apikey", Handle: func(http.ResponseWriter, *http.Request) error { return nil }},
		{ID: "items.list", Method: "GET", Path: "/items", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			mu.Lock()
			peers[r.RemoteAddr]++
			mu.Unlock()
			arrived <- struct{}{}
			<-release
			_, err := io.WriteString(w, "[]")
			return err
		}},
	}}, quiet(), withAPIKeys(testKey), withH2C(), withMaxConnections(1), withRateLimit(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	addr := serveOn(t, srv)
	client := h2cClient(t)
	// One request opens the connection. Without it the client could dial
	// one connection for each of the requests below, and the cap would
	// refuse all but the first.
	first, err := http.NewRequest("GET", "http://"+addr+"/items/1", nil)
	if err != nil {
		t.Fatal(err)
	}
	first.Header.Set("X-API-Key", testKey)
	resp, err := client.Do(first)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	var wg sync.WaitGroup
	for range requests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := client.Get("http://" + addr + "/items")
			if err != nil {
				t.Error(err)
				return
			}
			_ = resp.Body.Close()
			if resp.StatusCode != 200 || resp.ProtoMajor != 2 {
				t.Errorf("%d %s", resp.StatusCode, resp.Proto)
			}
		}()
	}
	// All of them run at once on the one connection that the cap allows.
	for range requests {
		select {
		case <-arrived:
		case <-time.After(5 * time.Second):
			t.Fatal("the requests of one connection did not run together")
		}
	}
	close(release)
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(peers) != 1 {
		t.Errorf("connections: %v", peers)
	}
}
