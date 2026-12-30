package analyzer

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// The names that GORM gives to a join table and to its columns, with its
// default naming strategy. The analyzer does not import GORM, so the rules
// are written again here, and the tests keep the results that GORM gives.
//
// gormDBName and gormJoinTableName follow schema/naming.go of gorm.io/gorm
// v1.31, and gormPlural and gormSingular follow inflections.go of
// github.com/jinzhu/inflection v1.0.0, whose lists of rules are copied below.
// Both are under the MIT License:
//
//	gorm.io/gorm: Copyright (c) 2013-present Jinzhu <wosmvp@gmail.com>
//	github.com/jinzhu/inflection: Copyright (c) 2015 - Jinzhu
//
//	Permission is hereby granted, free of charge, to any person obtaining a
//	copy of this software and associated documentation files (the
//	"Software"), to deal in the Software without restriction, including
//	without limitation the rights to use, copy, modify, merge, publish,
//	distribute, sublicense, and/or sell copies of the Software, and to permit
//	persons to whom the Software is furnished to do so, subject to the
//	following conditions:
//
//	The above copyright notice and this permission notice shall be included
//	in all copies or substantial portions of the Software.
//
//	THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS
//	OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
//	MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN
//	NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM,
//	DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR
//	OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE
//	USE OR OTHER DEALINGS IN THE SOFTWARE.

// The packages that change the names GORM gives: its naming strategy and
// the rules of its plurals.
const (
	gormSchemaPkg  = "gorm.io/gorm/schema"
	inflectionPkg  = "github.com/jinzhu/inflection"
	gormNamingType = "NamingStrategy"
)

// gormInitialisms are the words that GORM keeps together in a name, in its
// order: "UserID" is "user_id", not "user_i_d".
var gormInitialisms = []string{
	"API", "ASCII", "CPU", "CSS", "DNS", "EOF", "GUID", "HTML", "HTTP", "HTTPS", "ID", "IP", "JSON", "LHS", "QPS",
	"RAM", "RHS", "RPC", "SLA", "SMTP", "SSH", "TLS", "TTL", "UID", "UI", "UUID", "URI", "URL", "UTF8", "VM", "XML",
	"XSRF", "XSS",
}

var gormNaming struct {
	once      sync.Once
	initials  *strings.Replacer
	plurals   []gormInflection
	singulars []gormInflection
}

type gormInflection struct {
	find    *regexp.Regexp
	replace string
}

// The rules of github.com/jinzhu/inflection, in its order.
var (
	gormPluralRules = [][2]string{
		{"([a-z])$", "${1}s"},
		{"s$", "s"},
		{"^(ax|test)is$", "${1}es"},
		{"(octop|vir)us$", "${1}i"},
		{"(octop|vir)i$", "${1}i"},
		{"(alias|status)$", "${1}es"},
		{"(bu)s$", "${1}ses"},
		{"(buffal|tomat)o$", "${1}oes"},
		{"([ti])um$", "${1}a"},
		{"([ti])a$", "${1}a"},
		{"sis$", "ses"},
		{"(?:([^f])fe|([lr])f)$", "${1}${2}ves"},
		{"(hive)$", "${1}s"},
		{"([^aeiouy]|qu)y$", "${1}ies"},
		{"(x|ch|ss|sh)$", "${1}es"},
		{"(matr|vert|ind)(?:ix|ex)$", "${1}ices"},
		{"^(m|l)ouse$", "${1}ice"},
		{"^(m|l)ice$", "${1}ice"},
		{"^(ox)$", "${1}en"},
		{"^(oxen)$", "${1}"},
		{"(quiz)$", "${1}zes"},
	}
	gormSingularRules = [][2]string{
		{"s$", ""},
		{"(ss)$", "${1}"},
		{"(n)ews$", "${1}ews"},
		{"([ti])a$", "${1}um"},
		{"((a)naly|(b)a|(d)iagno|(p)arenthe|(p)rogno|(s)ynop|(t)he)(sis|ses)$", "${1}sis"},
		{"(^analy)(sis|ses)$", "${1}sis"},
		{"([^f])ves$", "${1}fe"},
		{"(hive)s$", "${1}"},
		{"(tive)s$", "${1}"},
		{"([lr])ves$", "${1}f"},
		{"([^aeiouy]|qu)ies$", "${1}y"},
		{"(s)eries$", "${1}eries"},
		{"(m)ovies$", "${1}ovie"},
		{"(c)ookies$", "${1}ookie"},
		{"(x|ch|ss|sh)es$", "${1}"},
		{"^(m|l)ice$", "${1}ouse"},
		{"(bus)(es)?$", "${1}"},
		{"(o)es$", "${1}"},
		{"(shoe)s$", "${1}"},
		{"(cris|test)(is|es)$", "${1}is"},
		{"^(a)x[ie]s$", "${1}xis"},
		{"(octop|vir)(us|i)$", "${1}us"},
		{"(alias|status)(es)?$", "${1}"},
		{"^(ox)en", "${1}"},
		{"(vert|ind)ices$", "${1}ex"},
		{"(matr)ices$", "${1}ix"},
		{"(quiz)zes$", "${1}"},
		{"(database)s$", "${1}"},
	}
	gormIrregulars = [][2]string{
		{"person", "people"}, {"man", "men"}, {"child", "children"}, {"sex", "sexes"}, {"move", "moves"}, {"mombie", "mombies"},
	}
	gormUncountables = []string{"equipment", "information", "rice", "money", "species", "series", "fish", "sheep", "jeans", "police"}
)

// gormRules compiles the rules once, in the order in which the library
// tries them: the words without a plural, the irregular ones, and the
// regular rules from the last to the first, each in upper case, as written
// and in any case.
func gormRules() {
	title := func(s string) string { return strings.ToUpper(s[:1]) + s[1:] }
	pairs := make([]string, 0, 2*len(gormInitialisms))
	for _, word := range gormInitialisms {
		pairs = append(pairs, word, word[:1]+strings.ToLower(word[1:]))
	}
	gormNaming.initials = strings.NewReplacer(pairs...)
	for _, word := range gormUncountables {
		rule := gormInflection{regexp.MustCompile("^(?i)(" + word + ")$"), "${1}"}
		gormNaming.plurals = append(gormNaming.plurals, rule)
		gormNaming.singulars = append(gormNaming.singulars, rule)
	}
	irregular := func(from, to string) []gormInflection {
		return []gormInflection{
			{regexp.MustCompile(strings.ToUpper(from) + "$"), strings.ToUpper(to)},
			{regexp.MustCompile(title(from) + "$"), title(to)},
			{regexp.MustCompile(from + "$"), to},
		}
	}
	for _, word := range gormIrregulars {
		gormNaming.plurals = append(gormNaming.plurals, irregular(word[0], word[1])...)
	}
	for _, word := range gormIrregulars {
		gormNaming.singulars = append(gormNaming.singulars, irregular(word[1], word[0])...)
	}
	regular := func(rules [][2]string) []gormInflection {
		var out []gormInflection
		for i := len(rules) - 1; i >= 0; i-- {
			find, replace := rules[i][0], rules[i][1]
			out = append(out,
				gormInflection{regexp.MustCompile(strings.ToUpper(find)), strings.ToUpper(replace)},
				gormInflection{regexp.MustCompile(find), replace},
				gormInflection{regexp.MustCompile("(?i)" + find), replace},
			)
		}
		return out
	}
	gormNaming.plurals = append(gormNaming.plurals, regular(gormPluralRules)...)
	gormNaming.singulars = append(gormNaming.singulars, regular(gormSingularRules)...)
}

func gormInflect(rules []gormInflection, s string) string {
	for _, rule := range rules {
		if rule.find.MatchString(s) {
			return rule.find.ReplaceAllString(s, rule.replace)
		}
	}
	return s
}

// gormPlural returns the plural of s as GORM writes it: "person" gives
// "people", and "status" gives "statuses".
func gormPlural(s string) string {
	gormNaming.once.Do(gormRules)
	return gormInflect(gormNaming.plurals, s)
}

// gormSingular returns the singular of s as GORM writes it: "Children"
// gives "Child", and "Movies" gives "Movie".
func gormSingular(s string) string {
	gormNaming.once.Do(gormRules)
	return gormInflect(gormNaming.singulars, s)
}

// gormPlainName reports whether GORM's rules, which read a name byte by
// byte, are sure to give for s what the analyzer computes: s is made of
// ASCII letters, digits and underscores, and starts with a letter.
func gormPlainName(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		if !letter && (i == 0 || c != '_' && (c < '0' || c > '9')) {
			return false
		}
	}
	return s != ""
}

// gormDBName returns the name of the column of a field, or of the table of
// a type before its plural: "UserID" gives "user_id" and "HTTPCode" gives
// "http_code". name must be a plain name (gormPlainName).
func gormDBName(name string) string {
	if name == "" {
		return ""
	}
	gormNaming.once.Do(gormRules)
	value := gormNaming.initials.Replace(name)
	upper := func(c byte) bool { return c >= 'A' && c <= 'Z' }
	var b strings.Builder
	lastCase, curCase := false, upper(value[0])
	for i := 0; i < len(value)-1; i++ {
		v := value[i]
		nextCase := upper(value[i+1])
		nextNumber := value[i+1] >= '0' && value[i+1] <= '9'
		switch {
		case !curCase:
			b.WriteByte(v)
		case lastCase && (nextCase || nextNumber):
			b.WriteByte(v + 32)
		default:
			if i > 0 && value[i-1] != '_' && value[i+1] != '_' {
				b.WriteByte('_')
			}
			b.WriteByte(v + 32)
		}
		lastCase, curCase = curCase, nextCase
	}
	last := value[len(value)-1]
	if curCase {
		if !lastCase && len(value) > 1 {
			b.WriteByte('_')
		}
		last += 32
	}
	b.WriteByte(last)
	return b.String()
}

// gormJoinTableName returns the name that GORM gives to the join table of a
// many2many tag: the value of the tag when it is all in lower case, as in
// "user_roles" or "app.user_roles", and otherwise its name as a column, in
// the plural: "AccountRole" and "AccountRoles" both give "account_roles". ok
// is false when the analyzer is not sure of the name: a tag that is not in
// lower case and is not a plain name.
func gormJoinTableName(tag string) (name string, ok bool) {
	if tag != "" && strings.ToLower(tag) == tag {
		return tag, true
	}
	if !gormPlainName(tag) {
		return "", false
	}
	return gormPlural(gormDBName(tag)), true
}

// customNaming reports whether the application may change the names that
// GORM gives: a package of the layers names GORM's NamingStrategy, or a
// package of the module outside the layers, such as main, where the
// connection is opened, imports the package of the naming strategy or
// imports GORM and has the name NamingStrategy in its files, or any package
// of the module imports the package with the rules of the plurals. The names
// of the join tables are then not known, and neither are they when the
// imports of the module cannot be listed.
func (a *analysis) customNaming() bool {
	if a.naming != 0 {
		return a.naming > 0
	}
	a.naming = -1
	for _, p := range a.pkgs {
		for _, obj := range p.TypesInfo.Uses {
			if obj.Pkg() == nil {
				continue
			}
			switch path := obj.Pkg().Path(); {
			case path == gormSchemaPkg && (obj.Name() == gormNamingType || obj.Name() == "Namer"),
				path == gormPkg && obj.Name() == gormNamingType: // the field of gorm.Config
				a.naming = 1
				return true
			}
		}
	}
	if a.modImports == nil {
		a.modImports = a.moduleImports()
		if a.modImports == nil {
			a.modImports = map[string][]string{}
		}
	}
	if len(a.modImports) == 0 {
		a.naming = 1 // the imports could not be listed
		return true
	}
	for path, imports := range a.modImports {
		for _, imp := range imports {
			if imp == inflectionPkg || a.unlayered(path) && (imp == gormSchemaPkg || imp == gormPkg && a.namesNaming(path)) {
				a.naming = 1
				return true
			}
		}
	}
	return false
}

// namesNaming reports whether a file of the package of the module at path
// has the name NamingStrategy, the field of GORM's configuration that sets
// the naming. The package is outside the layers, so it is not type-checked:
// the text of its files is read, comments and test files included, and a
// file that cannot be read counts as one that has the name.
func (a *analysis) namesNaming(path string) bool {
	rel := strings.TrimPrefix(strings.TrimPrefix(path, a.module), "/")
	dir := filepath.Join(a.root, filepath.FromSlash(rel))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return true
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil || bytes.Contains(src, []byte(gormNamingType)) {
			return true
		}
	}
	return false
}
