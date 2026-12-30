package grpcdovela

import (
	"bytes"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
)

// FuzzPartData reads arbitrary bytes as a part of an upload: nothing panics,
// what is returned is inside the input, and when the bytes are a message of
// the contract it is the content that the protobuf runtime reads.
func FuzzPartData(f *testing.F) {
	h, err := newUploadHandler()
	if err != nil {
		f.Fatal(err)
	}
	body := h.in.Fields().ByName("body")
	data := body.Message().Fields().ByName(fileData)
	for _, content := range []string{"", "abc", strings.Repeat("x", 300)} {
		in := dynamicpb.NewMessage(h.in)
		in.Mutable(body).Message().Set(data, protoreflect.ValueOfBytes([]byte(content)))
		b, _ := proto.Marshal(in)
		f.Add(b)
		f.Add(append(b, b...))
	}
	f.Add([]byte{0xff})
	f.Add(protowire.AppendVarint(protowire.AppendTag(nil, bodyNumber, protowire.BytesType), 50))
	f.Fuzz(func(t *testing.T, b []byte) {
		got, err := partData(b)
		if err != nil {
			if got != nil {
				t.Fatal("content with an error")
			}
			return
		}
		if len(got) > len(b) {
			t.Fatalf("%d bytes of content in %d", len(got), len(b))
		}
		if len(got) > 0 && !bytes.Contains(b, got) {
			t.Fatal("the content is not in the message")
		}
		in := dynamicpb.NewMessage(h.in)
		if proto.Unmarshal(b, in) != nil {
			return
		}
		if want := in.Get(body).Message().Get(data).Bytes(); !bytes.Equal(got, want) {
			t.Fatalf("content %q, the runtime reads %q", got, want)
		}
	})
}
