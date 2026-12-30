package grpcdovela

import (
	"bytes"
	"testing"
)

func FuzzClientCAParse(f *testing.F) {
	const cert = "-----BEGIN CERTIFICATE-----\nMIIBhTCCASugAwIBAgIQIRi6zePL6mKjOipn+dNuaTAKBggqhkjOPQQDAjASMRAw\nDgYDVQQKEwdBY21lIENvMB4XDTE3MTAyMDE5NDMwNloXDTE4MTAyMDE5NDMwNlow\nEjEQMA4GA1UEChMHQWNtZSBDbzBZMBMGByqGSM49AgEGCCqGSM49AwEHA0IABD0d\n7VNhbWvZLWPuj/RtHFjvtJBEwOkhbN/BnnE8rnZR8+sbwnc/KhCk3FhnpHZnQz7B\n5aETbbIgmuvewdjvSBSjYzBhMA4GA1UdDwEB/wQEAwICpDATBgNVHSUEDDAKBggr\nBgEFBQcDATAPBgNVHRMBAf8EBTADAQH/MCkGA1UdEQQiMCCCDmxvY2FsaG9zdDo1\nNDUzgg4xMjcuMC4wLjE6NTQ1MzAKBggqhkjOPQQDAgNIADBFAiEA2zpJEPQyz6/l\nWf86aX6PepsntZv2GYlA5UpabfT2EZICICpJ5h/iI+i341gBmLiAFQOyTDT+/wQc\n6MF9+Yw1Yy0t\n-----END CERTIFICATE-----\n"
	f.Add([]byte(cert))
	f.Add([]byte(cert + cert[:200]))
	f.Add([]byte("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"))
	f.Add([]byte("-----BEGIN X-----\n-----END X-----\n" + cert))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		pool, n, err := parseCAs(data)
		if err != nil {
			if pool != nil || n != 0 {
				t.Fatalf("an error with a pool of %d", n)
			}
			return
		}
		// A version is used only with certificates, each one whole.
		if pool == nil || n == 0 || bytes.Count(data, pemBegin) < n {
			t.Fatalf("accepted with %d certificates", n)
		}
	})
}
