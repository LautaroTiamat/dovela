package oidcdovela

// Apart from docs_test.go, whose helpers take the real *testing.T: see
// .clusterfuzzlite/build.sh.

import "testing"

// The sign-in cookie, the only input of Finish besides the provider's, is
// never trusted: whatever it holds, open fails or returns a local path.
func FuzzDocsCookie(f *testing.F) {
	d, err := NewDocsSignIn(Settings{Docs: DocsSettings{ClientID: "c", RedirectURL: "http://localhost/cb", Issuer: "http://localhost"}})
	if err != nil {
		f.Fatal(err)
	}
	good, _ := d.seal(flow{State: "s", Nonce: "n", Verifier: "v", ReturnTo: "/_dovela/"})
	f.Add(good)
	f.Add("")
	f.Add("AAAA")
	f.Fuzz(func(t *testing.T, value string) {
		fl, err := d.open(value)
		if err == nil && !localPath(fl.ReturnTo) {
			t.Fatalf("open returned the return path %q", fl.ReturnTo)
		}
	})
}
