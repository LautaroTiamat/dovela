package grpcdovela

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
)

// fuzzHandler is the handler of ItemsCreate, the method whose request holds
// every kind of field. It is built once: the libFuzzer build of
// ClusterFuzzLite runs a fuzz test's setup for every input.
func fuzzHandler(f *testing.F) *handler {
	fuzzOnce.Do(func() { fuzzOnce.h, fuzzOnce.err = newFuzzHandler() })
	if fuzzOnce.err != nil {
		f.Fatal(fuzzOnce.err)
	}
	return fuzzOnce.h
}

var fuzzOnce struct {
	sync.Once
	h   *handler
	err error
}

func newFuzzHandler() (*handler, error) {
	// Not shopServer: it takes testing.TB, which the fuzzing build replaces.
	srv, err := dovela.New(dovela.App{Manifest: []byte(shopManifest), Routes: shopRoutes()},
		append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		return nil, err
	}
	c, err := describe(srv.App(), srv.Operations(), "", "")
	if err != nil {
		return nil, err
	}
	for _, m := range c.methods {
		if m.name == "ItemsCreate" {
			md := c.methodDesc(m)
			return &handler{c: c, m: m, srv: srv, log: quiet(), in: md.Input(), out: md.Output(), gate: make(gate, 1)}, nil
		}
	}
	return nil, errors.New("no ItemsCreate")
}

// FuzzRequest sends arbitrary bytes as a request, as any client can: the
// server decodes them (with the element limit) and converts them to the JSON
// body of the call. Nothing may panic, and an accepted request becomes valid
// JSON.
func FuzzRequest(f *testing.F) {
	h := fuzzHandler(f)
	for _, item := range []string{fullItem, `{"name":"x"}`, `{}`} {
		v, _ := decodeJSON([]byte(`{"body":` + item + `}`))
		in := dynamicpb.NewMessage(h.in)
		if err := h.c.fromJSON(in, v); err != nil {
			f.Fatal(err)
		}
		b, _ := proto.Marshal(in)
		f.Add(b)
	}
	f.Add([]byte{0x0a, 0xff, 0xff, 0xff, 0xff, 0x0f})
	// The first message of a method with an upload (GRPC_FILES): the file is
	// taken out of it, and the rest is converted as above.
	up := fuzzUploadHandler(f)
	for _, content := range []string{"", "id\n1\n"} {
		in := dynamicpb.NewMessage(up.in)
		body := in.Mutable(up.transfer.body).Message()
		body.Set(up.transfer.upType, protoreflect.ValueOfString("text/csv"))
		body.Set(up.transfer.upName, protoreflect.ValueOfString("r.csv"))
		body.Set(up.transfer.upData, protoreflect.ValueOfBytes([]byte(content)))
		in.Set(up.in.Fields().ByName("dry"), protoreflect.ValueOfBool(true))
		b, _ := proto.Marshal(in)
		f.Add(b)
	}
	codec := newGuardedCodec(1000)
	f.Fuzz(func(t *testing.T, b []byte) {
		in := &request{Message: dynamicpb.NewMessage(h.in)}
		if err := codec.Unmarshal(mem.BufferSlice{mem.SliceBuffer(b)}, in); err != nil || in.refused != nil {
			return
		}
		if in.decode() != nil || in.refused != nil {
			return
		}
		call, err := h.request(context.Background(), in)
		if err == nil && len(call.Body) > 0 && !json.Valid(call.Body) {
			t.Fatalf("invalid JSON body %q", call.Body)
		}

		in = &request{Message: dynamicpb.NewMessage(up.in)}
		if err := codec.Unmarshal(mem.BufferSlice{mem.SliceBuffer(b)}, in); err != nil || in.decode() != nil || in.refused != nil {
			return
		}
		call, err = up.request(context.Background(), in)
		if err != nil {
			return
		}
		body := up.transfer.upload(context.Background(), nil, func() {}, in)
		if len(call.Body) != 0 || len(body.rest) > len(b) || len(body.file.ContentType) > len(b) || len(body.file.Name) > len(b) {
			t.Fatalf("the upload of %x: body %q, %d bytes of content", b, call.Body, len(body.rest))
		}
		if in.Get(up.transfer.body).Message().Has(up.transfer.upData) {
			t.Fatal("the message still holds the content")
		}
	})
}

// fuzzUploadHandler is the handler of a method with an upload, built once
// like fuzzHandler.
func fuzzUploadHandler(f *testing.F) *handler {
	fuzzUpload.Do(func() { fuzzUpload.h, fuzzUpload.err = newUploadHandler() })
	if fuzzUpload.err != nil {
		f.Fatal(fuzzUpload.err)
	}
	return fuzzUpload.h
}

var fuzzUpload struct {
	sync.Once
	h   *handler
	err error
}

// FuzzResponse converts arbitrary JSON into the response message, as the
// server does with an operation's answer, and back.
func FuzzResponse(f *testing.F) {
	h := fuzzHandler(f)
	for _, s := range []string{fullItem, `{"name":"x","qty":99999999999}`, `{"createdAt":"not a time"}`, `{"matrix":[[1],[2.5]]}`,
		`{"extra":{"a":[1,{"b":null}]}}`, `{"related":{"k":{"parts":[{}]}}}`, `[]`, `null`, `{"id":"12"}`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		v, err := decodeJSON([]byte(s))
		if err != nil {
			return
		}
		out := dynamicpb.NewMessage(h.out)
		if err := h.c.fromJSON(out, v); err != nil {
			return
		}
		if _, err := h.c.toJSON(out); err != nil {
			t.Fatalf("%q converted but not back: %v", s, err)
		}
		if _, err := proto.Marshal(out); err != nil {
			t.Fatalf("%q: %v", s, err)
		}
	})
}

// FuzzMetadata turns arbitrary metadata into request headers: gRPC's own
// keys and binary values never become headers.
func FuzzMetadata(f *testing.F) {
	for _, k := range []string{"authorization", ":authority", "grpc-timeout", "x-bin", "te", "x-forwarded-for", "cookie"} {
		f.Add(k, "v")
	}
	f.Fuzz(func(t *testing.T, k, v string) {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{strings.ToLower(k): {v}})
		for name := range requestHeader(ctx) {
			l := strings.ToLower(name)
			if strings.HasPrefix(l, ":") || strings.HasPrefix(l, "grpc-") || strings.HasSuffix(l, "-bin") || l == "te" || l == "content-type" {
				t.Fatalf("%q became a header", name)
			}
		}
	})
}
