package membody

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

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
