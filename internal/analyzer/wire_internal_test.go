package analyzer

import "testing"

func TestExportName(t *testing.T) {
	for in, want := range map[string]string{
		"":     "Value",
		"_":    "Value",
		"__":   "Value",
		"_ttl": "Ttl",
		"ttl":  "Ttl",
		"TTL":  "TTL",
		"ñame": "Ñame",
		"名字":   "X名字",
	} {
		if got := exportName(in); got != want {
			t.Errorf("exportName(%q) = %q, want %q", in, got, want)
		}
	}
}

// Positions of package errors may come with Windows paths, whose drive letter
// is followed by a colon too.
func TestParseErrPos(t *testing.T) {
	for _, c := range []struct {
		root, pos, file string
		line, col       int
	}{
		{"/app", "/app/internal/domain/x.go:12:3", "internal/domain/x.go", 12, 3},
		{"/app", "/app/internal/domain/x.go:12", "internal/domain/x.go", 12, 0},
		{"/elsewhere", `C:\app\internal\x.go:12:3`, `C:\app\internal\x.go`, 12, 3},
		{"/elsewhere", `C:\app\internal\x.go`, `C:\app\internal\x.go`, 1, 0},
		{"/app", "/app/go.mod", "go.mod", 1, 0},
	} {
		p := parseErrPos(c.root, c.pos)
		if p.Filename != c.file || p.Line != c.line || p.Column != c.col {
			t.Errorf("parseErrPos(%q) = %s:%d:%d, want %s:%d:%d", c.pos, p.Filename, p.Line, p.Column, c.file, c.line, c.col)
		}
	}
}
