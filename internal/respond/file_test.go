package respond

import (
	"mime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/internal/textclean"
)

func TestFileName(t *testing.T) {
	long := strings.Repeat("a", 300) + ".pdf"
	for in, want := range map[string]string{
		"report.pdf":                        "report.pdf",
		"piezas 2026.csv":                   "piezas 2026.csv",
		"../../etc/passwd":                  "passwd",
		`C:\Users\x\Órdenes de trabajo.pdf`: "Órdenes de trabajo.pdf",
		"report.pdf\x00.html":               "report.pdf_.html",
		"a\r\nb.csv":                        "a__b.csv",
		"\u202egpj.exe":                     "_gpj.exe",
		"a\u200bb.txt":                      "a_b.txt",
		"a\u2028b.txt":                      "a_b.txt",
		`rótulo:10×15?.pdf`:                 "rótulo_10×15_.pdf",
		`a<b>c|d*e"f.txt`:                   "a_b_c_d_e_f.txt",
		"bad\xffutf8.txt":                   "bad_utf8.txt",
		" .hidden. ":                        "hidden",
		"..":                                "",
		". .":                               "",
		"dir/":                              "",
		"":                                  "",
		long:                                strings.Repeat("a", 251) + ".pdf",
		strings.Repeat("é", 200):            strings.Repeat("é", 127),
	} {
		if got := FileName(in); got != want {
			t.Errorf("FileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDisposition(t *testing.T) {
	for _, c := range []struct {
		name   string
		inline bool
		want   string
	}{
		{"piezas 2026.csv", false, `attachment; filename="piezas 2026.csv"`},
		{"report.pdf", true, `inline; filename="report.pdf"`},
		{"", false, "attachment"},
		{"", true, "inline"},
		{"Órdenes de trabajo.pdf", false, `attachment; filename="_rdenes de trabajo.pdf"; filename*=UTF-8''%C3%93rdenes%20de%20trabajo.pdf`},
		{"r_tulo_10×15_.pdf", false, `attachment; filename="r_tulo_10_15_.pdf"; filename*=UTF-8''r_tulo_10%C3%9715_.pdf`},
		{`a"b%41.csv`, false, `attachment; filename="a_b_41.csv"; filename*=UTF-8''a%22b%2541.csv`},
		{`x;filename=evil.exe;.pdf`, false, `attachment; filename="x_filename=evil.exe_.pdf"; filename*=UTF-8''x%3Bfilename%3Devil.exe%3B.pdf`},
		{`a\b.txt`, false, `attachment; filename="a_b.txt"; filename*=UTF-8''a%5Cb.txt`},
	} {
		if got := Disposition(c.name, c.inline); got != c.want {
			t.Errorf("Disposition(%q, %v) = %s, want %s", c.name, c.inline, got, c.want)
		}
	}
}

func TestPassive(t *testing.T) {
	for _, mt := range []string{"application/pdf", "text/plain", "text/csv", "image/png", "image/jpeg", "image/gif", "image/webp", "image/avif"} {
		if !Passive(mt) {
			t.Errorf("%s is passive", mt)
		}
	}
	for _, mt := range []string{"text/html", "application/xhtml+xml", "image/svg+xml", "text/xml", "application/xml", "text/javascript",
		"application/javascript", "application/octet-stream", "application/json", "", "TEXT/PLAIN"} {
		if Passive(mt) {
			t.Errorf("%s is not passive", mt)
		}
	}
}

// Whatever the name, the header is one valid Content-Disposition with one
// file name: no line break or NUL, an ASCII fallback without quotes,
// backslashes, semicolons or %, and a filename* that decodes to the name.
func FuzzDisposition(f *testing.F) {
	for _, s := range []string{"report.pdf", "../../a\x00.html", "x\";filename=evil.exe;.pdf", "\u202egpj.exe", "résumé 'q'.pdf", "a\u2028b", "\xff\xfe"} {
		f.Add(s, false)
	}
	f.Fuzz(func(t *testing.T, name string, inline bool) {
		n := FileName(name)
		if !utf8.ValidString(n) || len(n) > maxFileName || strings.ContainsAny(n, `/\<>:"|?*`) {
			t.Fatalf("FileName(%q) = %q", name, n)
		}
		for _, r := range n {
			if textclean.Hidden(r) {
				t.Fatalf("FileName(%q) = %q keeps %U", name, n, r)
			}
		}
		d := Disposition(n, inline)
		if strings.ContainsAny(d, "\r\n\x00") {
			t.Fatalf("Disposition(%q) = %q", n, d)
		}
		want := "attachment"
		if inline {
			want = "inline"
		}
		kind, params, err := mime.ParseMediaType(d)
		if err != nil || kind != want {
			t.Fatalf("Disposition(%q) = %q: %s %v", n, d, kind, err)
		}
		if n == "" {
			if len(params) != 0 {
				t.Fatalf("Disposition(%q) = %q", n, d)
			}
			return
		}
		if got := params["filename"]; got != n {
			t.Fatalf("Disposition(%q) = %q names %q", n, d, got)
		}
		_, fallback, _ := strings.Cut(d, `filename="`)
		fallback, _, _ = strings.Cut(fallback, `"`)
		if strings.ContainsAny(fallback, `\;%`) {
			t.Fatalf("fallback %q of %q", fallback, d)
		}
		for i := 0; i < len(fallback); i++ {
			if fallback[i] < 0x20 || fallback[i] > 0x7e {
				t.Fatalf("fallback %q of %q", fallback, d)
			}
		}
	})
}
