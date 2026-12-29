package codegen_test

import (
	"os/exec"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// costHandlers is a body whose types let a request choose how long a key is
// and how deep a value goes: maps inside maps, lists inside maps, keys of every
// kind, and types that contain themselves.
const costHandlers = `package rest

import (
	"context"
	"net/netip"
	"strings"
)

// Item is a struct with a rule.
type Item struct {
	// N of it.
	N int ~json:"n" validate:"min=0"~
}

// Cur is a named string with a String method.
type Cur string

// String writes it in upper case.
func (c Cur) String() string { return strings.ToUpper(string(c)) }

// Plain is a named string.
type Plain string

// Node is a tree of maps.
type Node struct {
	// Name of it.
	Name string ~json:"name" validate:"max=5"~
	// Kids of it.
	Kids map[string]Node ~json:"kids"~
	// Vals of it.
	Vals []int ~json:"vals" validate:"each,gt=0"~
}

// Branch is a tree of lists.
type Branch struct {
	// Name of it.
	Name string ~json:"name" validate:"max=5"~
	// Kids of it.
	Kids []Branch ~json:"kids"~
}

// MBody is a body.
type MBody struct {
	// S of it.
	S map[string]map[string]Item ~json:"s"~
	// P of it.
	P map[Plain]map[string]Item ~json:"p"~
	// C of it.
	C map[Cur]map[string]Item ~json:"c"~
	// A of it.
	A map[netip.Addr]map[string]Item ~json:"a"~
	// L of it.
	L map[string][]Item ~json:"l"~
	// Tree of it.
	Tree *Node ~json:"tree"~
	// Trees of it.
	Trees []Branch ~json:"trees"~
	// M of it.
	M map[string]map[string]int ~json:"m" validate:"each,each,gt=0"~
	// T of it.
	T map[netip.Addr]map[string]int ~json:"t" validate:"each,each,gt=0"~
}

// MInput is the input of PutM.
type MInput struct {
	// Body of it.
	Body MBody ~body:""~
}

// PutM checks it.
//
//dovela:route POST /m
func (h *NoteHandler) PutM(ctx context.Context, in MInput) error { return nil }
`

// costRequests sends bodies of about one megabyte, the default limit, that
// are made to cost more than their size, and checks what each one takes.
const costRequests = `package e2e

import (
	"fmt"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"example.com/notes/internal/dovelagen"
)

const key = "test-key-0123456789-0123456789-0123456789"

func TestCost(t *testing.T) {
	s, off := dovela.DefaultSettings(), false
	s.APIKeys, s.Docs.Enabled = []string{key}, &off
	srv, err := dovelagen.New(dovelagen.Deps{}, s.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("k", 500000)
	p64 := strings.Repeat("p", 64)
	inner := func(n int, prefix, value string) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, "\"%s%d\":%s", prefix, i, value)
		}
		return b.String()
	}
	chain := func(open, close string, n int, bottom string) string {
		return strings.Repeat(open, n) + bottom + strings.Repeat(close, n)
	}
	k64 := strings.Repeat("q", 64)
	cases := []struct{ name, body string; status int }{
		{"a map of structs under a long key", "{\"s\":{\"" + long + "\":{" + inner(35000, "k", "{}") + "}}}", 204},
		{"the same with invalid structs under keys with one prefix", "{\"s\":{\"" + long + "\":{" + inner(6500, p64, "{\"n\":-1}") + "}}}", 400},
		{"a long key of a named string type", "{\"p\":{\"" + long + "\":{" + inner(35000, "k", "{}") + "}}}", 204},
		{"a long key of a type with a String method", "{\"c\":{\"" + long + "\":{" + inner(35000, "k", "{}") + "}}}", 204},
		{"an address with a long zone as the key", "{\"a\":{\"fe80::1%" + long + "\":{" + inner(35000, "k", "{}") + "}}}", 204},
		{"a list of structs under a long key", "{\"l\":{\"" + long + "\":[" + strings.TrimSuffix(strings.Repeat("{},", 100000), ",") + "]}}", 204},
		{"4900 maps inside one another", "{\"tree\":" + chain("{\"kids\":{\"" + k64 + "\":", "}}", 4900, "{}") + "}", 204},
		{"the same with 100 invalid values at the bottom", "{\"tree\":" + chain("{\"kids\":{\"" + k64 + "\":", "}}", 4900, "{\"kids\":{" + inner(100, "x", "{\"name\":\"toolong\"}") + "}}") + "}", 400},
		{"18 times 4900 lists inside one another", "{\"trees\":[" + strings.TrimSuffix(strings.Repeat(chain("{\"kids\":[", "]}", 4900, "{}") + ",", 18), ",") + "]}", 204},
		{"rules for the values of a map under a long key, all broken", "{\"m\":{\"" + long + "\":{" + inner(6500, p64, "0") + "}}}", 400},
		{"the same under an address with a long zone", "{\"t\":{\"fe80::1%" + long + "\":{" + inner(6500, p64, "0") + "}}}", 400},
		{"500 000 invalid numbers under a path that is not extended", "{\"tree\":" + chain("{\"kids\":{\"" + k64 + "\":", "}}", 15, "{\"vals\":[" + strings.TrimSuffix(strings.Repeat("0,", 500000), ",") + "]}") + "}", 400},
	}
	for _, c := range cases {
		var alloc uint64
		var code, size int
		for run := 0; run < 2; run++ {
			r := httptest.NewRequest("POST", "/m", strings.NewReader(c.body))
			r.Header.Set("X-API-Key", key)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			srv.Handler().ServeHTTP(w, r)
			runtime.ReadMemStats(&after)
			alloc, code, size = after.TotalAlloc-before.TotalAlloc, w.Code, w.Body.Len()
		}
		// Before the paths were bounded these bodies took between 1.6 and 97 GB,
		// and the response of the deep one had 35 MB. They take 40 MB at most.
		if code != c.status || alloc > 256<<20 || size > 64<<10 {
			t.Errorf("%s (a body of %d KB): status %d, %d MB allocated, a response of %d bytes", c.name, len(c.body)>>10, code, alloc>>20, size)
		}
	}
}
`

// TestHostileBodiesCostTheirSize: the validation of a request costs what its
// size costs, whatever its keys and its depth. Generated code builds the path
// of a key once for each element under it, and the path of each level of a
// value on the one above it; both were unbounded up to v1.2.0.
func TestHostileBodiesCostTheirSize(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	f := testmod.Base()
	f["internal/rest/cost.go"] = tick(costHandlers)
	f["internal/e2e/e2e_test.go"] = costRequests
	dir, _, _ := analyzed(t, f)
	goRun(t, dir, "test", "-count=1", "./internal/e2e")
}
