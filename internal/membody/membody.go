// Package membody reads request bodies with as few copies as it can. A body
// that is already in memory (a call of Server.Invoke, a body the idempotency
// check has read) is handed to the decoder as it is, and a body read from the
// network is read into a buffer that grows no larger than its Content-Length.
package membody

import (
	"errors"
	"io"
)

// Reader is a request body held in memory. It lets go of the bytes once
// they were read to their end or taken: whoever counts the memory of the
// body can then count it as that of its reader alone.
type Reader struct {
	b   []byte
	off int
}

// New returns a body that reads b. b must not change while it is in use.
func New(b []byte) *Reader { return &Reader{b: b} }

// Read reads like bytes.Reader.
func (r *Reader) Read(p []byte) (int, error) {
	if r.off >= len(r.b) {
		return 0, io.EOF
	}
	n := copy(p, r.b[r.off:])
	if r.off += n; r.off == len(r.b) {
		r.b, r.off = nil, 0
	}
	return n, nil
}

// Close does nothing.
func (r *Reader) Close() error { return nil }

// Len is the number of bytes not read yet.
func (r *Reader) Len() int { return len(r.b) - r.off }

// Take returns the bytes not read yet, without a copy, and marks them read.
func (r *Reader) Take() []byte {
	b := r.b[r.off:]
	r.b, r.off = nil, 0
	return b
}

// Holder is a body that may be in memory: InMemory returns its bytes and
// true, or false when it must be read; err is why its bytes cannot be had
// (the size limit, the server running out of memory).
type Holder interface {
	InMemory() (b []byte, ok bool, err error)
}

// InMemory makes a Reader a Holder of its own unread bytes.
func (r *Reader) InMemory() ([]byte, bool, error) { return r.Take(), true, nil }

// Of returns the bytes of body when it is in memory.
func Of(body io.Reader) (b []byte, ok bool, err error) {
	if h, is := body.(Holder); is {
		return h.InMemory()
	}
	return nil, false, nil
}

// minGrow is the smallest growth of the buffer of ReadAll.
const minGrow = 512

// ReadAll reads r to the end, appending to buf[:0]. size is the length the
// body announced, or -1: the buffer grows by doubling but never past size,
// so a body of known length ends in a buffer of its size instead of one up to
// twice as large. A body longer than size is still read to the end. Memory
// grows only as bytes arrive, so a client that announces a large body and
// sends nothing costs nothing.
func ReadAll(r io.Reader, size int64, buf []byte) ([]byte, error) {
	b := buf[:0]
	for {
		if len(b) == cap(b) {
			if size >= 0 && int64(len(b)) >= size {
				// The announced length is here: one more read tells the end
				// apart from a body that is longer after all.
				var probe [1]byte
				n, err := r.Read(probe[:])
				b = append(b, probe[:n]...)
				if err != nil {
					return b, eof(err)
				}
				if n == 0 {
					continue
				}
				size = -1
				continue
			}
			b = grow(b, size)
		}
		n, err := r.Read(b[len(b):cap(b)])
		b = b[:len(b)+n]
		if err != nil {
			return b, eof(err)
		}
	}
}

func eof(err error) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// grow returns b with room for more: twice its capacity, at least minGrow,
// and no more than size when size is known and not reached.
func grow(b []byte, size int64) []byte {
	c := max(2*cap(b), minGrow)
	if size >= 0 && int64(len(b)) < size && int64(c) > size {
		c = int(size)
	}
	nb := make([]byte, len(b), c)
	copy(nb, b)
	return nb
}
