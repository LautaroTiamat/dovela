package dovela

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/live"
)

// FuzzEventBlocks reads arbitrary bytes, which must not panic nor give more
// blocks than there are bytes, and events written as a stream writes them,
// which must come back equal.
func FuzzEventBlocks(f *testing.F) {
	f.Add([]byte("retry: 1234\n\n:\n\nid: a\n\nid: a\nevent: sold\ndata: {\"n\":1}\n\n"), "a-1", "sold", "two\nlines", byte(0))
	f.Add([]byte("id: 1\nevent: dovela.reset\ndata: null\n\nevent: dovela.problem\ndata: {}\n\n"), " spaces ", ": colon", "\u2028", byte(1))
	f.Add([]byte("\n\nevent: x\n\n"), "", "", "", byte(2))
	f.Add([]byte("data: 1\ndata: 2\n\n"), "id: 1", "data: 2", "\xff", byte(3))
	f.Fuzz(func(t *testing.T, raw []byte, id, name, text string, which byte) {
		for b := raw; len(b) > 0; {
			e, ok, rest, err := parseEventBlock(b)
			if err != nil {
				break
			}
			if len(rest) >= len(b) {
				t.Fatalf("no progress in %q", b)
			}
			if ok && (e.Kind == live.Data) != (e.Data != nil) || e.Kind != live.Data && e.Name != "" {
				t.Fatalf("%q gave %+v", b, e)
			}
			b = rest
		}

		done, cancel := context.WithCancel(context.Background())
		cancel()
		s := &Server{}
		s.settings.streams = defaultStreamSettings()
		st := &stream{s: s, ctx: done, some: make(chan struct{}, 1), room: make(chan struct{}, 1)}
		want := live.Event[json.RawMessage]{ID: id}
		var err error
		switch which % 4 {
		case 0, 1:
			want.Name = name
			err = st.send(id, name, map[string]string{"text": text})
			want.Data, _ = json.Marshal(map[string]string{"text": text})
		case 2:
			want.Kind = live.Position
			err = st.mark(id, live.Position)
		case 3:
			want.Kind = live.Reset
			err = st.mark(id, live.Reset)
		}
		if err != nil {
			if !strings.ContainsAny(id+name, "\n\r\x00") && !strings.HasPrefix(name, "dovela.") {
				t.Fatal(err)
			}
			return
		}
		st.buf.WriteString(":\n\n") // what follows is left alone
		got, ok, rest, err := parseEventBlock(st.buf.Bytes())
		if err != nil || !ok || got.ID != want.ID || got.Name != want.Name || got.Kind != want.Kind || !bytes.Equal(got.Data, want.Data) || string(rest) != ":\n\n" {
			t.Fatalf("%q gave %+v %v %v, rest %q; want %+v", st.buf.Bytes(), got, ok, err, rest, want)
		}
	})
}
