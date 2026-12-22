//go:build ignore

// Command wiki builds the GitHub wiki of the repository from its documents, and
// checks that the documentation holds together. The wiki is generated, never
// edited by hand: the documents in the repository are the source.
//
//	go run scripts/wiki/wiki.go -check             # what CI runs
//	go run scripts/wiki/wiki.go -out <dir>         # writes the pages
//
// Run it from the root of the repository. It reads README.md and README.es.md,
// docs/*.md and their Spanish versions in docs/es/, .github/CONTRIBUTING.md,
// .github/SECURITY.md and CHANGELOG.md, and it fails when:
//
//   - a relative link points to a file that does not exist, or an anchor to a
//     heading that does not exist;
//   - an English document has no Spanish version in docs/es/ (or the other way
//     around), or the two do not have the same headings (by level, in order)
//     and the same number of code blocks.
//
// With -out it writes one page per document: Home and Inicio (the READMEs),
// one page per document in each language named after its title, Changelog,
// _Sidebar with both languages in the order of docs/README.md and
// docs/es/README.md, and _Footer. Links between documents become links between
// pages; links to anything else become links to the repository on GitHub.
package main

import (
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

var (
	out  = flag.String("out", "", "directory to write the wiki pages to")
	chk  = flag.Bool("check", false, "only check the documents")
	repo = flag.String("repo", "https://github.com/LautaroTiamat/dovela", "URL of the repository")
	ref  = flag.String("ref", "main", "branch, tag or commit that links to the repository point at")
)

// doc is one document of the repository.
type doc struct {
	path     string // relative to the root, with slashes
	lang     string // "en" or "es"
	page     string // wiki page name; empty when the document is not published
	title    string
	text     string
	headings []heading
	blocks   int
}

type heading struct {
	level  int
	anchor string
}

func main() {
	flag.Parse()
	if (*out == "") == !*chk {
		fmt.Fprintln(os.Stderr, "usage: go run scripts/wiki/wiki.go (-check | -out <dir>)")
		os.Exit(2)
	}
	docs, err := load()
	if err == nil {
		err = check(docs)
	}
	if err == nil && *out != "" {
		err = write(docs, *out)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if *chk {
		fmt.Printf("wiki: %d documents, links and translations are consistent\n", len(docs))
	}
}

// pairs lists the documents that have a version in each language: the
// English path and the Spanish one.
func pairs() ([][2]string, error) {
	en, err := filepath.Glob("docs/*.md")
	if err != nil {
		return nil, err
	}
	out := [][2]string{{"README.md", "README.es.md"}, {".github/CONTRIBUTING.md", "docs/es/CONTRIBUTING.md"}}
	for _, p := range en {
		p = filepath.ToSlash(p)
		out = append(out, [2]string{p, "docs/es/" + path.Base(p)})
	}
	return out, nil
}

func load() (map[string]*doc, error) {
	ps, err := pairs()
	if err != nil {
		return nil, err
	}
	docs := map[string]*doc{}
	var errs []error
	read := func(p, lang string) {
		data, err := os.ReadFile(p)
		if err != nil {
			errs = append(errs, err)
			return
		}
		d := &doc{path: p, lang: lang, text: strings.ReplaceAll(string(data), "\r\n", "\n")}
		d.title, d.headings, d.blocks = outline(d.text)
		docs[p] = d
	}
	for _, p := range ps {
		read(p[0], "en")
		read(p[1], "es")
	}
	read("CHANGELOG.md", "en")
	read(".github/SECURITY.md", "en") // checked, not published: GitHub shows it
	// Spanish documents without an English one.
	es, _ := filepath.Glob("docs/es/*.md")
	for _, p := range es {
		p = filepath.ToSlash(p)
		if _, ok := docs[p]; !ok {
			errs = append(errs, fmt.Errorf("%s: there is no English version (docs/%s)", p, path.Base(p)))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	// Page names: the title of the document, with the READMEs as the home
	// pages and the indexes of docs/ left out (they become the sidebar), as
	// is the security policy, which GitHub shows on its own.
	used := map[string]string{}
	for _, p := range slices.Sorted(maps.Keys(docs)) {
		d := docs[p]
		switch p {
		case "README.md":
			d.page = "Home"
		case "README.es.md":
			d.page = "Inicio"
		case "docs/README.md", "docs/es/README.md", ".github/SECURITY.md":
			continue
		default:
			d.page = pageName(d.title)
		}
		if other, ok := used[d.page]; ok {
			return nil, fmt.Errorf("%s and %s would be the same wiki page %q: give them different titles", other, p, d.page)
		}
		used[d.page] = p
	}
	return docs, nil
}

// outline returns the title (the first level-1 heading), the headings and the
// number of fenced code blocks of a document.
func outline(text string) (string, []heading, int) {
	var (
		title  string
		hs     []heading
		blocks int
		fence  string
		seen   = map[string]int{}
	)
	for _, l := range strings.Split(text, "\n") {
		t := strings.TrimSpace(l)
		if fence != "" {
			if strings.HasPrefix(t, fence) && strings.Trim(t, "`~") == "" {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			fence = t[:3]
			blocks++
			continue
		}
		level := len(l) - len(strings.TrimLeft(l, "#"))
		if level == 0 || level > 6 || len(l) == level || l[level] != ' ' {
			continue
		}
		text := plain(strings.TrimSpace(l[level:]))
		if level == 1 && title == "" {
			title = text
		}
		a := slug(text)
		if n := seen[a]; n > 0 {
			seen[a] = n + 1
			a = fmt.Sprintf("%s-%d", a, n)
		} else {
			seen[a] = 1
		}
		hs = append(hs, heading{level, a})
	}
	return title, hs, blocks
}

var (
	linkRe   = regexp.MustCompile(`\[([^\]]*)\]\(([^)\s]+)\)`)
	inlineRe = regexp.MustCompile("`([^`]*)`")
)

// plain is the text of a heading as GitHub reads it to build its anchor.
func plain(s string) string {
	s = linkRe.ReplaceAllString(s, "$1")
	s = inlineRe.ReplaceAllString(s, "$1")
	return s
}

// slug is GitHub's anchor for a heading.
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

func pageName(title string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ' || r == '-' || r == '(' || r == ')' {
			return r
		}
		return ' '
	}, title)), "-")
}

func check(docs map[string]*doc) error {
	var errs []error
	ps, _ := pairs()
	for _, p := range ps {
		en, es := docs[p[0]], docs[p[1]]
		if len(en.headings) != len(es.headings) {
			errs = append(errs, fmt.Errorf("%s has %d headings and %s %d: a translation keeps every heading", en.path, len(en.headings), es.path, len(es.headings)))
		} else {
			for i := range en.headings {
				if en.headings[i].level != es.headings[i].level {
					errs = append(errs, fmt.Errorf("%s: heading %d (#%s) is level %d, and in %s (#%s) level %d", en.path, i+1, en.headings[i].anchor, en.headings[i].level, es.path, es.headings[i].anchor, es.headings[i].level))
					break
				}
			}
		}
		if en.blocks != es.blocks {
			errs = append(errs, fmt.Errorf("%s has %d code blocks and %s %d", en.path, en.blocks, es.path, es.blocks))
		}
	}
	for _, p := range slices.Sorted(maps.Keys(docs)) {
		d := docs[p]
		for _, l := range links(d) {
			if _, err := resolve(docs, d, l); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", d.path, err))
			}
		}
	}
	return errors.Join(errs...)
}

// links returns the link targets of a document outside its code blocks.
func links(d *doc) []string {
	var out []string
	eachText(d.text, func(s string) string {
		for _, m := range linkRe.FindAllStringSubmatch(s, -1) {
			out = append(out, m[2])
		}
		return s
	})
	return out
}

// eachText calls f with every line outside code blocks and replaces it with
// what f returns.
func eachText(text string, f func(string) string) string {
	lines := strings.Split(text, "\n")
	fence := ""
	for i, l := range lines {
		t := strings.TrimSpace(l)
		switch {
		case fence != "":
			if strings.HasPrefix(t, fence) && strings.Trim(t, "`~") == "" {
				fence = ""
			}
		case strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~"):
			fence = t[:3]
		default:
			lines[i] = f(l)
		}
	}
	return strings.Join(lines, "\n")
}

// target is where a link of a document leads.
type target struct {
	doc    *doc   // another document, or nil
	file   string // a file or directory of the repository, when doc is nil
	dir    bool
	anchor string
	url    string // an absolute URL, kept as it is
}

func resolve(docs map[string]*doc, from *doc, link string) (target, error) {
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
		d, ok := docs[file]
		if !ok {
			info, err := os.Stat(filepath.FromSlash(file))
			if err != nil {
				return target{}, fmt.Errorf("%s: %s does not exist", link, file)
			}
			if anchor != "" && strings.HasSuffix(file, ".md") {
				return target{}, fmt.Errorf("%s: the anchor of a document that is not checked", link)
			}
			return target{file: file, dir: info.IsDir(), anchor: anchor}, nil
		}
		to = d
	}
	if anchor != "" && !slices.ContainsFunc(to.headings, func(h heading) bool { return h.anchor == anchor }) {
		return target{}, fmt.Errorf("%s: %s has no heading #%s", link, to.path, anchor)
	}
	return target{doc: to, anchor: anchor}, nil
}

func write(docs map[string]*doc, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	put := func(name, text string) error {
		return os.WriteFile(filepath.Join(dir, name+".md"), []byte(strings.TrimRight(text, "\n")+"\n"), 0o644)
	}
	for _, p := range slices.Sorted(maps.Keys(docs)) {
		d := docs[p]
		if d.page == "" {
			continue
		}
		if err := put(d.page, rewrite(docs, d)); err != nil {
			return err
		}
	}
	sidebar := "**[Dovela](Home)**\n\n" + index(docs, "docs/README.md", "Home", "en") +
		"\n**[Español](Inicio)**\n\n" + index(docs, "docs/es/README.md", "Inicio", "es") +
		"\n---\n\n[Changelog](Changelog) · [GitHub](" + *repo + ")\n"
	if err := put("_Sidebar", sidebar); err != nil {
		return err
	}
	footer := "Generated from the documents of [the repository](" + *repo + "/tree/" + *ref + "/docs); edit them there, not here. · " +
		"Generada a partir de los documentos [del repositorio](" + *repo + "/tree/" + *ref + "/docs/es); edítalos ahí, no aquí.\n"
	return put("_Footer", footer)
}

// index lists the pages of one language in the order in which its index
// (docs/README.md or docs/es/README.md) links them, then the others.
func index(docs map[string]*doc, file, home, lang string) string {
	var order []string
	if ix := docs[file]; ix != nil {
		for _, l := range links(ix) {
			if t, err := resolve(docs, ix, l); err == nil && t.doc != nil && t.doc.page != "" && t.anchor == "" && !slices.Contains(order, t.doc.path) {
				order = append(order, t.doc.path)
			}
		}
	}
	for _, p := range slices.Sorted(maps.Keys(docs)) {
		if d := docs[p]; d.lang == lang && d.page != "" && d.page != home && p != "CHANGELOG.md" && !slices.Contains(order, p) {
			order = append(order, p)
		}
	}
	var b strings.Builder
	for _, p := range order {
		if d := docs[p]; d.page != home {
			fmt.Fprintf(&b, "- [%s](%s)\n", d.title, d.page)
		}
	}
	return b.String()
}

// rewrite turns the links of a document into links between wiki pages and
// links to the repository.
func rewrite(docs map[string]*doc, d *doc) string {
	return eachText(d.text, func(s string) string {
		return linkRe.ReplaceAllStringFunc(s, func(m string) string {
			sub := linkRe.FindStringSubmatch(m)
			if strings.HasPrefix(sub[2], "#") {
				return m // a heading of the same page
			}
			t, err := resolve(docs, d, sub[2])
			if err != nil || t.url != "" {
				return m
			}
			var to string
			switch {
			case t.doc != nil && t.doc.page != "":
				to = t.doc.page
			case t.doc != nil:
				to = *repo + "/blob/" + *ref + "/" + t.doc.path
			case t.dir:
				to = *repo + "/tree/" + *ref + "/" + t.file
			default:
				to = *repo + "/blob/" + *ref + "/" + t.file
			}
			if t.anchor != "" {
				to += "#" + t.anchor
			}
			return "[" + sub[1] + "](" + to + ")"
		})
	})
}
