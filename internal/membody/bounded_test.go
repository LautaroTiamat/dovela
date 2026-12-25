package membody

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"testing"
)

var (
	errTooLarge = errors.New("too large")
	errNoRoom   = errors.New("no room")
)

// limited is a body with a size limit, as the server guards them: it hands
// over at most limit bytes and answers the byte after them with errTooLarge.
// It records the buffers that it is told about, and refuses one over refuse
// bytes when refuse is not 0.
type limited struct {
	r      io.Reader
	limit  int64
	read   int64
	err    error
	grown  []int64
	refuse int64
}

func (l *limited) Read(p []byte) (int, error) {
	if l.err != nil {
		return 0, l.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	left := l.limit - l.read
	if int64(len(p)) > left+1 {
		p = p[:left+1]
	}
	n, err := l.r.Read(p)
	if int64(n) > left {
		l.read, l.err = l.limit, errTooLarge
		return int(left), l.err
	}
	l.read += int64(n)
	return n, err
}

func (l *limited) Left() int64 { return l.limit - l.read }

func (l *limited) Grow(n int64) error {
	if l.refuse > 0 && n > l.refuse {
		return errNoRoom
	}
	l.grown = append(l.grown, n)
	return nil
}

func pattern(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('a' + i%26)
	}
	return b
}

// A body with a limit is read into a buffer that is never larger than the
// limit, with or without an announced length: the byte that would prove the
// body too long is read apart, and the body answers it.
func TestReadAllStopsAtBound(t *testing.T) {
	for _, limit := range []int{1, 2, 511, 512, 513, 1000, 4096, 100_000} {
		for _, step := range []int{1, 7, 512, 32 << 10} {
			if step == 1 && limit > 4096 {
				continue
			}
			for _, c := range []struct {
				name   string
				length int
				size   int64
			}{
				{"at the limit, no length", limit, -1},
				{"at the limit, announced", limit, int64(limit)},
				{"one over, no length", limit + 1, -1},
				{"one over, announced", limit + 1, int64(limit + 1)},
				{"one over, announced shorter", limit + 1, int64(limit)},
				{"far over, no length", 3*limit + 5, -1},
				{"under, no length", limit - 1, -1},
				{"under, announced longer", limit - 1, int64(limit) + 100},
				{"announced far over", limit / 2, 1 << 40},
			} {
				data := pattern(c.length)
				body := &limited{r: parts{bytes.NewReader(data), step}, limit: int64(limit)}
				b, err := ReadAll(body, c.size, nil)
				if c.length > limit {
					if !errors.Is(err, errTooLarge) || !bytes.Equal(b, data[:limit]) {
						t.Errorf("limit %d, step %d, %s: read %d bytes, %v", limit, step, c.name, len(b), err)
					}
				} else if err != nil || !bytes.Equal(b, data) {
					t.Errorf("limit %d, step %d, %s: read %d bytes, %v", limit, step, c.name, len(b), err)
				}
				if cap(b) > limit {
					t.Errorf("limit %d, step %d, %s: a buffer of %d bytes", limit, step, c.name, cap(b))
				}
				for _, n := range body.grown {
					if n > int64(limit) {
						t.Errorf("limit %d, step %d, %s: asked room for %d bytes", limit, step, c.name, n)
					}
				}
			}
		}
	}
	// A buffer that the caller brings is used as it is, also when it is
	// larger than the limit: nothing is made.
	body := &limited{r: bytes.NewReader(pattern(10)), limit: 10}
	buf := make([]byte, 0, 64)
	if b, err := ReadAll(body, -1, buf); err != nil || len(b) != 10 || &b[0] != &buf[:1][0] || len(body.grown) != 0 {
		t.Errorf("a brought buffer: %d bytes, %v, grown %v", len(b), err, body.grown)
	}
}

// Every buffer is announced to the body before it is made, with its
// capacity, and an error of the body ends the read with nothing made.
func TestReadAllGrowsThroughBody(t *testing.T) {
	data := pattern(10_000)
	body := &limited{r: parts{bytes.NewReader(data), 300}, limit: 1 << 20}
	b, err := ReadAll(body, -1, nil)
	if err != nil || !bytes.Equal(b, data) {
		t.Fatalf("read %d bytes, %v", len(b), err)
	}
	if want := []int64{512, 1024, 2048, 4096, 8192, 16384}; !slices.Equal(body.grown, want) {
		t.Errorf("room asked for %v, want %v", body.grown, want)
	}
	if int64(cap(b)) != body.grown[len(body.grown)-1] {
		t.Errorf("a buffer of %d bytes, the body knows of %v", cap(b), body.grown)
	}

	// With the length announced, one buffer of that size.
	body = &limited{r: parts{bytes.NewReader(data), 300}, limit: 1 << 20}
	if b, err = ReadAll(body, int64(len(data)), nil); err != nil || !bytes.Equal(b, data) || !slices.Equal(body.grown, []int64{512, 1024, 2048, 4096, 8192, 10_000}) {
		t.Errorf("announced: %d bytes, %v, room asked for %v", len(b), err, body.grown)
	}

	// The last buffer stops at the limit.
	body = &limited{r: parts{bytes.NewReader(data), 300}, limit: 10_000}
	if b, err = ReadAll(body, -1, nil); err != nil || !bytes.Equal(b, data) || !slices.Equal(body.grown, []int64{512, 1024, 2048, 4096, 8192, 10_000}) {
		t.Errorf("at the limit: %d bytes, %v, room asked for %v", len(b), err, body.grown)
	}

	// No room for the buffer of 4096 bytes: the error is the body's, and the
	// buffer is the one of 2048 that was full.
	body = &limited{r: parts{bytes.NewReader(data), 300}, limit: 1 << 20, refuse: 2048}
	b, err = ReadAll(body, -1, nil)
	if err != errNoRoom {
		t.Fatalf("the error is %v, want the body's", err)
	}
	if cap(b) != 2048 || !bytes.Equal(b, data[:2048]) || !slices.Equal(body.grown, []int64{512, 1024, 2048}) {
		t.Errorf("a buffer of %d bytes with %d read, room asked for %v", cap(b), len(b), body.grown)
	}

	// No room at all: nothing is made and nothing is read.
	body = &limited{r: bytes.NewReader(data), limit: 1 << 20, refuse: 1}
	if b, err = ReadAll(body, -1, nil); err != errNoRoom || cap(b) != 0 || body.read != 0 {
		t.Errorf("no room: a buffer of %d bytes, %d read, %v", cap(b), body.read, err)
	}

	// A body longer than it announced, within its limit: the buffer for the
	// rest is announced before the byte that proves it is kept.
	body = &limited{r: bytes.NewReader(data), limit: 1 << 20}
	if b, err = ReadAll(body, 1000, nil); err != nil || !bytes.Equal(b, data) {
		t.Errorf("longer than announced: %d bytes, %v", len(b), err)
	}
	if int64(cap(b)) != body.grown[len(body.grown)-1] || !slices.IsSorted(body.grown) {
		t.Errorf("longer than announced: a buffer of %d bytes, room asked for %v", cap(b), body.grown)
	}
}

// FuzzReadAll: whatever the body, its length, its limit and the way it
// arrives, ReadAll returns what io.ReadAll returns, in a buffer that is
// never larger than the limit of a body that has one.
func FuzzReadAll(f *testing.F) {
	f.Add([]byte("hello, world"), int64(-1), uint16(0), uint8(3), uint8(0))
	f.Add(pattern(600), int64(600), uint16(600), uint8(0), uint8(16))
	f.Add(pattern(600), int64(10), uint16(599), uint8(200), uint8(0))
	f.Add(pattern(2000), int64(5000), uint16(1024), uint8(255), uint8(1))
	f.Add([]byte{}, int64(0), uint16(1), uint8(1), uint8(0))
	f.Fuzz(func(t *testing.T, data []byte, size int64, limit uint16, step, room uint8) {
		if size < -1 {
			size = -1
		}
		src := func() io.Reader {
			if step == 0 {
				return bytes.NewReader(data)
			}
			return parts{bytes.NewReader(data), int(step)}
		}
		buf := make([]byte, 0, room)

		got, err := ReadAll(src(), size, buf)
		if want, _ := io.ReadAll(src()); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("without a limit: %d bytes, %v, want %d", len(got), err, len(want))
		}

		if limit == 0 {
			return
		}
		body := &limited{r: src(), limit: int64(limit)}
		got, err = ReadAll(body, size, buf)
		if len(data) > int(limit) {
			if !errors.Is(err, errTooLarge) || !bytes.Equal(got, data[:limit]) {
				t.Fatalf("over the limit: %d bytes, %v", len(got), err)
			}
		} else if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("within the limit: %d bytes, %v, want %d", len(got), err, len(data))
		}
		if cap(got) > max(int(limit), int(room)) {
			t.Fatalf("a buffer of %d bytes for a limit of %d", cap(got), limit)
		}
		if n := len(body.grown); n > 0 && int64(cap(got)) != body.grown[n-1] {
			t.Fatalf("a buffer of %d bytes, the body knows of %v", cap(got), body.grown)
		}
		if len(body.grown) == 0 && cap(got) != int(room) {
			t.Fatalf("a buffer of %d bytes that the body was not told about", cap(got))
		}
	})
}
