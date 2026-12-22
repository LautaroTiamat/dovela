package main

import (
	"errors"
	"fmt"
	"html/template"
	"strings"

	"github.com/yuin/goldmark/ast"
)

// homeData is the home page, taken from the README of its language: what
// the page says is what the README says.
type homeData struct {
	Tagline      string
	Lead         string
	FeaturesLede string
	Features     []feature
	Code         template.HTML
	CodeLede     string
	Generated    template.HTML
	Quick        template.HTML
	Install      template.HTML
	Diagrams     []diagramTab
	Integrations []card
	Examples     []card
	Groups       []navGroup
}

type feature struct {
	Title string
	Body  template.HTML
	Icon  string
}

type card struct {
	Title string
	Path  string
	Text  string
	Icon  string
	URL   string
}

// readmeOf is the README of a language.
func (s *site) readmeOf(lang string) *doc {
	if lang == "es" {
		return s.c.docs["README.es.md"]
	}
	return s.c.docs["README.md"]
}

func (s *site) homeDescription(lang string) string {
	h, err := s.homeContent(lang)
	if err != nil {
		return ""
	}
	return summary(h.Lead)
}

// homeContent reads the opening of the README, up to its first section: the
// tagline (in italics), the introduction, the list of features, the example
// handler and the list of what Dovela generates for it; then the first shell
// block of the quick start.
func (s *site) homeContent(lang string) (*homeData, error) {
	d := s.readmeOf(lang)
	var errs []error
	root, src := parse(d.text, func(root ast.Node, src []byte) {
		_ = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
			if l, ok := n.(*ast.Link); ok && entering {
				to, ext, err := s.c.href(s, d, lang, string(l.Destination))
				if err != nil {
					errs = append(errs, err)
				}
				l.Destination = []byte(to)
				if ext {
					l.SetAttributeString("class", []byte("ext"))
					l.SetAttributeString("rel", []byte("noopener"))
				}
			}
			return ast.WalkContinue, nil
		})
	})
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("%s: %w", d.path, err)
	}
	h := &homeData{}
	lists, paras := 0, 0
	for n := root.FirstChild(); n != nil; n = n.NextSibling() {
		if hd, ok := n.(*ast.Heading); ok && hd.Level == 2 {
			break
		}
		switch n := n.(type) {
		case *ast.Paragraph:
			if em, ok := n.FirstChild().(*ast.Emphasis); ok && em.Level == 1 && n.FirstChild() == n.LastChild() {
				h.Tagline = textOf(n, src)
				continue
			}
			paras++
			t := textOf(n, src)
			switch paras {
			case 1:
				// "Dovela is … service. You write the business code, and …:":
				// the last sentence introduces the features, the others are
				// the introduction.
				t = strings.TrimSuffix(strings.TrimSpace(t), ":")
				if i := strings.LastIndex(t, ". "); i >= 0 {
					h.Lead, h.FeaturesLede = t[:i+1], t[i+2:]+"."
				} else {
					h.Lead = t + "."
				}
			case 2:
				h.CodeLede = strings.TrimSuffix(t, ":")
			}
		case *ast.List:
			lists++
			if lists == 1 {
				for li := n.FirstChild(); li != nil; li = li.NextSibling() {
					h.Features = append(h.Features, s.feature(li, src, len(h.Features)))
				}
			} else if lists == 2 {
				h.Generated = template.HTML(renderHTML(n, src)) //nolint:gosec // rendered by goldmark
			}
		case *ast.FencedCodeBlock:
			if h.Code == "" {
				h.Code = template.HTML(codeBlock(lines(n, src), string(n.Language(src)))) //nolint:gosec // escaped by codeBlock
			}
		}
	}
	_ = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if f, ok := n.(*ast.FencedCodeBlock); ok && entering && h.Quick == "" && string(f.Language(src)) == "sh" {
			h.Quick = template.HTML(codeBlock(lines(f, src), "sh")) //nolint:gosec // escaped by codeBlock
		}
		return ast.WalkContinue, nil
	})
	if h.Lead == "" || len(h.Features) == 0 || h.Code == "" || h.Generated == "" || h.Quick == "" {
		return nil, fmt.Errorf("%s: the home page needs its opening (tagline, introduction, features, example and what is generated) and a shell block in the quick start", d.path)
	}
	h.Install = template.HTML(codeBlock("go get -tool github.com/LautaroTiamat/dovela/cmd/dovela\ngo get github.com/LautaroTiamat/dovela", "sh")) //nolint:gosec // escaped by codeBlock
	return h, nil
}

// feature is one item of the README's list: "**Title.** Text".
func (s *site) feature(li ast.Node, src []byte, i int) feature {
	f := feature{Icon: "asterisk"}
	if i < len(featureIcons) {
		f.Icon = featureIcons[i]
	}
	if block := li.FirstChild(); block != nil {
		if strong, ok := block.FirstChild().(*ast.Emphasis); ok && strong.Level == 2 {
			f.Title = strings.TrimSuffix(strings.TrimSpace(textOf(strong, src)), ".")
			block.RemoveChild(block, strong)
		}
	}
	body := renderHTML(li, src)
	body = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(body), "<li>"), "</li>"))
	f.Body = template.HTML(strings.TrimSpace(body)) //nolint:gosec // rendered by goldmark
	return f
}

func lines(n ast.Node, src []byte) string {
	var b strings.Builder
	l := n.Lines()
	for i := range l.Len() {
		seg := l.At(i)
		b.Write(seg.Value(src))
	}
	return b.String()
}

// home writes the home page of a language.
func (s *site) home(lang string) error {
	h, err := s.homeContent(lang)
	if err != nil {
		return err
	}
	h.Diagrams = s.diagrams[lang]
	for _, dir := range sortedKeys(modules) {
		m := modules[dir]
		h.Integrations = append(h.Integrations, card{Title: m.name, Path: dir, Text: pick(m, lang), Icon: m.icon, URL: s.repo + "/tree/" + s.ref + "/" + dir})
	}
	for _, dir := range sortedKeys(examples) {
		m := examples[dir]
		h.Examples = append(h.Examples, card{Title: m.name, Path: dir, Text: pick(m, lang), Icon: m.icon, URL: s.repo + "/tree/" + s.ref + "/" + dir})
	}
	h.Groups = s.nav[lang]
	p := s.newPage(lang, "home", lang+"/", map[string]string{"en": "en/", "es": "es/"})
	p.Home = h
	p.Title = ui[lang]["homeTitle"]
	p.Description = summary(h.Lead + " " + h.FeaturesLede)
	p.LD = map[string]any{
		"@context": "https://schema.org", "@type": "SoftwareSourceCode",
		"name": "Dovela", "description": h.Lead, "url": s.base + lang + "/", "inLanguage": lang,
		"codeRepository": s.repo, "programmingLanguage": "Go", "license": "https://opensource.org/licenses/MIT",
		"version": strings.TrimPrefix(s.version, "v"),
	}
	if lang == "en" {
		s.urls = append(s.urls, "en/")
	}
	return s.render("home", p)
}

func pick(m module, lang string) string {
	if lang == "es" {
		return m.es
	}
	return m.en
}

// sortedKeys orders messaging first, then the rest by name.
func sortedKeys(m map[string]module) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			a, b := out[i], out[j]
			if b == "messaging" || (a != "messaging" && b < a) {
				out[i], out[j] = b, a
			}
		}
	}
	return out
}
