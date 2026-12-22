package diagram

import (
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// TestOneToOneFromEitherSide: a has-one is drawn as such also when the table
// that belongs to it comes first.
func TestOneToOneFromEitherSide(t *testing.T) {
	m := &model.Manifest{Tables: []model.Table{
		{Name: "accounts", Columns: []model.Column{{Name: "user_id"}}, Relations: []model.Relation{{Kind: model.RelBelongsTo, Table: "users", ForeignKey: "user_id", References: "id"}}},
		{Name: "users", Columns: []model.Column{{Name: "id"}}, Relations: []model.Relation{{Kind: model.RelHasOne, Table: "accounts", ForeignKey: "user_id", References: "id"}}},
	}}
	if l := erLinks(m); len(l) != 1 || l[0].many {
		t.Errorf("links: %+v", l)
	}
}

// TestERColumns: a small model keeps three tables a row; a large one grows
// the rows, so 200 tables are not drawn as a strip 67 rows tall.
func TestERColumns(t *testing.T) {
	for n, want := range map[int]int{1: 1, 2: 2, 3: 3, 7: 3, 8: 4, 20: 5, 200: 16} {
		if got := erColumns(n); got != want {
			t.Errorf("erColumns(%d) = %d, want %d", n, got, want)
		}
	}
}

// TestERMarksTablesAndColumns: the docs UI finds tables and columns in the
// diagram by these attributes, escaped like any other text.
func TestERMarksTablesAndColumns(t *testing.T) {
	m := &model.Manifest{Tables: []model.Table{{Name: `a"b`, Columns: []model.Column{{Name: "id", Type: "bigint"}, {Name: "x<y", Type: "int"}}}}}
	s := ERSVG(m, "en")
	for _, want := range []string{`data-entity="a&quot;b"`, `data-column="id"`, `data-column="x&lt;y"`} {
		if !strings.Contains(s, want) {
			t.Errorf("no %s in the diagram", want)
		}
	}
}
