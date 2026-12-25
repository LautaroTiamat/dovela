package grpcdovela

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"

	"github.com/LautaroTiamat/dovela"
)

// TestContractOfV120 compares the contract that the default settings give
// with the one that v1.2.0 gave for the same applications: the .proto text
// and the file descriptor that reflection serves (in hexadecimal), byte for
// byte. The files of
// testdata/v1.2.0 were recorded with the code of v1.2.0 (commit 43a7c6f) and
// are never recorded again: an operation that a release already published
// keeps its method, its messages, its fields and their numbers.
//
// The applications are the shop of the other tests, which has a stream of
// events, and the depot, whose first operations are the ones that v1.2.0
// leaves out and whose later ones use types named like the messages that
// those operations get when a setting publishes them.
func TestContractOfV120(t *testing.T) {
	for name, srv := range map[string]*dovela.Server{
		"shop":  shopServer(t),
		"depot": depotServer(t, &depot{}, testSettings(apiKey)),
	} {
		text, err := Proto(srv, Settings{})
		if err != nil {
			t.Fatal(err)
		}
		c, err := describe(srv.App(), srv.Operations(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		desc, err := proto.MarshalOptions{Deterministic: true}.Marshal(protodesc.ToFileDescriptorProto(c.desc))
		if err != nil {
			t.Fatal(err)
		}
		for file, got := range map[string][]byte{name + ".proto": []byte(text), name + ".desc.hex": []byte(hex.EncodeToString(desc) + "\n")} {
			path := filepath.Join("testdata", "v1.2.0", file)
			if os.Getenv("GRPCDOVELA_RECORD_V120") == "1" {
				// Only ever run on the code of v1.2.0.
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%s is not the contract of v1.2.0:\n%s", file, got)
			}
		}
	}
}
