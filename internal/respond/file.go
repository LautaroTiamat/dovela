package respond

import (
	"strings"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/internal/textclean"
)

// maxFileName is the longest file name, in bytes, that Content-Disposition
// carries: what most file systems accept.
const maxFileName = 255

// maxExtension is the longest extension, in bytes and with its dot, that
// FileName keeps when it shortens a name.
const maxExtension = 16

// FileName returns name reduced to a safe base name:
//
//   - only the part after the last / or \ (no directories);
//   - control and format characters (bidirectional overrides among them),
//     line and paragraph separators and invalid UTF-8 replaced by _, never
//     dropped, so that "report.pdf\x00.html" does not become
//     "report.pdf.html";
//   - the characters that Windows refuses in names (<>:"|?*) replaced by _;
//   - no leading or trailing spaces or dots;
//   - at most 255 bytes, keeping an extension of up to 16 bytes.
//
// It returns "" when nothing is left. The extension is not compared with the
// media type of the file.
func FileName(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = textclean.Clean(name, "_", 0)
	if strings.ContainsAny(name, `<>:"|?*`) {
		name = strings.Map(func(r rune) rune {
			if strings.ContainsRune(`<>:"|?*`, r) {
				return '_'
			}
			return r
		}, name)
	}
	name = strings.Trim(name, " .")
	if len(name) > maxFileName {
		ext := ""
		if i := strings.LastIndexByte(name, '.'); i > 0 && len(name)-i <= maxExtension {
			ext = name[i:]
		}
		cut := maxFileName - len(ext)
		for cut > 0 && !utf8.RuneStart(name[cut]) {
			cut--
		}
		name = strings.TrimRight(name[:cut], " .") + ext
	}
	return name
}

// Disposition returns the Content-Disposition of a file: inline or
// attachment, with name (already reduced by FileName) as an ASCII filename
// and, when that fallback differs from name, as filename* (RFC 6266, RFC
// 8187). An empty name gives the disposition alone.
func Disposition(name string, inline bool) string {
	d := "attachment"
	if inline {
		d = "inline"
	}
	if name == "" {
		return d
	}
	ascii := asciiName(name)
	out := d + `; filename="` + ascii + `"`
	if ascii != name {
		out += "; filename*=UTF-8''" + extValue(name)
	}
	return out
}

// asciiName is the fallback for clients without RFC 8187: printable ASCII,
// with _ in place of every other rune and of the characters that some
// clients mishandle inside a quoted string: the quote and the backslash of
// quoted-string, the semicolon (clients that split the header without
// honoring quotes) and % (clients that decode %xx).
func asciiName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' || r == ';' || r == '%' {
			b.WriteByte('_')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// extValue percent-encodes s as the value of an ext-value (RFC 8187 §3.2.1):
// attr-char as it is, every other byte as %XX.
func extValue(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$&+-.^_`|~", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}

// Passive reports whether browsers show a file of media type mt (lower case,
// without parameters) without running anything from it, so that it may be
// shown inline on the API's origin. Every other type, HTML, SVG, XML and
// JavaScript among them, is active: it is always an attachment.
func Passive(mt string) bool {
	switch mt {
	case "application/pdf", "text/plain", "text/csv",
		"image/png", "image/jpeg", "image/gif", "image/webp", "image/avif":
		return true
	}
	return false
}
