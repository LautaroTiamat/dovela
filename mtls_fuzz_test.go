package dovela

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"
)

func FuzzParseCAs(f *testing.F) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		f.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fuzz"}, NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		f.Fatal(err)
	}
	good := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	for _, s := range [][]byte{good, good[:len(good)/2], append(slices.Clone(good), good...), []byte("-----BEGIN CERTIFICATE-----\n-----END CERTIFICATE-----\n"), nil, []byte("-----BEGIN")} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		pool, n, err := parseCAs(b)
		if (err == nil) != (pool != nil) || (err == nil) != (n > 0) {
			t.Fatalf("pool %t, %d certificates, error %v", pool != nil, n, err)
		}
		if err == nil && strings.Contains(string(b[strings.LastIndex(string(b), "-----END")+1:]), "-----BEGIN") {
			t.Fatalf("accepted a file that ends inside a block")
		}
	})
}
