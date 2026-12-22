package main

import (
	"bytes"
	"errors"
	"fmt"
	"html"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/alecthomas/chroma/v2"
	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Kinds of document.
const (
	kindReadme    = "readme"    // README.md, README.es.md: Getting started
	kindIndex     = "index"     // docs/README.md, docs/es/README.md: the docs overview
	kindDoc       = "doc"       // docs/*.md, docs/es/*.md, the contributing guides
	kindChangelog = "changelog" // CHANGELOG.md, in English on both sites
	kindPolicy    = "policy"    // .github/SECURITY.md: GitHub shows it, the site links to it
)

// doc is one document of the repository.
type doc struct {
	path     string // relative to the root, with slashes
	lang     string // "en" or "es"
	kind     string
	slug     string // the last element of its URL
	title    string
	text     string
	headings []heading
}

type heading struct {
	Level  int
	Anchor string
	Text   string
}

// url is the path of a published document below the base, or "".
func (d *doc) url(lang string) string {
	switch d.kind {
	case kindReadme:
		return lang + "/docs/getting-started/"
	case kindIndex:
		return lang + "/docs/"
	case kindDoc:
		return lang + "/docs/" + d.slug + "/"
	case kindChangelog:
		return lang + "/changelog/"
	}
	return ""
}

// corpus is every document, by path.
type corpus struct {
	root string
	docs map[string]*doc
}

func loadDocs(root string) (*corpus, error) {
	c := &corpus{root: root, docs: map[string]*doc{}}
	var errs []error
	add := func(p, lang, kind, slug string) {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
		if err != nil {
			errs = append(errs, err)
			return
		}
		d := &doc{path: p, lang: lang, kind: kind, slug: slug, text: strings.ReplaceAll(string(data), "\r\n", "\n")}
		d.title = title(d.text)
		c.docs[p] = d
	}
	add("README.md", "en", kindReadme, "getting-started")
	add("README.es.md", "es", kindReadme, "getting-started")
	add("docs/README.md", "en", kindIndex, "")
	add("docs/es/README.md", "es", kindIndex, "")
	add(".github/CONTRIBUTING.md", "en", kindDoc, "contributing")
	add("docs/es/CONTRIBUTING.md", "es", kindDoc, "contributing")
	add("CHANGELOG.md", "en", kindChangelog, "changelog")
	add(".github/SECURITY.md", "en", kindPolicy, "")
	en, err := filepath.Glob(filepath.Join(root, "docs", "*.md"))
	if err != nil {
		return nil, err
	}
	for _, p := range en {
		name := filepath.Base(p)
		if name == "README.md" {
			continue
		}
		slug := strings.ToLower(strings.ReplaceAll(strings.TrimSuffix(name, ".md"), "_", "-"))
		add("docs/"+name, "en", kindDoc, slug)
		add("docs/es/"+name, "es", kindDoc, slug)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	// The headings, with the anchors the renderer gives them.
	for _, d := range c.docs {
		root, src := parse(d.text, nil)
		d.headings = headings(root, src)
	}
	return c, nil
}

// pair is the version of d in lang: itself, its translation, or itself when it
// has none (the changelog).
func (c *corpus) pair(d *doc, lang string) *doc {
	if d.lang == lang {
		return d
	}
	for _, o := range c.docs {
		if o.lang == lang && o.kind == d.kind && o.slug == d.slug {
			return o
		}
	}
	return d
}

// anchorIn is the anchor of the heading of to at the place of anchor in from:
// a translation keeps its headings in the same order.
func anchorIn(from, to *doc, anchor string) string {
	if from == to || anchor == "" {
		return anchor
	}
	i := slices.IndexFunc(from.headings, func(h heading) bool { return h.Anchor == anchor })
	if i < 0 || i >= len(to.headings) {
		return anchor
	}
	return to.headings[i].Anchor
}

// title is the text of the first level-1 heading.
func title(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, "# ") {
			return plain(strings.TrimSpace(l[2:]))
		}
	}
	return ""
}

var (
	linkRe     = regexp.MustCompile(`\[([^\]]*)\]\(([^)\s]+)\)`)
	inlineRe   = regexp.MustCompile("`([^`]*)`")
	langLineRe = regexp.MustCompile(`(?m)^(\*\*English\*\*|\[English\]\([^)]*\)) · (\*\*Español\*\*|\[Español\]\([^)]*\))\n\n?`)
	// badgeLineRe is a line of linked images only: the badges of the READMEs,
	// served by other sites that the CSP of the website does not allow.
	badgeLineRe = regexp.MustCompile(`(?m)^\[!\[[^\]]*\]\([^)\s]+\)\]\([^)\s]+\)( \[!\[[^\]]*\]\([^)\s]+\)\]\([^)\s]+\))*\n\n?`)
)

// plain is the text of a heading as GitHub reads it to build its anchor.
func plain(s string) string {
	s = linkRe.ReplaceAllString(s, "$1")
	return inlineRe.ReplaceAllString(s, "$1")
}

// slug is GitHub's anchor for a heading: the links of the documents use them.
func slug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Mn, r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

// githubIDs gives headings GitHub's anchors, numbered when repeated.
type githubIDs struct{ seen map[string]int }

func (g *githubIDs) Generate(value []byte, _ ast.NodeKind) []byte {
	a := slug(plain(string(value)))
	if n := g.seen[a]; n > 0 {
		g.seen[a] = n + 1
		a = fmt.Sprintf("%s-%d", a, n)
	} else {
		g.seen[a] = 1
	}
	return []byte(a)
}

func (g *githubIDs) Put(value []byte) { g.seen[string(value)]++ }

var md = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithParserOptions(parser.WithAutoHeadingID()),
	goldmark.WithRendererOptions(renderer.WithNodeRenderers(util.Prioritized(codeRenderer{}, 100))),
)

// parse reads a document, without the line that links its other language
// (the site has its own switch) and without its badges. The transform, when
// given, runs on the tree.
func parse(s string, transform func(ast.Node, []byte)) (ast.Node, []byte) {
	src := []byte(badgeLineRe.ReplaceAllString(langLineRe.ReplaceAllString(s, ""), ""))
	ctx := parser.NewContext(parser.WithIDs(&githubIDs{seen: map[string]int{}}))
	root := md.Parser().Parse(text.NewReader(src), parser.WithContext(ctx))
	if transform != nil {
		transform(root, src)
	}
	return root, src
}

func headings(root ast.Node, src []byte) []heading {
	var hs []heading
	_ = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if h, ok := n.(*ast.Heading); ok && entering {
			id, _ := h.AttributeString("id")
			idb, _ := id.([]byte)
			hs = append(hs, heading{Level: h.Level, Anchor: string(idb), Text: textOf(h, src)})
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return hs
}

// textOf is the plain text of a node: its words, inline code included, code
// blocks left out.
func textOf(n ast.Node, src []byte) string {
	var b strings.Builder
	_ = ast.Walk(n, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			if n.Kind() == ast.KindParagraph || n.Kind() == ast.KindListItem || n.Kind() == ast.KindHeading {
				b.WriteByte(' ')
			}
			return ast.WalkContinue, nil
		}
		switch t := n.(type) {
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			b.Write(t.Segment.Value(src))
			if t.SoftLineBreak() || t.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(t.Value)
		}
		if n.Kind().String() == "TableCell" {
			b.WriteByte(' ')
		}
		return ast.WalkContinue, nil
	})
	return strings.Join(strings.Fields(b.String()), " ")
}

// target is where a link of a document leads.
type target struct {
	doc    *doc   // another document, or nil
	file   string // a file or directory of the repository, when doc is nil
	dir    bool
	anchor string
	url    string // an absolute URL, kept as it is
}

func (c *corpus) resolve(from *doc, link string) (target, error) {
	if strings.Contains(link, "://") || strings.HasPrefix(link, "mailto:") {
		return target{url: link}, nil
	}
	p, anchor, _ := strings.Cut(link, "#")
	to := from
	if p != "" {
		file := path.Clean(path.Join(path.Dir(from.path), p))
		if strings.HasPrefix(file, "../") {
			return target{}, fmt.Errorf("%s leaves the repository", link)
		}
		d, ok := c.docs[file]
		if !ok {
			info, err := os.Stat(filepath.Join(c.root, filepath.FromSlash(file)))
			if err != nil {
				return target{}, fmt.Errorf("%s: %s does not exist", link, file)
			}
			return target{file: file, dir: info.IsDir(), anchor: anchor}, nil
		}
		to = d
	}
	if anchor != "" && !slices.ContainsFunc(to.headings, func(h heading) bool { return h.Anchor == anchor }) {
		return target{}, fmt.Errorf("%s: %s has no heading #%s", link, to.path, anchor)
	}
	return target{doc: to, anchor: anchor}, nil
}

// href is where a link of from leads on the site of lang.
func (c *corpus) href(s *site, from *doc, lang, link string) (string, bool, error) {
	if strings.HasPrefix(link, "#") {
		return link, false, nil
	}
	t, err := c.resolve(from, link)
	if err != nil {
		return "", false, err
	}
	if t.url != "" {
		return t.url, !strings.HasPrefix(t.url, s.base), nil
	}
	var to string
	external := false
	switch {
	case t.doc != nil && t.doc.url(lang) != "":
		d := c.pair(t.doc, lang)
		to = s.path + d.url(lang)
		if d == from {
			to = ""
		}
		if a := anchorIn(t.doc, d, t.anchor); a != "" {
			to += "#" + a
		}
		if to == "" {
			to = "#"
		}
		return to, false, nil
	case t.doc != nil:
		to, external = s.repo+"/blob/"+s.ref+"/"+t.doc.path, true
	case t.dir:
		to, external = s.repo+"/tree/"+s.ref+"/"+t.file, true
	default:
		to, external = s.repo+"/blob/"+s.ref+"/"+t.file, true
	}
	if t.anchor != "" {
		to += "#" + t.anchor
	}
	return to, external, nil
}

// rendered is a document as HTML.
type rendered struct {
	html     string
	toc      []heading // levels 2 and 3
	sections []section // for the search
	summary  string    // the first paragraph, for the description
}

type section struct {
	heading string
	anchor  string
	text    string
}

// render turns d into the HTML of the site of lang: links between documents
// become links between pages, other relative links go to the repository.
func (c *corpus) render(s *site, d *doc, lang string) (rendered, error) {
	var errs []error
	root, src := parse(d.text, func(root ast.Node, src []byte) {
		_ = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
			l, ok := n.(*ast.Link)
			if !ok || !entering {
				return ast.WalkContinue, nil
			}
			to, ext, err := c.href(s, d, lang, string(l.Destination))
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", d.path, err))
				return ast.WalkContinue, nil
			}
			l.Destination = []byte(to)
			if ext {
				l.SetAttributeString("class", []byte("ext"))
				l.SetAttributeString("rel", []byte("noopener"))
			}
			return ast.WalkContinue, nil
		})
	})
	if err := errors.Join(errs...); err != nil {
		return rendered{}, err
	}
	var r rendered
	// The title is the page's own heading, outside the content.
	if first := root.FirstChild(); first != nil {
		if h, ok := first.(*ast.Heading); ok && h.Level == 1 {
			root.RemoveChild(root, h)
		}
	}
	cur := &section{}
	for n := root.FirstChild(); n != nil; n = n.NextSibling() {
		if h, ok := n.(*ast.Heading); ok {
			if h.Level <= 3 {
				r.sections = append(r.sections, *cur)
				id, _ := h.AttributeString("id")
				idb, _ := id.([]byte)
				cur = &section{heading: textOf(h, src), anchor: string(idb)}
				if h.Level >= 2 {
					r.toc = append(r.toc, heading{Level: h.Level, Anchor: string(idb), Text: textOf(h, src)})
				}
			}
			continue
		}
		t := textOf(n, src)
		if r.summary == "" && n.Kind() == ast.KindParagraph {
			r.summary = t
		}
		if cur.text != "" && t != "" {
			cur.text += " "
		}
		cur.text += t
	}
	r.sections = append(r.sections, *cur)
	var buf bytes.Buffer
	if err := md.Renderer().Render(&buf, src, root); err != nil {
		return rendered{}, err
	}
	r.html = decorate(buf.String(), lang)
	return r, nil
}

var headingRe = regexp.MustCompile(`<h([2-4]) id="([^"]+)">`)

// decorate wraps tables so they scroll on their own, and gives headings a
// link to themselves.
func decorate(s, lang string) string {
	s = strings.ReplaceAll(s, "<table>", `<div class="table-wrap"><table>`)
	s = strings.ReplaceAll(s, "</table>", "</table></div>")
	label := html.EscapeString(ui[lang]["anchor"])
	s = headingRe.ReplaceAllString(s, `<h$1 id="$2"><a class="anchor" href="#$2" aria-label="`+label+`">#</a>`)
	return s
}

// codeRenderer draws code blocks: highlighted by chroma with classes, under a
// bar with the language and a copy button.
type codeRenderer struct{}

func (codeRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindFencedCodeBlock, renderCode)
	reg.Register(ast.KindCodeBlock, renderCode)
}

func renderCode(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	lang := ""
	if f, ok := n.(*ast.FencedCodeBlock); ok {
		lang = string(f.Language(src))
	}
	var code strings.Builder
	lines := n.Lines()
	for i := range lines.Len() {
		seg := lines.At(i)
		code.Write(seg.Value(src))
	}
	_, _ = w.WriteString(codeBlock(code.String(), lang))
	return ast.WalkSkipChildren, nil
}

var formatter = chromahtml.New(chromahtml.WithClasses(true), chromahtml.PreventSurroundingPre(true))

// codeBlock is the HTML of a block of code. The copy button's label comes
// from the page (site.js), so the same HTML serves both languages.
func codeBlock(code, lang string) string {
	var b strings.Builder
	label := map[string]string{"sh": "shell", "": "text"}[lang]
	if label == "" {
		label = lang
	}
	fmt.Fprintf(&b, `<div class="code" data-lang="%s"><div class="code-bar"><span class="code-lang">%s</span><button type="button" class="copy" data-copy hidden><svg class="i" aria-hidden="true"><use href="#i-copy"/></svg><span class="copy-label"></span></button></div><pre><code>`, html.EscapeString(label), html.EscapeString(label))
	lexer := lexers.Get(lang)
	if lang == "" || lang == "text" || lexer == nil {
		b.WriteString(html.EscapeString(code))
	} else {
		it, err := chroma.Coalesce(lexer).Tokenise(nil, code)
		if err != nil {
			b.WriteString(html.EscapeString(code))
		} else {
			var hb bytes.Buffer
			if err := formatter.Format(&hb, chromaStyle, it); err != nil {
				b.WriteString(html.EscapeString(code))
			} else {
				b.WriteString(strings.TrimRight(hb.String(), "\n"))
			}
		}
	}
	b.WriteString("</code></pre></div>")
	return b.String()
}

// chromaStyle is only needed by the formatter's API: with classes, the colors
// come from site.css.
var chromaStyle = chroma.MustNewStyle("dovela", chroma.StyleEntries{chroma.Background: "bg:#ffffff"})

// renderHTML renders a part of a tree (for the home page).
func renderHTML(n ast.Node, src []byte) string {
	var buf bytes.Buffer
	if err := md.Renderer().Render(&buf, src, n); err != nil {
		return ""
	}
	return buf.String()
}
