package rt

import (
	"strconv"
	"testing"
)

type (
	myInt   int16
	myFloat float32
)

func TestBitSizes(t *testing.T) {
	cases := []struct {
		name      string
		got, want int
	}{
		{"int8", intBits[int8](), 8},
		{"int16", intBits[int16](), 16},
		{"int32", intBits[int32](), 32},
		{"int64", intBits[int64](), 64},
		{"int", intBits[int](), strconv.IntSize},
		{"uint8", intBits[uint8](), 8},
		{"uint64", intBits[uint64](), 64},
		{"named int16", intBits[myInt](), 16},
		{"float32", floatBits[float32](), 32},
		{"float64", floatBits[float64](), 64},
		{"named float32", floatBits[myFloat](), 32},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: %d bits, want %d", c.name, c.got, c.want)
		}
	}
}
