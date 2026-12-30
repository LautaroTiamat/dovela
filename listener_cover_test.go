package dovela

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"
)

// The memory plan counts a raised HTTP_MAX_HEADER_BYTES as HTTP/1.1 on a
// server without TLS files and without withH2C (countsHTTP2). That is right
// only while a TLS listener that the application gives to Serve cannot speak
// HTTP/2 on such a server: a raised value needs a cap on connections, and the
// connections of a cap hide the TLS connection from net/http. If this test
// fails, Serve must check the cover of HTTP/2 for that listener.
func TestCapKeepsListenerOfTheApplicationOnHTTP1(t *testing.T) {
	keepGoLimit(t)
	fakeCgroup(t, "", nil)
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	leaf := writeCert(t, certFile, keyFile, 1, time.Now().Add(time.Hour))
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	// speaksHTTP2 serves srv on a TLS listener that offers HTTP/2, and
	// returns whether the server answers an HTTP/2 client with its SETTINGS,
	// and the streams that it announces.
	speaksHTTP2 := func(opts ...Option) (bool, uint32) {
		srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, append([]Option{quiet(), withAPIKeys(testKey)}, opts...)...)
		if err != nil {
			t.Fatal(err)
		}
		inner, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		l := tls.NewListener(inner, &tls.Config{Certificates: []tls.Certificate{pair}, NextProtos: []string{"h2", "http/1.1"}, MinVersion: tls.VersionTLS12})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- srv.Serve(ctx, l) }()
		defer func() {
			cancel()
			<-done
		}()
		conn, err := tls.Dial("tcp", l.Addr().String(), &tls.Config{RootCAs: pool, NextProtos: []string{"h2"}, MinVersion: tls.VersionTLS12})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if conn.ConnectionState().NegotiatedProtocol != "h2" {
			t.Fatal("the listener did not offer HTTP/2")
		}
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.WriteString(conn, "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n\x00\x00\x00\x04\x00\x00\x00\x00\x00"); err != nil {
			return false, 0
		}
		head := make([]byte, 9)
		if _, err := io.ReadFull(conn, head); err != nil || head[3] != 4 { // not a SETTINGS frame
			return false, 0
		}
		payload := make([]byte, int(head[0])<<16|int(head[1])<<8|int(head[2]))
		if _, err := io.ReadFull(conn, payload); err != nil {
			return false, 0
		}
		for ; len(payload) >= 6; payload = payload[6:] {
			if payload[0] == 0 && payload[1] == 3 {
				return true, uint32(payload[2])<<24 | uint32(payload[3])<<16 | uint32(payload[4])<<8 | uint32(payload[5])
			}
		}
		return true, 0
	}
	limit := withMemory(memoryConfig{guard: true, limit: 256 * mib})
	for name, opts := range map[string][]Option{
		"header size raised, automatic cap": {withMaxHeaderBytes(262144), limit},
		"header size raised, cap by hand":   {withMaxHeaderBytes(262144), withMaxConnections(1000)},
		"streams raised, cap by hand":       {withH2Streams(250), withMaxConnections(1000)},
		"streams raised, cap and limit":     {withH2Streams(250), withMaxConnections(4), limit},
		"both raised":                       {withMaxHeaderBytes(65536), withH2Streams(250), withMaxConnections(1000)},
	} {
		if ok, streams := speaksHTTP2(opts...); ok {
			t.Errorf("%s: the server speaks HTTP/2 on a TLS listener of the application (%d streams): the memory plan did not count it", name, streams)
		}
	}
	// Without a raised value and without a cap, as in the releases before:
	// HTTP/2 with 100 streams.
	if ok, streams := speaksHTTP2(); !ok || streams != 100 {
		t.Errorf("defaults: HTTP/2 %t, %d streams", ok, streams)
	}
}
