package model

import "strings"

// PackageName is the name of the generated package that lives in a directory
// called dir: its ASCII letters, digits and underscores, lowercase, without
// hyphens and without leading digits ("dovela-gen" is "dovelagen"). A name
// with nothing left, or "pkg", becomes "dovelagen". The generator names the
// package with it, and the validation of dovela.json checks the same name.
func PackageName(dir string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(dir) {
		switch {
		case r == '_' || r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r >= '0' && r <= '9' && b.Len() > 0:
			b.WriteRune(r)
		}
	}
	if n := b.String(); n != "" && n != "pkg" {
		return n
	}
	return "dovelagen"
}
