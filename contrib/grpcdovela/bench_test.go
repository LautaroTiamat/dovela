package grpcdovela

import (
	"context"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"
)

// The benchmarks measure a whole unary call: the client encodes the request,
// HTTP/2 carries it over an in-memory connection (bufconn), the server
// converts it to JSON, runs the operation through Server.Invoke and converts
// the answer back. Compare with BenchmarkInvoke in the root package for what
// gRPC adds.
//
//	go test -run '^$' -bench . -benchmem

type benchCall struct {
	h       *harness
	name    string
	in      proto.Message
	newOut  func() proto.Message
	options []grpc.CallOption
}

func newBenchCall(b *testing.B, name, req string) benchCall {
	h := start(b, shopServerWith(b, rateLimited(testSettings(apiKey), 0, 0)), Settings{})
	var m *method
	for _, x := range h.c.methods {
		if x.name == name {
			m = x
		}
	}
	md := h.c.methodDesc(m)
	in := dynamicpb.NewMessage(md.Input())
	v, err := decodeJSON([]byte(req))
	if err != nil {
		b.Fatal(err)
	}
	if err := h.c.fromJSON(in, v); err != nil {
		b.Fatal(err)
	}
	return benchCall{h: h, name: "/" + h.c.pkg + "." + h.c.service + "/" + name, in: in,
		newOut: func() proto.Message { return dynamicpb.NewMessage(md.Output()) }}
}

func (c benchCall) run(b *testing.B, ctx context.Context) {
	if err := c.h.conn.Invoke(ctx, c.name, c.in, c.newOut(), c.options...); err != nil {
		b.Fatal(err)
	}
}

func authorized() context.Context {
	return metadata.AppendToOutgoingContext(context.Background(), "x-api-key", apiKey)
}

// BenchmarkUnarySmall is an authenticated call with a small answer.
func BenchmarkUnarySmall(b *testing.B) {
	c := newBenchCall(b, "ItemsGet", `{"id":2}`)
	ctx := authorized()
	b.ReportAllocs()
	for b.Loop() {
		c.run(b, ctx)
	}
}

// BenchmarkUnaryLarge answers a message with every kind of field (nested
// messages, maps, lists, timestamps, Struct), the worst case of conversion.
func BenchmarkUnaryLarge(b *testing.B) {
	c := newBenchCall(b, "ItemsGet", `{"id":1}`)
	ctx := authorized()
	b.ReportAllocs()
	for b.Loop() {
		c.run(b, ctx)
	}
}

// BenchmarkUnaryCreate sends a body and gets it back.
func BenchmarkUnaryCreate(b *testing.B) {
	c := newBenchCall(b, "ItemsCreate", `{"body":{"name":"lamp","price":12.5,"tags":["a","b"],"attrs":{"color":"red"}}}`)
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		c.run(b, ctx)
	}
}

// BenchmarkUnaryParallel is BenchmarkUnarySmall from every CPU over one
// connection, as a client with a shared channel does.
func BenchmarkUnaryParallel(b *testing.B) {
	c := newBenchCall(b, "ItemsGet", `{"id":2}`)
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		ctx := authorized()
		for pb.Next() {
			c.run(b, ctx)
		}
	})
}

// BenchmarkConvertLarge is the conversion alone, both ways, of the largest
// message: JSON to protobuf (a request body) and back (an answer).
func BenchmarkConvertLarge(b *testing.B) {
	h := start(b, shopServer(b), Settings{})
	var m *method
	for _, x := range h.c.methods {
		if x.name == "ItemsGet" {
			m = x
		}
	}
	md := h.c.methodDesc(m)
	b.ReportAllocs()
	for b.Loop() {
		v, err := decodeJSON([]byte(fullItem))
		if err != nil {
			b.Fatal(err)
		}
		out := dynamicpb.NewMessage(md.Output())
		if err := h.c.fromJSON(out, v); err != nil {
			b.Fatal(err)
		}
		if _, err := h.c.appendMessage(nil, out); err != nil {
			b.Fatal(err)
		}
	}
}
