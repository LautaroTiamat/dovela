package grpcdovela

import (
	"slices"
	"sync"
	"testing"

	reflectionv1 "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

const (
	privateProto     = "acme/internal/billing_policy.proto"
	privateExtension = 51234
)

var registerPrivate sync.Once

// registerPrivateProto links a private .proto file into the test binary, as
// protoc-gen-go registers one: it declares an extension of a descriptor
// option, as validation and annotation files do.
func registerPrivateProto(t *testing.T) {
	t.Helper()
	registerPrivate.Do(func() {
		opt := descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum()
		fdp := &descriptorpb.FileDescriptorProto{
			Name:       proto.String(privateProto),
			Package:    proto.String("acme.internal"),
			Dependency: []string{"google/protobuf/descriptor.proto"},
			Syntax:     proto.String("proto2"),
			MessageType: []*descriptorpb.DescriptorProto{{
				Name: proto.String("FraudRule"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{Name: proto.String("max_refund_cents"), Number: proto.Int32(1), Type: descriptorpb.FieldDescriptorProto_TYPE_INT64.Enum(), Label: opt},
				},
			}},
			Service: []*descriptorpb.ServiceDescriptorProto{{Name: proto.String("InternalBackofficeService")}},
			Extension: []*descriptorpb.FieldDescriptorProto{{
				Name: proto.String("fraud_rule"), Number: proto.Int32(privateExtension), Label: opt,
				Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".acme.internal.FraudRule"),
				Extendee: proto.String(".google.protobuf.FieldOptions"),
			}},
		}
		fd, err := protodesc.NewFile(fdp, protoregistry.GlobalFiles)
		if err != nil {
			panic(err)
		}
		if err := protoregistry.GlobalFiles.RegisterFile(fd); err != nil {
			panic(err)
		}
		if err := protoregistry.GlobalTypes.RegisterExtension(dynamicpb.NewExtensionType(fd.Extensions().Get(0))); err != nil {
			panic(err)
		}
	})
}

// Reflection must not serve a private .proto file of the binary through the
// extension queries: listing the extensions of a descriptor option, then
// asking for the file that declares one.
func TestReflectionExtensionsStayPrivate(t *testing.T) {
	registerPrivateProto(t)
	on := true
	h := start(t, shopServer(t), Settings{Reflection: &on})
	stream, err := reflectionv1.NewServerReflectionClient(h.conn).ServerReflectionInfo(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ask := func(req *reflectionv1.ServerReflectionRequest) *reflectionv1.ServerReflectionResponse {
		t.Helper()
		if err := stream.Send(req); err != nil {
			t.Fatal(err)
		}
		res, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	served := func(res *reflectionv1.ServerReflectionResponse) []string {
		t.Helper()
		var names []string
		for _, raw := range res.GetFileDescriptorResponse().GetFileDescriptorProto() {
			var f descriptorpb.FileDescriptorProto
			if err := proto.Unmarshal(raw, &f); err != nil {
				t.Fatal(err)
			}
			names = append(names, f.GetName())
		}
		return names
	}

	// The private file is linked into the binary...
	if _, err := protoregistry.GlobalTypes.FindExtensionByNumber("google.protobuf.FieldOptions", privateExtension); err != nil {
		t.Fatal(err)
	}
	// ...but not listed...
	for _, typ := range []string{"google.protobuf.FieldOptions", "google.protobuf.MessageOptions", "google.protobuf.FileOptions"} {
		res := ask(&reflectionv1.ServerReflectionRequest{MessageRequest: &reflectionv1.ServerReflectionRequest_AllExtensionNumbersOfType{AllExtensionNumbersOfType: typ}})
		if nums := res.GetAllExtensionNumbersResponse().GetExtensionNumber(); slices.Contains(nums, privateExtension) {
			t.Fatalf("private extension listed for %s: %v", typ, nums)
		}
	}
	// ...nor served by number, by file name or by symbol.
	for _, req := range []*reflectionv1.ServerReflectionRequest{
		{MessageRequest: &reflectionv1.ServerReflectionRequest_FileContainingExtension{FileContainingExtension: &reflectionv1.ExtensionRequest{ContainingType: "google.protobuf.FieldOptions", ExtensionNumber: privateExtension}}},
		{MessageRequest: &reflectionv1.ServerReflectionRequest_FileByFilename{FileByFilename: privateProto}},
		{MessageRequest: &reflectionv1.ServerReflectionRequest_FileContainingSymbol{FileContainingSymbol: "acme.internal.InternalBackofficeService"}},
		{MessageRequest: &reflectionv1.ServerReflectionRequest_FileContainingSymbol{FileContainingSymbol: "acme.internal.fraud_rule"}},
	} {
		res := ask(req)
		if res.GetErrorResponse() == nil || slices.Contains(served(res), privateProto) {
			t.Fatalf("private file served for %v: %v", req, served(res))
		}
	}

	// The extensions of the public files linked into the binary still are.
	var public []int32
	protoregistry.GlobalTypes.RangeExtensionsByMessage("google.protobuf.FeatureSet", func(xt protoreflect.ExtensionType) bool {
		if publicExtension(xt) {
			public = append(public, int32(xt.TypeDescriptor().Number()))
		}
		return true
	})
	res := ask(&reflectionv1.ServerReflectionRequest{MessageRequest: &reflectionv1.ServerReflectionRequest_AllExtensionNumbersOfType{AllExtensionNumbersOfType: "google.protobuf.FeatureSet"}})
	t.Logf("public extensions of FeatureSet: %v", public)
	if got := res.GetAllExtensionNumbersResponse().GetExtensionNumber(); len(got) != len(public) {
		t.Fatalf("public extensions of FeatureSet: %v, want %v", got, public)
	}
	for _, n := range public {
		res := ask(&reflectionv1.ServerReflectionRequest{MessageRequest: &reflectionv1.ServerReflectionRequest_FileContainingExtension{FileContainingExtension: &reflectionv1.ExtensionRequest{ContainingType: "google.protobuf.FeatureSet", ExtensionNumber: n}}})
		if len(served(res)) == 0 {
			t.Fatalf("public extension %d: %v", n, res)
		}
	}
}

func TestExtensionsResolver(t *testing.T) {
	registerPrivateProto(t)
	e := extensions{protoregistry.GlobalTypes}
	if _, err := e.FindExtensionByNumber("google.protobuf.FieldOptions", privateExtension); err != protoregistry.NotFound {
		t.Fatalf("by number: %v", err)
	}
	if _, err := e.FindExtensionByName("acme.internal.fraud_rule"); err != protoregistry.NotFound {
		t.Fatalf("by name: %v", err)
	}
	if _, err := e.FindExtensionByName("no.such.extension"); err != protoregistry.NotFound {
		t.Fatalf("unknown: %v", err)
	}
	e.RangeExtensionsByMessage("google.protobuf.FieldOptions", func(xt protoreflect.ExtensionType) bool {
		if !publicExtension(xt) {
			t.Fatalf("private extension listed: %v", xt.TypeDescriptor().FullName())
		}
		return true
	})
}
