package page_test

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/page"
)

func TestAfterNormalize(t *testing.T) {
	cases := []struct{ in, want page.After }{
		{page.After{}, page.After{Size: 20}},
		{page.After{Cursor: "c", Size: -1}, page.After{Cursor: "c", Size: 20}},
		{page.After{Size: 50}, page.After{Size: 50}},
		{page.After{Size: 1000}, page.After{Size: 100}},
	}
	for _, c := range cases {
		if got := c.in.Normalize(20, 100); got != c.want {
			t.Errorf("%+v → %+v, want %+v", c.in, got, c.want)
		}
	}
	if got := (page.After{Size: 5000}).Normalize(20, 0); got.Size != 5000 {
		t.Errorf("no maximum: %+v", got)
	}
}

func TestCursorRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 16, 10, 30, 0, 123456789, time.FixedZone("x", -3*3600))
	c, err := page.EncodeCursor("created_at,-id", at, int64(1<<62+1), "ñandú", 12.5)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(c, "+/=") {
		t.Errorf("a cursor must be URL safe: %q", c)
	}
	var (
		gotAt time.Time
		id    int64
		name  string
		price float64
	)
	if err := page.DecodeCursor(c, "created_at,-id", &gotAt, &id, &name, &price); err != nil {
		t.Fatal(err)
	}
	if !gotAt.Equal(at) || id != 1<<62+1 || name != "ñandú" || price != 12.5 {
		t.Errorf("round trip: %v %d %q %v", gotAt, id, name, price)
	}
}

func TestCursorRejects(t *testing.T) {
	good, err := page.EncodeCursor("price,id", 10, 3)
	if err != nil {
		t.Fatal(err)
	}
	b64 := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	var price, id int
	var at time.Time
	cases := map[string]func() error{
		"another order": func() error { return page.DecodeCursor(good, "price,-id", &price, &id) },
		"fewer keys":    func() error { return page.DecodeCursor(good, "price,id", &price) },
		"not base64":    func() error { return page.DecodeCursor("%%%", "price,id", &price, &id) },
		"padded base64": func() error { return page.DecodeCursor(good+"==", "price,id", &price, &id) },
		"not JSON":      func() error { return page.DecodeCursor(b64("[1,"), "price,id", &price, &id) },
		"an object":     func() error { return page.DecodeCursor(b64(`{"a":1}`), "price,id", &price, &id) },
		"trailing data": func() error { return page.DecodeCursor(b64(`["x",1,2] 3`), "price,id", &price, &id) },
		"a null value": func() error {
			return page.DecodeCursor(b64(`["`+tagOf(t, "price,id")+`",null,2]`), "price,id", &price, &id)
		},
		"another type": func() error {
			return page.DecodeCursor(b64(`["`+tagOf(t, "price,id")+`","10",2]`), "price,id", &price, &id)
		},
		"a fraction": func() error {
			return page.DecodeCursor(b64(`["`+tagOf(t, "price,id")+`",1.5,2]`), "price,id", &price, &id)
		},
		"a bad time":      func() error { return page.DecodeCursor(b64(`["`+tagOf(t, "at")+`","yesterday"]`), "at", &at) },
		"too long":        func() error { return page.DecodeCursor(strings.Repeat("A", 1025), "price,id", &price, &id) },
		"empty":           func() error { return page.DecodeCursor("", "price,id", &price, &id) },
		"a number as tag": func() error { return page.DecodeCursor(b64(`[1,1,2]`), "price,id", &price, &id) },
	}
	for name, f := range cases {
		err := f()
		if !errors.Is(err, page.ErrInvalidCursor) {
			t.Errorf("%s: %v, want ErrInvalidCursor", name, err)
		}
	}
	if fe, ok := fault.As(page.ErrInvalidCursor); !ok || fe.Code() != "invalid_cursor" || fault.KindOf(fe) != fault.KindInvalid {
		t.Errorf("ErrInvalidCursor is a 400 invalid_cursor: %v", page.ErrInvalidCursor)
	}
}

// tagOf returns the order tag a cursor of order starts with.
func tagOf(t *testing.T, order string) string {
	t.Helper()
	c, err := page.EncodeCursor(order)
	if err != nil {
		t.Fatal(err)
	}
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Trim(string(b), `[]"`)
}

func TestCursorMisuse(t *testing.T) {
	if _, err := page.EncodeCursor("a", nil); err == nil || errors.Is(err, page.ErrInvalidCursor) {
		t.Errorf("a null key: %v", err)
	}
	if _, err := page.EncodeCursor("a", make(chan int)); err == nil {
		t.Error("a value JSON cannot encode")
	}
	c, _ := page.EncodeCursor("a", 1)
	var n int
	for _, dst := range []any{n, (*int)(nil), nil} {
		if err := page.DecodeCursor(c, "a", dst); err == nil || errors.Is(err, page.ErrInvalidCursor) {
			t.Errorf("destination %T: %v, want a programming error", dst, err)
		}
	}
}
