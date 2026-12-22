package analyzer_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// invalidCursor reports whether the manifest lists invalid_cursor, and
// whether notes.get answers it with 400.
func invalidCursor(t *testing.T, res *analyzer.Result) (catalog, endpoint400 bool) {
	t.Helper()
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected diagnostic: %s", d)
	}
	for _, e := range res.Manifest.Errors {
		catalog = catalog || e.Code == "invalid_cursor" && e.Status == 400 && e.Builtin
	}
	for _, r := range endpoint(res.Manifest, "notes.get").Responses {
		endpoint400 = endpoint400 || r.Status == 400 && slices.Contains(r.Codes, "invalid_cursor")
	}
	return catalog, endpoint400
}

// An endpoint that reads a pagination cursor documents invalid_cursor; the
// others, and applications without cursors, do not.
func TestInvalidCursorDocumented(t *testing.T) {
	t.Parallel()
	if c, e := invalidCursor(t, run(t, testmod.Base())); c || e {
		t.Errorf("without cursors: catalog %v, endpoint %v", c, e)
	}

	decode := testmod.Base()
	decode.Replace(t, memory, "\"example.com/notes/internal/domain\"", "\"example.com/notes/internal/domain\"\n\t\"github.com/LautaroTiamat/dovela/page\"")
	decode.Replace(t, memory, "n, ok := s.notes[id]", "var after int64\n\tif err := page.DecodeCursor(\"\", \"id\", &after); err != nil {\n\t\treturn nil, err\n\t}\n\tn, ok := s.notes[id]")
	if c, e := invalidCursor(t, run(t, decode)); !c || !e {
		t.Errorf("page.DecodeCursor: catalog %v, endpoint %v", c, e)
	}

	sentinel := testmod.Base()
	sentinel.Replace(t, memory, "\"example.com/notes/internal/domain\"", "\"example.com/notes/internal/domain\"\n\t\"github.com/LautaroTiamat/dovela/page\"")
	sentinel.Replace(t, memory, "n, ok := s.notes[id]", "if id < 0 {\n\t\treturn nil, page.ErrInvalidCursor\n\t}\n\tn, ok := s.notes[id]")
	if c, e := invalidCursor(t, run(t, sentinel)); !c || !e {
		t.Errorf("page.ErrInvalidCursor: catalog %v, endpoint %v", c, e)
	}
}

// FindPageByKeys reads the tables of its destination like FindPage, does not
// answer invalid_cursor (it reads no cursor), and the query it gets must start
// at gormdovela.Conn.
func TestFindPageByKeys(t *testing.T) {
	t.Parallel()
	byKeys := func(q string) testmod.Files {
		f := gormNotes(t, q)
		f.Replace(t, memory, "gormdovela.FindPage(", "gormdovela.FindPageByKeys(")
		f.Replace(t, memory, "if _, err := gormdovela.FindPageByKeys(", "if _, _, err := gormdovela.FindPageByKeys(")
		f["third_party/gormdovela/gormdovela.go"] += "\n// FindPageByKeys is a stub.\nfunc FindPageByKeys(q *gorm.DB, p int, dest any, keys ...string) (int64, string, error) { return 0, \"\", nil }\n"
		return f
	}
	res := runGorm(t, byKeys("gormdovela.Conn(ctx, s.db).Where(\"id > ?\", 0)"))
	if c, e := invalidCursor(t, res); c || e {
		t.Errorf("FindPageByKeys reads no cursor: catalog %v, endpoint %v", c, e)
	}
	found := false
	for _, s := range endpoint(res.Manifest, "notes.get").Flow {
		for _, ta := range s.Tables {
			found = found || ta.Table == "notes" && slices.Contains(ta.Operations, "SELECT")
		}
	}
	if !found {
		t.Error("FindPageByKeys should read notes")
	}
	res = runGorm(t, byKeys("s.db"))
	var rules []string
	for _, d := range res.Diagnostics {
		rules = append(rules, d.Rule)
	}
	if !slices.Contains(rules, "DOV500") {
		t.Errorf("a raw handle passed to FindPageByKeys is DOV500: %s", strings.Join(rules, " "))
	}
}

// FindAfter reads the tables of its destination like FindPage, answers
// invalid_cursor, and the query it gets must start at gormdovela.Conn.
func TestFindAfter(t *testing.T) {
	t.Parallel()
	after := func(q string) testmod.Files {
		f := gormNotes(t, q)
		f.Replace(t, memory, "gormdovela.FindPage(", "gormdovela.FindAfter(")
		f["third_party/gormdovela/gormdovela.go"] += "\n// FindAfter is a stub.\nfunc FindAfter(q *gorm.DB, p int, dest any, keys ...string) (string, error) { return \"\", nil }\n"
		return f
	}
	res := runGorm(t, after("gormdovela.Conn(ctx, s.db).Where(\"id > ?\", 0)"))
	if c, e := invalidCursor(t, res); !c || !e {
		t.Errorf("FindAfter: catalog %v, endpoint %v", c, e)
	}
	found := false
	for _, s := range endpoint(res.Manifest, "notes.get").Flow {
		for _, ta := range s.Tables {
			found = found || ta.Table == "notes" && slices.Contains(ta.Operations, "SELECT")
		}
	}
	if !found {
		t.Error("FindAfter should read notes")
	}
	res = runGorm(t, after("s.db"))
	var rules []string
	for _, d := range res.Diagnostics {
		rules = append(rules, d.Rule)
	}
	if !slices.Contains(rules, "DOV500") {
		t.Errorf("a raw handle passed to FindAfter is DOV500: %s", strings.Join(rules, " "))
	}
}
