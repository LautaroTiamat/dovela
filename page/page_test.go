package page_test

import (
	"math"
	"testing"

	"github.com/LautaroTiamat/dovela/page"
)

func TestNormalize(t *testing.T) {
	cases := []struct{ in, want page.Request }{
		{page.Request{}, page.Request{Number: 1, Size: 20}},
		{page.Request{Number: -3, Size: -1}, page.Request{Number: 1, Size: 20}},
		{page.Request{Number: 4, Size: 50}, page.Request{Number: 4, Size: 50}},
		{page.Request{Number: 2, Size: 1000}, page.Request{Number: 2, Size: 100}},
	}
	for _, c := range cases {
		if got := c.in.Normalize(20, 100); got != c.want {
			t.Errorf("%+v → %+v, want %+v", c.in, got, c.want)
		}
	}
	if got := (page.Request{Size: 5000}).Normalize(20, 0); got.Size != 5000 {
		t.Errorf("no maximum: %+v", got)
	}
}

func TestOffsetAndPages(t *testing.T) {
	if o := (page.Request{Number: 3, Size: 20}).Offset(); o != 40 {
		t.Errorf("offset %d", o)
	}
	if o := (page.Request{}).Offset(); o != 0 {
		t.Errorf("offset of an empty request %d", o)
	}
	for total, want := range map[int64]int{0: 0, 1: 1, 20: 1, 21: 2, 100: 5} {
		if got := (page.Result[int]{Total: total, Page: page.Request{Number: 1, Size: 20}}).Pages(); got != want {
			t.Errorf("total %d: %d pages, want %d", total, got, want)
		}
	}
	if (page.Result[int]{Total: 5}).Pages() != 0 {
		t.Error("a result without a size has no pages")
	}
}

// TestOffsetDoesNotOverflow: a client can ask for any page number; the offset
// stays past every table instead of wrapping around to a negative number.
func TestOffsetDoesNotOverflow(t *testing.T) {
	r := page.Request{Number: 922337203685477580, Size: 100}.Normalize(20, 100)
	if off := r.Offset(); off < 0 || off < 1<<60 {
		t.Fatalf("offset %d", off)
	}
	if off := (page.Request{Number: math.MaxInt, Size: math.MaxInt}).Offset(); off != math.MaxInt {
		t.Fatalf("offset without Normalize %d", off)
	}
	if off := (page.Request{Number: 3, Size: 10}).Offset(); off != 20 {
		t.Fatalf("offset %d", off)
	}
}
