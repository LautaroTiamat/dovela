package membody

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

// parts hands out at most n bytes per Read, as a network connection does.
type parts struct {
	r io.Reader
	n int
}

func (p parts) Read(b []byte) (int, error) { return p.r.Read(b[:min(len(b), p.n)]) }

func TestReadAll(t *testing.T) {
	body := strings.Repeat("0123456789", 100_000) // 1 MB
	for _, c := range []struct {
		name string
		size int64
		max  int // largest capacity accepted
	}{
		{"known length", int64(len(body)), len(body)},
		{"unknown length", -1, 2 * len(body)},
		{"announced shorter", 1000, 2 * len(body)},
		{"announced longer", int64(len(body)) + 50, len(body) + 50},
		{"announced empty", 0, 2 * len(body)},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, err := ReadAll(parts{strings.NewReader(body), 32 << 10}, c.size, nil)
			if err != nil || string(b) != body {
				t.Fatalf("read %d bytes, %v", len(b), err)
			}
			if cap(b) > c.max {
				t.Errorf("capacity %d, want at most %d", cap(b), c.max)
			}
		})
	}
	// One byte at a time, into a buffer that is reused.
	buf := make([]byte, 0, 4)
	b, err := ReadAll(iotest.OneByteReader(strings.NewReader("hello, world")), 12, buf)
	if err != nil || string(b) != "hello, world" {
		t.Errorf("%q %v", b, err)
	}
	b, err = ReadAll(strings.NewReader(""), -1, buf)
	if err != nil || len(b) != 0 {
		t.Errorf("empty: %q %v", b, err)
	}
	// Errors other than the end are returned with what was read.
	boom := errors.New("boom")
	b, err = ReadAll(io.MultiReader(strings.NewReader("abc"), iotest.ErrReader(boom)), -1, nil)
	if string(b) != "abc" || !errors.Is(err, boom) {
		t.Errorf("%q %v", b, err)
	}
	b, err = ReadAll(io.MultiReader(strings.NewReader("abc"), iotest.ErrReader(boom)), 3, nil)
	if string(b) != "abc" || !errors.Is(err, boom) {
		t.Errorf("at the announced length: %q %v", b, err)
	}
}

func TestReader(t *testing.T) {
	data := []byte("some body")
	r := New(data)
	var _ io.ReadCloser = r
	p := make([]byte, 4)
	if n, err := r.Read(p); n != 4 || err != nil || r.Len() != 5 {
		t.Fatalf("read %d %v, %d left", n, err, r.Len())
	}
	rest := r.Take()
	if string(rest) != " body" || &rest[0] != &data[4] {
		t.Errorf("took %q, a copy", rest)
	}
	if n, err := r.Read(p); n != 0 || err != io.EOF || r.Close() != nil {
		t.Errorf("after the end: %d %v", n, err)
	}

	b, ok, err := Of(New([]byte("x")))
	if !ok || err != nil || string(b) != "x" {
		t.Errorf("Of: %q %v %v", b, ok, err)
	}
	if _, ok, err := Of(bytes.NewReader(nil)); ok || err != nil {
		t.Error("a bytes.Reader is taken for a body in memory")
	}
}

// A body that was read is not kept by its reader.
func TestReaderLetsGo(t *testing.T) {
	r := New([]byte("some body"))
	if _, err := io.ReadAll(r); err != nil || r.b != nil {
		t.Errorf("after a read: %q %v", r.b, err)
	}
	r = New([]byte("some body"))
	if r.Take(); r.b != nil || r.Len() != 0 {
		t.Errorf("after Take: %q", r.b)
	}
}
