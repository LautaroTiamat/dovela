// Package respond writes the JSON responses of Dovela on the request path.
//
// It produces exactly what json.Marshal followed by a newline produces, with
// Content-Type set, but encodes into a reused buffer and stores the header
// values in one allocation, without canonicalizing keys that already are
// canonical.
//
// Content-Length is set only for bodies larger than autoLength. net/http
// buffers that much of a response and, when the handler returns with the
// whole body in the buffer, sends Content-Length itself with the same value.
// Leaving it out of the header map keeps the map within the size Go
// allocates up front, which makes small responses about 20 % cheaper. Clients
// see the same header either way; only code that reads the header map inside
// the process (a middleware, an httptest recorder) no longer finds it.
package respond

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
)

// maxPooled is the largest buffer kept for reuse, so that a rare large
// response does not keep its memory.
const maxPooled = 64 << 10

// autoLength is the size of the buffer net/http fills before it starts a
// chunked response (bufferBeforeChunkingSize in net/http). A body of at most
// this size, written in one call by a handler that then returns, is sent
// with a Content-Length computed by net/http.
const autoLength = 2048

var buffers = sync.Pool{New: func() any { return new(Body) }}

// admission is set by EnableAdmission (admit.go).
var admission atomic.Bool

// JSON writes status and v as JSON, followed by a newline. If v cannot be
// encoded, nothing is written and the error says so; otherwise the error is
// the one of the writer.
func JSON(w http.ResponseWriter, status int, contentType string, v any) error {
	b, err := Encode(v)
	if err != nil {
		return err
	}
	return b.Write(w, status, contentType)
}

// Body is an encoded JSON body, to be written once.
type Body struct {
	buf bytes.Buffer
	// admitted is set once an Admitter took the body, and free gives back
	// what it took (admit.go).
	admitted bool
	free     func()
}

func (b *Body) release() {
	if b.admitted {
		b.unadmit()
	}
	if b.buf.Cap() <= maxPooled {
		buffers.Put(b)
	}
}

// Encode encodes v. Call Write on what it returns.
func Encode(v any) (*Body, error) {
	b := buffers.Get().(*Body)
	b.buf.Reset()
	// Encode writes what Marshal returns, and the newline, into buf.
	if err := json.NewEncoder(&b.buf).Encode(v); err != nil {
		b.release()
		return nil, fmt.Errorf("dovela: encoding response: %w", err)
	}
	return b, nil
}

// Write writes a response with b as its body.
func (b *Body) Write(w http.ResponseWriter, status int, contentType string) error {
	defer b.release()
	if admission.Load() && !b.admitted {
		if err := b.admit(w, status, contentType, nil); err != nil {
			return err
		}
	}
	buf := &b.buf
	h := w.Header()
	if buf.Len() <= autoLength {
		h["Content-Type"] = []string{contentType}
	} else {
		vals := [2]string{contentType, strconv.Itoa(buf.Len())}
		s := vals[:] // escapes once, as one array
		h["Content-Type"] = s[0:1:1]
		h["Content-Length"] = s[1:2:2]
	}
	w.WriteHeader(status)
	_, err := w.Write(buf.Bytes())
	return err
}

// Length adds the Content-Length that net/http would send for a response a
// handler wrote into a buffer instead of a connection, so that the docs and
// Server.Invoke report the headers a client receives. It does nothing when
// the header is already set, when net/http would send the body chunked, or
// when the status has no body.
func Length(h http.Header, status, size int) {
	if size > autoLength || status < 200 || status == http.StatusNoContent || status == http.StatusNotModified {
		return
	}
	if h.Get("Content-Length") != "" || h.Get("Transfer-Encoding") != "" {
		return
	}
	h.Set("Content-Length", strconv.Itoa(size))
}
