package grpcdovela

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/encoding"
	grpcproto "google.golang.org/grpc/encoding/proto"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
)

// A request is decoded, converted to JSON and only then reaches
// Server.Invoke, where authentication, rate limits and load shedding run. A
// few bytes on the wire can become hundreds in memory (an empty message in a
// list costs two bytes to send and a few hundred to hold), so that work is
// bounded before anyone is authenticated:
//
//   - guardedCodec counts the elements of a request on the wire, without
//     allocating, and refuses one with more than MaxMessageElements before
//     decoding it;
//   - a semaphore bounds the requests being decoded and converted at once.
//     gRPC reads the request when the handler asks for it, so the codec only
//     keeps its bytes: they are decoded once the whole call is there, or a
//     client that stops halfway would hold a place.
//
// The codec also refuses a map entry whose key or value has the wrong wire
// type: the protobuf runtime (google.golang.org/protobuf up to v1.36.12, at
// least) panics decoding one after a valid key, and gRPC does not recover a
// panic in a handler, so one request would stop the server.

// request is a request message of the contract, as the handlers pass it to
// gRPC's decoder. It is a proto.Message, so another codec still decodes it
// (without the guard).
type request struct {
	*dynamicpb.Message
	// refused is why guardedCodec left it undecoded. gRPC answers a
	// decoding error itself, as Internal, so the codec reports success and
	// the handler returns this status.
	refused error

	// What the client sent, until decode; nil with another codec.
	raw   mem.BufferSlice
	codec guardedCodec
}

// free gives back the bytes of a request that is not decoded.
func (r *request) free() {
	r.raw.Free()
	r.raw = nil
}

// guardedCodec is gRPC's protobuf codec with the element limit for requests.
type guardedCodec struct {
	proto encoding.CodecV2
	limit int
}

func newGuardedCodec(limit int) guardedCodec {
	return guardedCodec{proto: encoding.GetCodecV2(grpcproto.Name), limit: limit}
}

func (c guardedCodec) Name() string { return grpcproto.Name }

// Marshal skips, for the messages of the contract, the search for required
// fields: it has none (proto3), and looking goes through the whole message.
func (c guardedCodec) Marshal(v any) (mem.BufferSlice, error) {
	m, ok := v.(*dynamicpb.Message)
	if !ok {
		return c.proto.Marshal(v)
	}
	b, err := proto.MarshalOptions{AllowPartial: true}.Marshal(m)
	if err != nil {
		return nil, err
	}
	return mem.BufferSlice{mem.SliceBuffer(b)}, nil
}

func (c guardedCodec) Unmarshal(data mem.BufferSlice, v any) error {
	req, ok := v.(*request)
	if !ok {
		return c.proto.Unmarshal(data, v)
	}
	req.free()
	data.Ref()
	req.raw, req.codec = data, c
	return nil
}

// decode decodes the bytes that Unmarshal kept, or sets refused.
func (r *request) decode() (err error) {
	if r.raw == nil {
		return nil
	}
	defer r.free()
	c := r.codec
	buf := r.raw.MaterializeToBuffer(mem.DefaultBufferPool())
	defer buf.Free()
	b := buf.ReadOnlyData()
	left := c.limit
	switch countElements(b, r.Descriptor(), &left, 0) {
	case tooMany:
		r.refused = status.Errorf(codes.ResourceExhausted,
			"grpcdovela: the request has more than %d fields and elements (GRPC_MAX_MESSAGE_ELEMENTS)", c.limit)
		return nil
	case invalid:
		r.refused = errNotProtobuf
		return nil
	}
	// countElements catches the input known to panic the decoder; this
	// catches any other, so that a request cannot stop the server.
	defer func() {
		if recover() != nil {
			r.Message = dynamicpb.NewMessage(r.Descriptor())
			r.refused, err = errNotProtobuf, nil
		}
	}()
	return proto.UnmarshalOptions{AllowPartial: true}.Unmarshal(b, r.Message)
}

var errNotProtobuf = status.Error(codes.InvalidArgument, "grpcdovela: the request is not valid protobuf")

// verdict is what countElements found.
type verdict int

const (
	fits    verdict = iota // within the limit, or malformed: proto.Unmarshal reports it
	tooMany                // over the limit
	invalid                // malformed in a way the decoder does not handle
)

// maxDepth bounds the nesting of messages, as the protobuf runtime does.
const maxDepth = 10000

// countElements subtracts from left the fields, list elements and map
// entries of the message md encoded in b, nested messages included, and
// reports whether left stayed at 0 or above. Malformed input stops the count:
// proto.Unmarshal reports it, except a map entry with a key or value of the
// wrong wire type, which is invalid.
func countElements(b []byte, md protoreflect.MessageDescriptor, left *int, depth int) verdict {
	if depth > maxDepth {
		return fits
	}
	entry := md != nil && md.IsMapEntry()
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return fits
		}
		b = b[n:]
		if *left--; *left < 0 {
			return tooMany
		}
		var fd protoreflect.FieldDescriptor
		if md != nil {
			fd = md.Fields().ByNumber(num)
		}
		if entry && fd != nil && typ != wireType(fd.Kind()) {
			return invalid
		}
		if typ != protowire.BytesType {
			n := protowire.ConsumeFieldValue(num, typ, b)
			if n < 0 {
				return fits
			}
			b = b[n:]
			continue
		}
		v, n := protowire.ConsumeBytes(b)
		if n < 0 {
			return fits
		}
		b = b[n:]
		switch {
		case fd == nil:
		case fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind:
			if r := countElements(v, fd.Message(), left, depth+1); r != fits {
				return r
			}
		case fd.IsList():
			// A packed list: each value is an element.
			if *left -= packedLen(fd.Kind(), v); *left < 0 {
				return tooMany
			}
		}
	}
	return fits
}

// wireType is the wire type of an unpacked value of kind k.
func wireType(k protoreflect.Kind) protowire.Type {
	switch k {
	case protoreflect.Fixed32Kind, protoreflect.Sfixed32Kind, protoreflect.FloatKind:
		return protowire.Fixed32Type
	case protoreflect.Fixed64Kind, protoreflect.Sfixed64Kind, protoreflect.DoubleKind:
		return protowire.Fixed64Type
	case protoreflect.StringKind, protoreflect.BytesKind, protoreflect.MessageKind:
		return protowire.BytesType
	case protoreflect.GroupKind:
		return protowire.StartGroupType
	}
	return protowire.VarintType
}

// packedLen is the number of values in a packed list of kind k.
func packedLen(k protoreflect.Kind, v []byte) int {
	switch k {
	case protoreflect.Fixed32Kind, protoreflect.Sfixed32Kind, protoreflect.FloatKind:
		return len(v) / 4
	case protoreflect.Fixed64Kind, protoreflect.Sfixed64Kind, protoreflect.DoubleKind:
		return len(v) / 8
	case protoreflect.StringKind, protoreflect.BytesKind:
		return 0
	}
	// Varints: one value ends at each byte without the continuation bit.
	n := 0
	for _, c := range v {
		if c < 0x80 {
			n++
		}
	}
	return n
}

// gate bounds the requests being decoded and converted at once.
type gate chan struct{}

func (g gate) enter(ctx context.Context) error {
	select {
	case g <- struct{}{}:
		return nil
	case <-ctx.Done():
		return status.FromContextError(ctx.Err()).Err()
	}
}

func (g gate) leave() { <-g }
