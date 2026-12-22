package main

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
)

// static holds files served as they are at the root of the website, such as
// the verification files of search engines.
//
//go:embed templates assets static
var files embed.FS

type config struct {
	root, out, base, repo, ref, cname string
	analytics                         string // token of Cloudflare Web Analytics, or empty
}

// analyticsToken is the form of a token of Cloudflare Web Analytics.
var analyticsToken = regexp.MustCompile(`^[0-9a-f]{32}$`)

// site is the state of a build.
type site struct {
	config
	path     string // URL path of the base, with a trailing slash: /dovela/
	c        *corpus
	version  string
	pages    int
	tmpl     *template.Template
	assets   map[string]string // name -> URL with its version
	sprite   template.HTML
	mark     template.HTML
	diagrams map[string][]diagramTab
	nav      map[string][]navGroup
	search   map[string][]searchEntry
	urls     []string // every page, for the sitemap: the English path
}

var langs = []string{"en", "es"}

func build(cfg config) (*site, error) {
	if !strings.HasSuffix(cfg.base, "/") {
		cfg.base += "/"
	}
	u, err := url.Parse(cfg.base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("-base %q is not an absolute URL", cfg.base)
	}
	if cfg.analytics != "" && !analyticsToken.MatchString(cfg.analytics) {
		return nil, errors.New("-analytics is not a token of Cloudflare Web Analytics (32 hexadecimal digits)")
	}
	s := &site{config: cfg, path: u.Path, search: map[string][]searchEntry{}, nav: map[string][]navGroup{}}
	if s.c, err = loadDocs(cfg.root); err != nil {
		return nil, err
	}
	if err := s.checkModules(); err != nil {
		return nil, err
	}
	s.version = version(s.c.docs["CHANGELOG.md"].text)
	if s.diagrams, err = showcase(cfg.root, strings.TrimPrefix(s.version, "v")); err != nil {
		return nil, err
	}
	if err := os.RemoveAll(cfg.out); err != nil {
		return nil, err
	}
	if err := s.writeAssets(); err != nil {
		return nil, err
	}
	if s.tmpl, err = template.New("").Funcs(template.FuncMap{
		"json": func(v any) (template.JS, error) {
			b, err := json.Marshal(v)
			return template.JS(b), err //nolint:gosec // JSON from the build
		},
		"sub": func(s, arg string) string { return strings.Replace(s, "%s", arg, 1) },
		"icon": func(name string) template.HTML {
			return template.HTML(`<svg class="i" aria-hidden="true"><use href="#i-` + template.HTMLEscapeString(name) + `"/></svg>`) //nolint:gosec // escaped
		},
	}).ParseFS(files, "templates/*.html"); err != nil {
		return nil, err
	}
	for _, lang := range langs {
		if s.nav[lang], err = s.navigation(lang); err != nil {
			return nil, err
		}
	}
	for _, lang := range langs {
		if err := s.home(lang); err != nil {
			return nil, err
		}
		for _, d := range s.published(lang) {
			if err := s.docPage(d, lang); err != nil {
				return nil, err
			}
		}
		if err := s.writeJSON(lang+"/search.json", s.search[lang]); err != nil {
			return nil, err
		}
	}
	if err := s.special(); err != nil {
		return nil, err
	}
	return s, s.verify()
}

// version is the newest version of the changelog.
func version(changelog string) string {
	m := regexp.MustCompile(`(?m)^## (v\d+\.\d+\.\d+)`).FindStringSubmatch(changelog)
	if m == nil {
		return ""
	}
	return m[1]
}

// checkModules fails when a module or an example of the repository has no
// description in text.go, or a description names one that is gone.
func (s *site) checkModules() error {
	var errs []error
	for _, set := range []struct {
		glob string
		m    map[string]module
	}{{"contrib/*/go.mod", modules}, {"messaging/go.mod", modules}, {"examples/*/go.mod", examples}} {
		found, _ := filepath.Glob(filepath.Join(s.root, filepath.FromSlash(set.glob)))
		for _, f := range found {
			rel, _ := filepath.Rel(s.root, filepath.Dir(f))
			if _, ok := set.m[filepath.ToSlash(rel)]; !ok {
				errs = append(errs, fmt.Errorf("site/text.go: %s has no description", filepath.ToSlash(rel)))
			}
		}
	}
	for dir := range modules {
		if _, err := os.Stat(filepath.Join(s.root, dir, "go.mod")); err != nil {
			errs = append(errs, fmt.Errorf("site/text.go describes %s, which is not a module", dir))
		}
	}
	for dir := range examples {
		if _, err := os.Stat(filepath.Join(s.root, dir, "go.mod")); err != nil {
			errs = append(errs, fmt.Errorf("site/text.go describes %s, which is not an example", dir))
		}
	}
	return errors.Join(errs...)
}

// published lists the pages of a language: its documents, and the changelog.
func (s *site) published(lang string) []*doc {
	var out []*doc
	for _, d := range s.c.docs {
		if d.url(lang) != "" && (d.lang == lang || d.kind == kindChangelog) {
			out = append(out, d)
		}
	}
	slices.SortFunc(out, func(a, b *doc) int { return strings.Compare(a.path, b.path) })
	return out
}

// ───────────────────────────── assets ─────────────────────────────

var symbolRe = regexp.MustCompile(`<symbol id="([a-z-]+)"`)

func (s *site) writeAssets() error {
	s.assets = map[string]string{}
	css, err := files.ReadFile("assets/site.css")
	if err != nil {
		return err
	}
	css = append(css, "\n/* Diagrams (package diagram) */\n"+diagramCSS...)
	js, err := files.ReadFile("assets/site.js")
	if err != nil {
		return err
	}
	ui := filepath.Join(s.root, "internal", "ui", "assets")
	mark, err := os.ReadFile(filepath.Join(ui, "mark.svg"))
	if err != nil {
		return err
	}
	icons, err := os.ReadFile(filepath.Join(ui, "icons.svg"))
	if err != nil {
		return err
	}
	for name, data := range map[string][]byte{"site.css": css, "site.js": js, "mark.svg": mark} {
		if err := s.write("assets/"+name, data); err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		s.assets[name] = s.path + "assets/" + name + "?v=" + hex.EncodeToString(sum[:])[:10]
	}
	// The logo, inline (the header and the hero draw it), and the icons of
	// the docs UI as an inline sprite whose ids cannot meet a heading's.
	svg := string(mark)
	s.mark = template.HTML(svg[strings.Index(svg, "<path"):strings.LastIndex(svg, "</svg>")]) //nolint:gosec // a file of the repository
	sprite := symbolRe.ReplaceAllString(string(icons), `<symbol id="i-$1"`)
	sprite = sprite[strings.Index(sprite, "<symbol"):strings.LastIndex(sprite, "</svg>")] + githubMark
	s.sprite = template.HTML(`<svg class="sprite" aria-hidden="true" xmlns="http://www.w3.org/2000/svg">` + sprite + `</svg>`) //nolint:gosec // a file of the repository
	return nil
}

// githubMark is GitHub's mark, for the links to the repository.
const githubMark = `<symbol id="i-github" viewBox="0 0 16 16"><path fill="currentColor" stroke="none" d="M8 0C3.58 0 0 3.58 0 8c0 3.54 2.29 6.53 5.47 7.59.4.07.55-.17.55-.38 0-.19-.01-.82-.01-1.49-2.01.37-2.53-.49-2.69-.94-.09-.23-.48-.94-.82-1.13-.28-.15-.68-.52-.01-.53.63-.01 1.08.58 1.23.82.72 1.21 1.87.87 2.33.66.07-.52.28-.87.51-1.07-1.78-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82.64-.18 1.32-.27 2-.27.68 0 1.36.09 2 .27 1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.27.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48 0 1.07-.01 1.93-.01 2.2 0 .21.15.46.55.38A8.01 8.01 0 0 0 16 8c0-4.42-3.58-8-8-8Z"/></symbol>`

func (s *site) write(name string, data []byte) error {
	p := filepath.Join(s.out, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, data, 0o644) //nolint:gosec // a public website
}

func (s *site) writeJSON(name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.write(name, b)
}

// ───────────────────────────── navigation ─────────────────────────────

type navGroup struct {
	Title  string
	Anchor string // the id of the group on the overview page
	Items  []navItem
}

type navItem struct {
	Title    string
	Desc     string
	URL      string // the path below the base, or an absolute URL
	External bool
	Doc      *doc `json:"-"`
}

// navigation is the side menu of a language: the overview and getting
// started, then the groups of docs/README.md (or docs/es/README.md), in its
// order and with its words.
func (s *site) navigation(lang string) ([]navGroup, error) {
	t := ui[lang]
	ix := s.c.docs["docs/README.md"]
	if lang == "es" {
		ix = s.c.docs["docs/es/README.md"]
	}
	readme := s.c.docs["README.md"]
	if lang == "es" {
		readme = s.c.docs["README.es.md"]
	}
	groups := []navGroup{{Title: t["start"], Anchor: slug(t["start"]), Items: []navItem{
		{Title: t["overview"], URL: ix.url(lang), Doc: ix},
		{Title: t["gettingStarted"], URL: readme.url(lang), Doc: readme},
	}}}
	root, src := parse(ix.text, nil)
	var errs []error
	for n := root.FirstChild(); n != nil; n = n.NextSibling() {
		switch n := n.(type) {
		case *ast.Heading:
			if n.Level == 2 {
				title := textOf(n, src)
				groups = append(groups, navGroup{Title: title, Anchor: slug(title)})
			}
		case *ast.List:
			if len(groups) < 2 {
				continue // the introduction
			}
			g := &groups[len(groups)-1]
			for li := n.FirstChild(); li != nil; li = li.NextSibling() {
				var link *ast.Link
				_ = ast.Walk(li, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
					if l, ok := c.(*ast.Link); ok && entering && link == nil {
						link = l
					}
					return ast.WalkContinue, nil
				})
				if link == nil {
					continue
				}
				item := navItem{Title: textOf(link, src)}
				// "[Title](X.md): description" (the title may hold a colon too).
				rest := strings.TrimPrefix(textOf(li, src), item.Title)
				if desc, ok := strings.CutPrefix(rest, ": "); ok {
					item.Desc = desc
				} else if desc, ok := strings.CutPrefix(rest, " — "); ok {
					item.Desc = desc
				}
				tg, err := s.c.resolve(ix, string(link.Destination))
				switch {
				case err != nil:
					errs = append(errs, fmt.Errorf("%s: %w", ix.path, err))
					continue
				case tg.doc != nil && tg.doc.url(lang) != "":
					d := s.c.pair(tg.doc, lang)
					item.URL, item.Doc = d.url(lang), d
					if d.kind == kindChangelog {
						item.Title = t["changelogTitle"]
					}
				case tg.doc != nil:
					item.URL, item.External = s.repo+"/blob/"+s.ref+"/"+tg.doc.path, true
				default:
					continue
				}
				g.Items = append(g.Items, item)
			}
		}
	}
	return groups, errors.Join(errs...)
}

// ───────────────────────────── pages ─────────────────────────────

// page is what the templates draw.
type page struct {
	S           *site
	T           map[string]string
	Lang        string
	Other       string
	Kind        string // home, doc
	Title       string // <title>
	H1          string
	Lede        string
	Description string
	Path        string // below the base: en/docs/configuration/
	Alt         map[string]string
	OtherURL    string
	ContentLang string
	Body        template.HTML
	TOC         []heading
	Nav         []navGroup
	Crumbs      []navItem
	Prev, Next  *navItem
	Edit        string
	Home        *homeData
	Client      map[string]string
	LD          any
	CSP         string
}

func (p *page) URL() string { return p.S.base + p.Path }
func (p *page) Href(path string) string {
	if strings.Contains(path, "://") {
		return path
	}
	return p.S.path + path
}
func (p *page) Asset(name string) string { return p.S.assets[name] }
func (p *page) Current(path string) bool { return p.Path == path }
func (p *page) Abs(path string) string   { return p.S.base + path }
func (p *page) Version() string          { return p.S.version }
func (p *page) Repo() string             { return p.S.repo }
func (p *page) Ref() string              { return p.S.ref }
func (p *page) Analytics() string        { return p.S.analytics }
func (p *page) Mark() template.HTML      { return p.S.mark }
func (p *page) Sprite() template.HTML    { return p.S.sprite }

// InDocs reports whether the page is one of the documentation.
func (p *page) InDocs() bool { return p.Kind == "doc" && !strings.HasSuffix(p.Path, "/changelog/") }

// ThemeScript and LangScript are the inline scripts the CSP lets through.
func (p *page) ThemeScript() template.JS { return template.JS(themeScript) } //nolint:gosec // a constant
func (p *page) LangScript() template.JS  { return template.JS(langScript) }  //nolint:gosec // a constant

func (s *site) newPage(lang, kind, path string, alt map[string]string) *page {
	other := "es"
	if lang == "es" {
		other = "en"
	}
	client := map[string]string{}
	for _, k := range clientKeys {
		client[k] = ui[lang][k]
	}
	p := &page{S: s, T: ui[lang], Lang: lang, Other: other, Kind: kind, Path: path, Alt: alt, Nav: s.nav[lang], Client: client, CSP: s.csp(themeScript)}
	p.OtherURL = s.path + alt[other]
	return p
}

func (s *site) render(name string, p *page) error {
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, name, p); err != nil {
		return fmt.Errorf("%s: %w", p.Path, err)
	}
	s.pages++
	return s.write(p.Path+"index.html", buf.Bytes())
}

// docPage writes the page of a document.
func (s *site) docPage(d *doc, lang string) error {
	r, err := s.c.render(s, d, lang)
	if err != nil {
		return err
	}
	path := d.url(lang)
	alt := map[string]string{}
	for _, l := range langs {
		alt[l] = s.c.pair(d, l).url(l)
	}
	p := s.newPage(lang, "doc", path, alt)
	t := ui[lang]
	p.H1, p.Body, p.TOC = d.title, template.HTML(r.html), r.toc //nolint:gosec // rendered by goldmark, which escapes raw HTML
	p.Description = summary(r.summary)
	switch d.kind {
	case kindReadme:
		p.H1 = t["gettingStarted"]
		p.Lede = summary(r.summary)
	case kindIndex:
		p.H1, p.Lede, p.Body = t["overviewTitle"], t["overviewLede"], ""
		p.TOC = nil
		for _, g := range s.nav[lang] {
			p.TOC = append(p.TOC, heading{Level: 2, Anchor: g.Anchor, Text: g.Title})
		}
		p.Description = t["overviewLede"]
	case kindChangelog:
		p.H1, p.Lede = t["changelogTitle"], t["changelogLede"]
		p.Description = t["changelogLede"]
		if lang != d.lang {
			p.ContentLang = d.lang
		}
	}
	p.Title = p.H1 + " · Dovela"
	if d.kind != kindIndex {
		p.Edit = s.repo + "/edit/" + s.ref + "/" + d.path
	}
	// Breadcrumbs and the previous and next pages, in the order of the menu.
	p.Crumbs = []navItem{{Title: t["docs"], URL: lang + "/docs/"}}
	var flat []navItem
	for _, g := range s.nav[lang] {
		for _, it := range g.Items {
			if it.External {
				continue
			}
			if it.URL == path && d.kind != kindIndex {
				p.Crumbs = append(p.Crumbs, navItem{Title: g.Title})
			}
			flat = append(flat, it)
		}
	}
	if i := slices.IndexFunc(flat, func(it navItem) bool { return it.URL == path }); i >= 0 {
		if i > 0 {
			p.Prev = &flat[i-1]
		}
		if i+1 < len(flat) {
			p.Next = &flat[i+1]
		}
	}
	p.LD = s.articleLD(p)
	// The search: one entry per section.
	if d.kind != kindIndex {
		for _, sec := range r.sections {
			if sec.text == "" && sec.heading == "" {
				continue
			}
			e := searchEntry{Page: p.H1, Heading: sec.heading, URL: s.path + path, Text: clip(sec.text, 420)}
			if sec.anchor != "" {
				e.URL += "#" + sec.anchor
			}
			s.search[lang] = append(s.search[lang], e)
		}
	}
	if lang == "en" {
		s.urls = append(s.urls, path)
	}
	return s.render("doc", p)
}

type searchEntry struct {
	Page    string `json:"p"`
	Heading string `json:"h,omitempty"`
	URL     string `json:"u"`
	Text    string `json:"t,omitempty"`
}

// summary is a description of at most about 160 characters, cut at a word.
func summary(s string) string { return clip(s, 160) }

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	cut := string(r[:n])
	if i := strings.LastIndex(cut, " "); i > n/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:.") + "…"
}

// ───────────────────────────── structured data ─────────────────────────────

func (s *site) articleLD(p *page) any {
	crumbs := []map[string]any{{"@type": "ListItem", "position": 1, "name": p.T["home"], "item": s.base + p.Lang + "/"}}
	crumbs = append(crumbs, map[string]any{"@type": "ListItem", "position": 2, "name": p.T["docs"], "item": s.base + p.Lang + "/docs/"})
	if p.Path != p.Lang+"/docs/" {
		crumbs = append(crumbs, map[string]any{"@type": "ListItem", "position": 3, "name": p.H1, "item": p.URL()})
	}
	return []any{
		map[string]any{
			"@context": "https://schema.org", "@type": "TechArticle",
			"headline": p.H1, "description": p.Description, "inLanguage": p.Lang, "url": p.URL(),
			"isPartOf": map[string]any{"@type": "WebSite", "name": "Dovela", "url": s.base},
			"about":    map[string]any{"@type": "SoftwareSourceCode", "name": "Dovela", "codeRepository": s.repo},
		},
		map[string]any{"@context": "https://schema.org", "@type": "BreadcrumbList", "itemListElement": crumbs},
	}
}

// ───────────────────────────── the other files ─────────────────────────────

// themeScript sets the theme before the first paint; the CSP allows it by
// its hash.
const themeScript = `try{var t=localStorage.getItem("dovela-theme");if(t==="light"||t==="dark")document.documentElement.setAttribute("data-theme",t)}catch(e){}`

// langScript sends the root of the site to the reader's language: the one
// chosen before, else the browser's first English or Spanish, else English.
const langScript = `(function(){var l;try{l=localStorage.getItem("dovela-lang")}catch(e){}if(l!=="en"&&l!=="es"){l="en";var a=navigator.languages||[navigator.language||""];for(var i=0;i<a.length;i++){var c=String(a[i]).slice(0,2).toLowerCase();if(c==="en"||c==="es"){l=c;break}}}location.replace(l+"/"+location.search+location.hash)})()`

// csp is the Content-Security-Policy of a page: its own files, and the inline
// scripts by hash. With analytics, also the script of Cloudflare Web Analytics
// and the address it reports to.
func (s *site) csp(scripts ...string) string {
	src, connect := "'self'", "'self'"
	for _, sc := range scripts {
		sum := sha256.Sum256([]byte(sc))
		src += " 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}
	if s.analytics != "" {
		src += " https://static.cloudflareinsights.com"
		connect += " https://cloudflareinsights.com"
	}
	return "default-src 'self'; script-src " + src + "; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src " + connect + "; object-src 'none'; base-uri 'self'; form-action 'none'"
}

// special writes the root, 404.html, the sitemap, robots.txt, the files of
// static/ and CNAME.
func (s *site) special() error {
	p := s.newPage("en", "root", "", map[string]string{"en": "en/", "es": "es/"})
	p.Title, p.Description = ui["en"]["homeTitle"], s.homeDescription("en")
	p.CSP = s.csp(themeScript, langScript)
	if err := s.render("root", p); err != nil {
		return err
	}
	nf := s.newPage("en", "notfound", "", map[string]string{"en": "en/", "es": "es/"})
	nf.Title = ui["en"]["notFound"] + " · Dovela"
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, "notfound", nf); err != nil {
		return err
	}
	if err := s.write("404.html", buf.Bytes()); err != nil {
		return err
	}
	var sm strings.Builder
	sm.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9" xmlns:xhtml="http://www.w3.org/1999/xhtml">` + "\n")
	slices.Sort(s.urls)
	for _, u := range s.urls {
		for _, lang := range langs {
			fmt.Fprintf(&sm, "<url><loc>%s</loc>", s.base+lang+strings.TrimPrefix(u, "en"))
			for _, l := range langs {
				fmt.Fprintf(&sm, `<xhtml:link rel="alternate" hreflang="%s" href="%s"/>`, l, s.base+l+strings.TrimPrefix(u, "en"))
			}
			fmt.Fprintf(&sm, `<xhtml:link rel="alternate" hreflang="x-default" href="%s"/>`, s.base+"en"+strings.TrimPrefix(u, "en"))
			sm.WriteString("</url>\n")
		}
	}
	sm.WriteString("</urlset>\n")
	if err := s.write("sitemap.xml", []byte(sm.String())); err != nil {
		return err
	}
	if err := s.write("robots.txt", []byte("User-agent: *\nAllow: /\n\nSitemap: "+s.base+"sitemap.xml\n")); err != nil {
		return err
	}
	// GitHub Pages: serve the files as they are (no Jekyll).
	if err := s.write(".nojekyll", nil); err != nil {
		return err
	}
	if err := s.writeStatic(); err != nil {
		return err
	}
	if s.cname != "" {
		return s.write("CNAME", []byte(s.cname+"\n"))
	}
	return nil
}

// writeStatic copies the files of static/ to the root of the website. A file
// that would replace a generated one is an error.
func (s *site) writeStatic() error {
	return fs.WalkDir(files, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name := strings.TrimPrefix(p, "static/")
		if _, err := os.Stat(filepath.Join(s.out, filepath.FromSlash(name))); err == nil {
			return fmt.Errorf("static/%s would replace a generated file", name)
		}
		data, err := files.ReadFile(p)
		if err != nil {
			return err
		}
		return s.write(name, data)
	})
}

// ───────────────────────────── checks ─────────────────────────────

var (
	refRe = regexp.MustCompile(`(?:href|src)="([^"]*)"`)
	idRe  = regexp.MustCompile(`\sid="([^"]+)"`)
)

// verify reads back every page: each link and asset of the site must point to
// a file, and each anchor to an element of its page.
func (s *site) verify() error {
	ids := map[string]map[string]bool{}
	pages := map[string]string{}
	err := filepath.WalkDir(s.out, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".html") {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(s.out, p)
		rel = filepath.ToSlash(rel)
		pages[rel] = string(data)
		ids[rel] = map[string]bool{}
		for _, m := range idRe.FindAllStringSubmatch(string(data), -1) {
			ids[rel][m[1]] = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	var errs []error
	for _, rel := range slices.Sorted(maps.Keys(pages)) {
		for _, m := range refRe.FindAllStringSubmatch(pages[rel], -1) {
			ref := htmlUnescape(m[1])
			if strings.HasPrefix(ref, "#i-") || ref == "#" || strings.HasPrefix(ref, "mailto:") {
				continue
			}
			if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
				if !strings.HasPrefix(ref, s.base) {
					continue // outside the site
				}
				ref = s.path + strings.TrimPrefix(ref, s.base)
			}
			p, frag, _ := strings.Cut(ref, "#")
			p, _, _ = strings.Cut(p, "?")
			file := rel
			if p != "" {
				if !strings.HasPrefix(p, s.path) {
					errs = append(errs, fmt.Errorf("%s: %s is outside the site", rel, ref))
					continue
				}
				file = strings.TrimPrefix(p, s.path)
				if file == "" || strings.HasSuffix(file, "/") {
					file += "index.html"
				}
				if _, err := os.Stat(filepath.Join(s.out, filepath.FromSlash(file))); err != nil {
					errs = append(errs, fmt.Errorf("%s: %s points to nothing", rel, ref))
					continue
				}
			}
			if f, err := url.PathUnescape(frag); err == nil {
				frag = f
			}
			if frag != "" && strings.HasSuffix(file, ".html") && !ids[file][frag] {
				errs = append(errs, fmt.Errorf("%s: %s: no element #%s in %s", rel, ref, frag, file))
			}
		}
	}
	return errors.Join(errs...)
}

func htmlUnescape(s string) string {
	return strings.NewReplacer("&amp;", "&", "&#39;", "'", "&quot;", `"`).Replace(s)
}
