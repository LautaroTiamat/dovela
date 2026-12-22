package kafkadovela

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/twmb/franz-go/pkg/kgo"
)

func TestParseMark(t *testing.T) {
	for _, c := range []struct {
		meta   string
		starts int
		again  map[int64]int
		ok     bool
	}{
		{"", 0, nil, false},
		{"something else", 0, nil, false},
		{mark + "3", 3, nil, true},
		{mark + "0;12:1;15:2", 0, map[int64]int{12: 1, 15: 2}, true},
		{mark + "2;12:1;bad;-1:1;13:0;14:x;:3", 2, map[int64]int{12: 1}, true},
		{mark + "x;12:1", 0, map[int64]int{12: 1}, true},
		{mark + "-4", 0, nil, true},
	} {
		starts, again, ok := parseMark(c.meta)
		if starts != c.starts || !maps.Equal(again, c.again) || ok != c.ok {
			t.Errorf("parseMark(%q) = %d, %v, %v; want %d, %v, %v", c.meta, starts, again, ok, c.starts, c.again, c.ok)
		}
	}
}

func TestMetadata(t *testing.T) {
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	items := func(offsets ...int64) []*item {
		var its []*item
		for _, o := range offsets {
			its = append(its, &item{r: &kgo.Record{Offset: o}})
		}
		return its
	}
	t.Run("running", func(t *testing.T) {
		// Before the partition is given up nothing counts, but what was read
		// from the commit goes on.
		q := items(10, 11, 12)
		q[2].lost = 1
		p := &partition{live: context.Background(), queue: q, next: 2, offset: 10, again: map[int64]int{9: 1, 20: 2}}
		if got, want := p.metadata(), mark+"0;12:1;20:2"; got != want {
			t.Errorf("metadata = %q; want %q", got, want)
		}
		p.queue[2].lost, p.again = 0, nil
		if got := p.metadata(); got != "" {
			t.Errorf("metadata = %q; want none", got)
		}
	})
	t.Run("given up", func(t *testing.T) {
		// 10 and 11 ran without an outcome, 12 is done, 13 never started.
		q := items(10, 11, 12, 13)
		q[0].lost, q[2].done, q[3].lost = 2, true, 1
		p := &partition{live: gone, queue: q, next: 3, offset: 10, meta: mark + "3"}
		if got, want := p.metadata(), mark+"3;11:1;13:1"; got != want {
			t.Errorf("metadata = %q; want %q", got, want)
		}
	})
	t.Run("mark of the start", func(t *testing.T) {
		// The mark of the start counts the first message, which did not run.
		p := &partition{live: gone, queue: items(10), offset: 10, meta: mark + "2"}
		p.queue[0].lost = 1
		if got, want := p.metadata(), mark+"2"; got != want {
			t.Errorf("metadata = %q; want %q", got, want)
		}
	})
	t.Run("nothing received", func(t *testing.T) {
		p := &partition{live: gone, offset: 10, again: map[int64]int{10: 1, 14: 2}}
		got := p.metadata()
		if want := mark + "0;10:1;14:2"; got != want {
			t.Errorf("metadata = %q; want %q", got, want)
		}
		starts, again, _ := parseMark(got)
		first := &item{r: &kgo.Record{Offset: 10}, lost: again[10]}
		if first.lost = max(first.lost, starts); first.lost != 1 {
			t.Errorf("the first message counts %d; want 1", first.lost)
		}
	})
	t.Run("bounded", func(t *testing.T) {
		q := items(1000000000)
		for o := range int64(500) {
			q = append(q, &item{r: &kgo.Record{Offset: 1000000001 + o}})
		}
		p := &partition{live: gone, queue: q, next: len(q), offset: 1000000000}
		got := p.metadata()
		if len(got) > maxMeta || !strings.HasPrefix(got, mark+"1;1000000001:1;") {
			t.Errorf("metadata of %d bytes, starting %.40q", len(got), got)
		}
	})
}
