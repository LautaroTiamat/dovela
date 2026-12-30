package analyzer

import (
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"sort"
	"strings"
	"unicode"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// isGormDB reports whether t is *gorm.DB.
func isGormDB(t types.Type) bool {
	p, ok := types.Unalias(t).(*types.Pointer)
	if !ok {
		return false
	}
	n, ok := types.Unalias(p.Elem()).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == gormPkg && n.Obj().Name() == "DB"
}

func isGormNamed(t types.Type, name string) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == gormPkg && n.Obj().Name() == name
}

// collectModels finds GORM models in the outbound layer.
func (a *analysis) collectModels() {
	for _, n := range a.named {
		if a.layer(n.Obj()) != model.LayerOutbound {
			continue
		}
		st, ok := n.Underlying().(*types.Struct)
		if !ok || n.TypeParams().Len() > 0 {
			continue
		}
		if !a.looksLikeModel(n, st) {
			continue
		}
		a.usesGorm = true
		a.models[n] = nil
		a.modelList = append(a.modelList, n)
	}
	sort.Slice(a.modelList, func(i, j int) bool { return a.modelList[i].Obj().Name() < a.modelList[j].Obj().Name() })
	for _, n := range a.modelList {
		a.models[n] = a.tableOf(n)
	}
	// Relations need every table name, so they are resolved in a second pass.
	for _, n := range a.modelList {
		a.relationsOf(n, a.models[n])
	}
	// The links of the join tables that models declare need every relation
	// of those models, so they come last.
	for _, link := range a.joinLinks {
		link()
	}
	a.joinLinks = nil
	sort.Slice(a.joinTables, func(i, j int) bool { return a.joinTables[i].Name < a.joinTables[j].Name })
	for _, p := range a.pkgs {
		for _, f := range p.Syntax {
			for _, imp := range f.Imports {
				if strings.Trim(imp.Path.Value, `"`) == gormPkg {
					a.usesGorm = true
				}
			}
		}
	}
}

func (a *analysis) looksLikeModel(n *types.Named, st *types.Struct) bool {
	if obj, _, _ := types.LookupFieldOrMethod(n, true, n.Obj().Pkg(), "TableName"); obj != nil {
		if _, ok := obj.(*types.Func); ok {
			return true
		}
	}
	for i := 0; i < st.NumFields(); i++ {
		if _, ok := reflect.StructTag(st.Tag(i)).Lookup("gorm"); ok {
			return true
		}
		if st.Field(i).Embedded() && isGormNamed(st.Field(i).Type(), "Model") {
			return true
		}
	}
	return false
}

// tableOf builds the table of a model (without relations).
func (a *analysis) tableOf(n *types.Named) *model.Table {
	td := a.types_[n.Obj()]
	t := &model.Table{Name: a.tableName(n), Model: qualified(n), Package: a.relPkg(n.Obj().Pkg().Path())}
	if td != nil {
		t.Doc = docText(td.gen.Doc)
		if td.spec.Doc != nil {
			t.Doc = docText(td.spec.Doc)
		}
		t.Source = a.source(td.spec.Pos())
	}
	st := n.Underlying().(*types.Struct)
	fieldDocs := a.fieldDocs(n)
	var add func(st *types.Struct, docs map[string]string)
	add = func(st *types.Struct, docs map[string]string) {
		for i := 0; i < st.NumFields(); i++ {
			f := st.Field(i)
			tags := parseGormTag(st.Tag(i))
			if _, skip := tags["-"]; skip || !f.Exported() {
				continue
			}
			ft := f.Type()
			if f.Embedded() {
				if isGormNamed(ft, "Model") {
					t.Columns = append(t.Columns,
						model.Column{Name: "id", Field: "ID", Type: "uint", GoType: "uint", PrimaryKey: true, AutoIncrement: true},
						model.Column{Name: "created_at", Field: "CreatedAt", Type: "datetime", GoType: "time.Time"},
						model.Column{Name: "updated_at", Field: "UpdatedAt", Type: "datetime", GoType: "time.Time"},
						model.Column{Name: "deleted_at", Field: "DeletedAt", Type: "datetime", GoType: "gorm.DeletedAt", Nullable: true, Index: "idx_" + t.Name + "_deleted_at"},
					)
					t.SoftDelete = true
					continue
				}
				if es, ok := ft.Underlying().(*types.Struct); ok {
					add(es, nil)
					continue
				}
			}
			if a.isRelationField(ft) {
				continue
			}
			if isGormNamed(ft, "DeletedAt") {
				t.SoftDelete = true
			}
			c := model.Column{Name: columnName(f.Name(), tags), Field: f.Name(), GoType: types.TypeString(ft, a.qualifier)}
			c.Type = tags["type"]
			if c.Type == "" {
				c.Type = goSQLType(ft)
			}
			c.PrimaryKey = primaryKeyTag(tags) || (f.Name() == "ID" && !hasPK(st))
			if v, ok := tags["autoincrement"]; ok {
				c.AutoIncrement = v != "false"
			} else if c.PrimaryKey && isInteger(ft) {
				c.AutoIncrement = true
			}
			_, notNull := tags["not null"]
			_, isPtr := ft.(*types.Pointer)
			c.Nullable = !notNull && !c.PrimaryKey && (isPtr || isGormNamed(ft, "DeletedAt") || isNullType(ft))
			if _, ok := tags["unique"]; ok {
				c.Unique = true
			}
			if v, ok := tags["uniqueindex"]; ok {
				c.Unique, c.Index = true, firstNonEmpty(v, "uidx_"+t.Name+"_"+c.Name)
			}
			if v, ok := tags["index"]; ok {
				c.Index = firstNonEmpty(v, "idx_"+t.Name+"_"+c.Name)
			}
			c.Default = tags["default"]
			c.Description = tags["comment"]
			if c.Description == "" && docs != nil {
				c.Description = docs[f.Name()]
			}
			t.Columns = append(t.Columns, c)
		}
	}
	add(st, fieldDocs)
	return t
}

func hasPK(st *types.Struct) bool {
	for i := 0; i < st.NumFields(); i++ {
		if primaryKeyTag(parseGormTag(st.Tag(i))) {
			return true
		}
	}
	return false
}

// primaryKeyTag reports whether the tags of a field make it a part of the
// primary key: primaryKey, or primary_key, which GORM reads too.
func primaryKeyTag(tags map[string]string) bool {
	_, pk := tags["primarykey"]
	_, old := tags["primary_key"]
	return pk || old
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// relationsOf adds belongs-to / has-many relations and marks foreign keys.
func (a *analysis) relationsOf(n *types.Named, t *model.Table) {
	st := n.Underlying().(*types.Struct)
	for i := 0; i < st.NumFields(); i++ {
		f := st.Field(i)
		ft := f.Type()
		tags := parseGormTag(st.Tag(i))
		if f.Embedded() {
			// Its columns are columns of this table (tableOf): it is not a
			// relation. Its many2many fields are relations of this model.
			if es, ok := ft.Underlying().(*types.Struct); ok && !isGormNamed(ft, "Model") {
				if _, skip := tags["-"]; !skip && f.Exported() {
					a.embeddedJoins(n, t, ft, es, 0)
				}
			}
			continue
		}
		target, many := a.relationTarget(ft)
		if target == nil {
			continue
		}
		other := a.models[target]
		if other == nil {
			continue
		}
		if join := tags["many2many"]; many && join != "" {
			// The two tables are linked through a third one, and the other
			// table has no foreign key to this one.
			a.manyToMany[t] = append(a.manyToMany[t], model.Relation{Table: other.Name, Field: f.Name()})
			// GORM does not read a field tagged "-": it has no join table.
			if skip, ignored := tags["-"]; (!ignored || skip == "migration") && a.joinTable(join, n, t, f, a.fieldDocs(n)[f.Name()], tags, target, other) {
				continue
			}
			// The join table is not known: the link that v1.2.0 drew stays.
		}
		if many {
			fk := tags["foreignkey"]
			if fk == "" {
				fk = n.Obj().Name() + "ID"
			}
			t.Relations = append(t.Relations, model.Relation{Kind: model.RelHasMany, Table: other.Name, Field: f.Name(), ForeignKey: snake(fk), References: "id"})
			continue
		}
		fk := tags["foreignkey"]
		if fk == "" {
			fk = f.Name() + "ID"
		}
		if col := findColumnByField(t, fk); col != nil {
			col.ForeignKey = other.Name + "." + firstNonEmpty(snake(tags["references"]), "id")
			t.Relations = append(t.Relations, model.Relation{Kind: model.RelBelongsTo, Table: other.Name, Field: f.Name(), ForeignKey: col.Name, References: firstNonEmpty(snake(tags["references"]), "id")})
		} else {
			t.Relations = append(t.Relations, model.Relation{Kind: model.RelHasOne, Table: other.Name, Field: f.Name(), ForeignKey: snake(fk), References: "id"})
		}
	}
}

// embeddedJoins adds the join tables of the many2many fields of a struct
// that the model owner, whose table is t, embeds: for GORM they are
// relations of the model, with the keys of the model.
func (a *analysis) embeddedJoins(owner *types.Named, t *model.Table, typ types.Type, st *types.Struct, depth int) {
	var docs map[string]string
	if n, ok := types.Unalias(typ).(*types.Named); ok {
		docs = a.fieldDocs(n)
	}
	for i := 0; i < st.NumFields(); i++ {
		f := st.Field(i)
		ft := f.Type()
		tags := parseGormTag(st.Tag(i))
		if _, skip := tags["-"]; skip || !f.Exported() {
			continue
		}
		if f.Embedded() {
			if es, ok := ft.Underlying().(*types.Struct); ok && !isGormNamed(ft, "Model") && depth < 8 {
				a.embeddedJoins(owner, t, ft, es, depth+1)
			}
			continue
		}
		join := tags["many2many"]
		target, many := a.relationTarget(ft)
		if join == "" || !many || target == nil || a.models[target] == nil {
			continue
		}
		other := a.models[target]
		if a.joinTable(join, owner, t, f, docs[f.Name()], tags, target, other) {
			a.manyToMany[t] = append(a.manyToMany[t], model.Relation{Table: other.Name, Field: f.Name()})
		}
	}
}

// joinColumn is one column of a join table: the name of its field, the key
// of a model that it points at, the table of that model, and the name of
// the relation to it.
type joinColumn struct {
	field, table, side string
	key                *model.Column
}

// joinTable adds the join table of a many2many relation: the field f of
// the model owner, whose table is t, to the model target, whose table is
// other. tag is the value of the many2many tag and doc the comment of the
// field. A join table that a model declares is the table of that model,
// and one that both sides name is added once.
//
// The table has the name and the columns that GORM gives it with its
// default naming: the name of the tag when it is in lower case, or else its
// plural in snake case, and one column for each key of each side, a foreign
// key to that side, all of them its primary key. The keys of a side are its
// primary key, or the fields that foreignKey (this side) and references
// (the other) name. GORM names each column after the type and the key field
// ("user_id"), or as joinForeignKey and joinReferences say; when the two
// sides would have the same name, as in a relation of a model to itself,
// the other side takes the singular of the name of the field ("friend_id"
// for Friends, "child_id" for Children).
//
// It reports whether the manifest has the join table with its two links.
// It does not when the analyzer is not sure of the name or of the columns:
// a key that is not a column of the model, a name that is not a plain one,
// or an application that may set its own naming (customNaming).
func (a *analysis) joinTable(tag string, owner *types.Named, t *model.Table, f *types.Var, doc string, tags map[string]string, target *types.Named, other *model.Table) bool {
	name, ok := gormJoinTableName(tag)
	ownName, otherName := upperFirst(owner.Obj().Name()), upperFirst(target.Obj().Name())
	if !ok || a.customNaming() || keyTurnedOff(owner) || keyTurnedOff(target) {
		return false
	}
	ownKeys, otherKeys := keyColumns(t, tags["foreignkey"]), keyColumns(other, tags["references"])
	if len(ownKeys) == 0 || len(otherKeys) == 0 {
		return false // a key that is not a column of the model: the columns are not known
	}
	var cols []joinColumn
	taken := map[string]bool{}
	named := tagList(tags["joinforeignkey"])
	for i, key := range ownKeys {
		field := ownName + key.Field
		if i < len(named) {
			field = upperFirst(named[i])
		}
		if taken[field] {
			return false // two columns with one name
		}
		taken[field] = true
		cols = append(cols, joinColumn{field, t.Name, ownName, key})
	}
	seen := map[string]bool{}
	named = tagList(tags["joinreferences"])
	for i, key := range otherKeys {
		side := otherName
		field := side + key.Field
		if taken[field] {
			if f.Name() != otherName {
				side = gormSingular(f.Name())
				field = side + key.Field
			} else {
				field += "Reference"
			}
		}
		if i < len(named) {
			field = upperFirst(named[i])
		}
		// GORM adds a column once: a model with a field that has the plural
		// of its own name, as People in Person, gets one column for both
		// sides.
		if taken[field] || seen[field] {
			continue
		}
		seen[field] = true
		cols = append(cols, joinColumn{field, other.Name, side, key})
	}
	// The names of the columns come from the names of the types, of the keys
	// and of the field, or from the tags: all of them must be names whose
	// column the analyzer is sure of.
	for _, c := range cols {
		if !gormPlainName(c.field) {
			return false
		}
	}
	// A model declares the table: by the name that the analyzer gives to its
	// table, or by the one that GORM gives it.
	if m := a.declaredTable(name); m != nil {
		return a.joinModel(a.models[m], cols)
	}
	for i := range a.joinTables {
		if a.joinTables[i].Name == name {
			return true
		}
	}
	join := model.Table{
		Name: name, Model: t.Model + "." + f.Name(), Package: t.Package,
		Doc: doc, Source: a.source(f.Pos()),
	}
	for _, c := range cols {
		column := gormDBName(c.field)
		join.Columns = append(join.Columns, model.Column{
			Name: column, Field: c.field, Type: c.key.Type, GoType: c.key.GoType,
			PrimaryKey: true, ForeignKey: c.table + "." + c.key.Name,
		})
		join.Relations = append(join.Relations, model.Relation{
			Kind: model.RelBelongsTo, Table: c.table, Field: c.side, ForeignKey: column, References: c.key.Name,
		})
	}
	a.joinTables = append(a.joinTables, join)
	return true
}

// keyTurnedOff reports whether a field of the model n has primaryKey:false.
// GORM does not take it as a key, and the analyzer, as in v1.2.0, does: the
// columns of a join table of the model are not known.
func keyTurnedOff(n *types.Named) bool {
	st, ok := n.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := 0; i < st.NumFields(); i++ {
		tags := parseGormTag(st.Tag(i))
		for _, key := range []string{"primarykey", "primary_key"} {
			if v, ok := tags[key]; ok && strings.EqualFold(v, "false") {
				return true
			}
		}
	}
	return false
}

// declaredTable returns the first model whose table has the name name: the
// name that the analyzer gives to the table, or, for a model without a
// TableName method, the one that GORM gives it. The names are computed once.
func (a *analysis) declaredTable(name string) *types.Named {
	if a.declared == nil {
		a.declared = map[string]*types.Named{}
		for _, m := range a.modelList {
			names := []string{a.models[m].Name}
			if gormPlainName(m.Obj().Name()) {
				method, _, _ := types.LookupFieldOrMethod(m, true, m.Obj().Pkg(), "TableName")
				if _, ok := method.(*types.Func); !ok {
					names = append(names, gormPlural(gormDBName(m.Obj().Name())))
				}
			}
			for _, n := range names {
				if a.declared[n] == nil {
					a.declared[n] = m
				}
			}
		}
	}
	return a.declared[name]
}

// joinModel links the table of a model that declares a join table to the
// two sides of the relation, through the columns that GORM uses, cols. It
// reports whether the model has all of them. The links are added after the
// relations of every model (collectModels), and only where the model does
// not declare one for the column.
func (a *analysis) joinModel(join *model.Table, cols []joinColumn) bool {
	found := make([]*model.Column, len(cols))
	for i, c := range cols {
		name := gormDBName(c.field)
		for j := range join.Columns {
			if join.Columns[j].Name == name {
				found[i] = &join.Columns[j]
			}
		}
		if found[i] == nil {
			return false
		}
	}
	a.joinLinks = append(a.joinLinks, func() {
		for i, c := range cols {
			related := false
			for _, r := range join.Relations {
				related = related || r.ForeignKey == found[i].Name
			}
			if related {
				continue
			}
			if found[i].ForeignKey == "" {
				found[i].ForeignKey = c.table + "." + c.key.Name
			}
			join.Relations = append(join.Relations, model.Relation{
				Kind: model.RelBelongsTo, Table: c.table, Field: c.side, ForeignKey: found[i].Name, References: c.key.Name,
			})
		}
	})
	return true
}

// keyColumns returns the columns of t for the fields that a tag names, as
// in foreignKey:TenantID,Code, or the primary key of t when the tag names
// none. It returns nil when a name is not a column of t.
func keyColumns(t *model.Table, fields string) []*model.Column {
	var out []*model.Column
	names := tagList(fields)
	for _, name := range names {
		found := false
		for i := range t.Columns {
			if t.Columns[i].Field == name || t.Columns[i].Name == name {
				out, found = append(out, &t.Columns[i]), true
				break
			}
		}
		if !found {
			return nil
		}
	}
	if len(names) == 0 {
		for i := range t.Columns {
			if t.Columns[i].PrimaryKey {
				out = append(out, &t.Columns[i])
			}
		}
	}
	return out
}

// tagList splits the value of a tag that holds names separated by commas.
func tagList(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func findColumnByField(t *model.Table, field string) *model.Column {
	for i := range t.Columns {
		if t.Columns[i].Field == field {
			return &t.Columns[i]
		}
	}
	return nil
}

func (a *analysis) isRelationField(t types.Type) bool {
	target, _ := a.relationTarget(t)
	return target != nil
}

func (a *analysis) relationTarget(t types.Type) (*types.Named, bool) {
	many := false
	if s, ok := types.Unalias(t).(*types.Slice); ok {
		t, many = s.Elem(), true
	}
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return nil, false
	}
	if _, isModel := a.models[n]; isModel {
		return n, many
	}
	return nil, false
}

func (a *analysis) fieldDocs(n *types.Named) map[string]string {
	out := map[string]string{}
	td := a.types_[n.Obj()]
	if td == nil {
		return out
	}
	st, ok := td.spec.Type.(*ast.StructType)
	if !ok {
		return out
	}
	for _, f := range st.Fields.List {
		doc := docText(f.Doc)
		if doc == "" {
			doc = docText(f.Comment)
		}
		for _, name := range f.Names {
			out[name.Name] = firstSentence(doc, "")
		}
	}
	return out
}

// tableName follows TableName() when it returns a constant, or text that
// can only be one constant: a local variable that holds one, or a
// package-level variable that nothing can change (constGlobal). Otherwise
// it is GORM's default naming (snake_case, pluralized).
func (a *analysis) tableName(n *types.Named) string {
	obj, _, _ := types.LookupFieldOrMethod(n, true, n.Obj().Pkg(), "TableName")
	if fn, ok := obj.(*types.Func); ok {
		if fd, ok := a.funcs[fn]; ok && fd.decl.Body != nil {
			for _, s := range fd.decl.Body.List {
				if r, ok := s.(*ast.ReturnStmt); ok && len(r.Results) == 1 {
					if v, ok := constString(fd.pkg.TypesInfo, r.Results[0]); ok {
						return v
					}
				}
			}
			// No constant: what the method returns, when all its return
			// statements can only give one text.
			if texts := a.sqlReturned(fn); len(texts) == 1 && texts[0] != "" && !strings.ContainsRune(texts[0], sqlUnknown) {
				return texts[0]
			}
		}
	}
	return plural(snake(n.Obj().Name()))
}

// parseGormTag parses `gorm:"column:x;type:varchar(10);not null"` into
// lower-case keys.
func parseGormTag(tag string) map[string]string {
	out := map[string]string{}
	v, ok := reflect.StructTag(tag).Lookup("gorm")
	if !ok {
		return out
	}
	if v == "-" {
		out["-"] = ""
		return out
	}
	for _, part := range strings.Split(v, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, val, _ := strings.Cut(part, ":")
		out[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(val)
	}
	return out
}

func columnName(field string, tags map[string]string) string {
	if c := tags["column"]; c != "" {
		return c
	}
	return snake(field)
}

// snake converts Go identifiers to GORM column names ("CategoryID" → "category_id").
func snake(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	var b strings.Builder
	for i, c := range r {
		if unicode.IsUpper(c) {
			if i > 0 && (unicode.IsLower(r[i-1]) || unicode.IsDigit(r[i-1]) || (i+1 < len(r) && unicode.IsLower(r[i+1]) && unicode.IsUpper(r[i-1]))) {
				b.WriteByte('_')
			}
			b.WriteRune(unicode.ToLower(c))
		} else {
			b.WriteRune(c)
		}
	}
	return b.String()
}

// plural is a small English pluralizer covering common table names.
func plural(s string) string {
	switch {
	case strings.HasSuffix(s, "y") && len(s) > 1 && !strings.ContainsRune("aeiou", rune(s[len(s)-2])):
		return s[:len(s)-1] + "ies"
	case strings.HasSuffix(s, "s"), strings.HasSuffix(s, "x"), strings.HasSuffix(s, "ch"), strings.HasSuffix(s, "sh"):
		return s + "es"
	default:
		return s + "s"
	}
}

func isInteger(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsInteger != 0
}

func isNullType(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "database/sql" && strings.HasPrefix(n.Obj().Name(), "Null")
}

func goSQLType(t types.Type) string {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := types.Unalias(t).(*types.Named); ok && n.Obj().Pkg() != nil {
		switch n.Obj().Pkg().Path() + "." + n.Obj().Name() {
		case "time.Time", gormPkg + ".DeletedAt":
			return "datetime"
		}
	}
	if b, ok := t.Underlying().(*types.Basic); ok {
		switch {
		case b.Kind() == types.Bool:
			return "boolean"
		case b.Info()&types.IsInteger != 0:
			if b.Kind() == types.Int64 || b.Kind() == types.Uint64 || b.Kind() == types.Int || b.Kind() == types.Uint {
				return "bigint"
			}
			return "integer"
		case b.Info()&types.IsFloat != 0:
			return "double"
		case b.Kind() == types.String:
			return "text"
		}
	}
	return types.TypeString(t, func(p *types.Package) string { return p.Name() })
}

// gormOps maps GORM finisher methods to SQL operations.
var gormOps = map[string]string{
	"First": "SELECT", "Take": "SELECT", "Last": "SELECT", "Find": "SELECT", "FindInBatches": "SELECT",
	"Scan": "SELECT", "Count": "SELECT", "Pluck": "SELECT", "Row": "SELECT", "Rows": "SELECT",
	"Create": "INSERT", "CreateInBatches": "INSERT", "FirstOrCreate": "INSERT",
	"Save": "UPDATE", "Update": "UPDATE", "Updates": "UPDATE", "UpdateColumn": "UPDATE", "UpdateColumns": "UPDATE",
	"Delete": "DELETE",
}

// tableAccess infers the tables an outbound method touches and how.
func (a *analysis) tableAccess(fn *types.Func) []model.TableAccess {
	if fn == nil {
		return nil
	}
	fn = fn.Origin()
	if v, ok := a.accessMemo[fn]; ok {
		return v
	}
	a.accessMemo[fn] = nil
	fd, ok := a.funcs[fn]
	if !ok || fd.decl.Body == nil {
		return nil
	}
	info := fd.pkg.TypesInfo
	models := map[*types.Named]bool{}
	ops := map[string]bool{}
	related := map[string]bool{}
	var raw []model.TableAccess
	ast.Inspect(fd.decl.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			if t := info.TypeOf(x); t != nil {
				a.noteModel(t, models)
			}
		case *ast.Ident:
			if v, ok := info.Defs[x].(*types.Var); ok {
				a.noteModel(v.Type(), models)
			}
		case *ast.CallExpr:
			raw = mergeAccess(raw, a.sqlStatementAccess(fn, info, x))
			if helper := gormDovelaFunc(info, x); helper == "FindPage" || helper == "FindPageByKeys" || helper == "FindAfter" || helper == "Get" {
				// Reads: the destination (FindPage, FindPageByKeys, FindAfter) or the type argument (Get[M])
				// names the model.
				ops["SELECT"] = true
				for _, arg := range x.Args {
					if t := info.TypeOf(arg); t != nil {
						a.noteModel(t, models)
					}
				}
				if id := funcIdent(x); id != nil {
					if inst, ok := info.Instances[id]; ok && inst.TypeArgs != nil {
						for i := 0; i < inst.TypeArgs.Len(); i++ {
							a.noteModel(inst.TypeArgs.At(i), models)
						}
					}
				}
			}
			sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr)
			if !ok || !isGormDB(info.TypeOf(sel.X)) {
				for _, callee := range a.callees(info, x) {
					if a.layer(callee) == model.LayerOutbound && callee != fn {
						raw = mergeAccess(raw, a.tableAccess(callee))
					}
				}
				return true
			}
			name := sel.Sel.Name
			if op, ok := gormOps[name]; ok {
				ops[op] = true
			}
			for _, arg := range x.Args {
				if t := info.TypeOf(arg); t != nil {
					a.noteModel(t, models)
				}
			}
			switch name {
			case "Preload", "Joins":
				if len(x.Args) > 0 {
					if s, ok := constString(info, x.Args[0]); ok {
						related[strings.Split(s, ".")[0]] = true
					}
				}
			case "Raw", "Exec":
				if len(x.Args) > 0 {
					if s, ok := constString(info, x.Args[0]); ok {
						raw = mergeAccess(raw, readSQL(s, true).tables)
					} else {
						// Text built at run time: its constant parts.
						for _, s := range a.sqlTextsOf(fn, x.Args[0]) {
							raw = mergeAccess(raw, a.builtSQL(s, true).tables)
						}
					}
				}
			}
		}
		return true
	})
	var out []model.TableAccess
	opList := sortedCodes(ops)
	for n := range models {
		t := a.models[n]
		if t == nil {
			continue
		}
		tOps := opList
		if t.SoftDelete && ops["DELETE"] {
			tOps = replaceOp(tOps, "DELETE", "UPDATE (soft delete)")
		}
		if len(tOps) > 0 {
			out = append(out, model.TableAccess{Table: t.Name, Operations: tOps})
		}
		for _, rel := range t.Relations {
			if related[rel.Field] {
				out = append(out, model.TableAccess{Table: rel.Table, Operations: []string{"SELECT"}})
			}
		}
		for _, rel := range a.manyToMany[t] {
			if related[rel.Field] {
				out = append(out, model.TableAccess{Table: rel.Table, Operations: []string{"SELECT"}})
			}
		}
	}
	out = mergeAccess(out, raw)
	sort.Slice(out, func(i, j int) bool { return out[i].Table < out[j].Table })
	a.accessMemo[fn] = out
	return out
}

func replaceOp(ops []string, from, to string) []string {
	out := make([]string, 0, len(ops))
	for _, o := range ops {
		if o == from {
			o = to
		}
		out = append(out, o)
	}
	return out
}

func (a *analysis) noteModel(t types.Type, into map[*types.Named]bool) {
	for {
		switch x := types.Unalias(t).(type) {
		case *types.Pointer:
			t = x.Elem()
			continue
		case *types.Slice:
			t = x.Elem()
			continue
		case *types.Named:
			if _, ok := a.models[x]; ok {
				into[x] = true
			}
		}
		return
	}
}

// mergeAccess unions table accesses.
func mergeAccess(dst, src []model.TableAccess) []model.TableAccess {
	for _, s := range src {
		found := false
		for i := range dst {
			if dst[i].Table == s.Table {
				found = true
				for _, op := range s.Operations {
					if !contains(dst[i].Operations, op) {
						dst[i].Operations = append(dst[i].Operations, op)
					}
				}
				sort.Strings(dst[i].Operations)
			}
		}
		if !found {
			dst = append(dst, model.TableAccess{Table: s.Table, Operations: append([]string(nil), s.Operations...)})
		}
	}
	return dst
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// checkUnitOfWork verifies that outbound adapters reach the database only
// through gormdovela.Conn(ctx, db), so transactions (and simulations) cover
// every statement (DOV500). The same access in a function of another layer
// is a warning (DOV501), which leaves simulations on.
func (a *analysis) checkUnitOfWork() {
	if a.cfg.Simulation.Disabled || !a.usesGorm {
		return
	}
	for fn, fd := range a.funcs {
		if fd.decl.Body == nil {
			continue
		}
		outbound := a.layer(fn) == model.LayerOutbound
		info := fd.pkg.TypesInfo
		track := &handles{safe: map[*types.Var]bool{}}
		safeVars := track.safe
		declared := map[*types.Var]bool{} // without a value yet
		ctxs := contexts{}
		ctxs.params(info, fd.decl.Type)
		// Function literal parameters of type *gorm.DB (db.Transaction callbacks)
		// derive from a checked chain: every call that passes a *gorm.DB is
		// checked below.
		ast.Inspect(fd.decl.Body, func(n ast.Node) bool {
			if fl, ok := n.(*ast.FuncLit); ok {
				ctxs.params(info, fl.Type)
				for _, f := range fl.Type.Params.List {
					for _, name := range f.Names {
						if v, ok := info.Defs[name].(*types.Var); ok && isGormDB(v.Type()) {
							safeVars[v] = true
						}
					}
				}
			}
			return true
		})
		// Parameters of non-method helpers (db *gorm.DB) are the caller's
		// responsibility: every call that passes a *gorm.DB, to a function
		// or to a method, is checked below. So is the parameter of a GORM
		// hook (BeforeCreate, AfterFind...): GORM passes it the handle of
		// the statement that runs the hook, and that statement is checked
		// where it starts. Outside the outbound layer the parameter of every
		// method is the caller's as well: a scope (func (f Filter) Scope(db
		// *gorm.DB) *gorm.DB), a GormValue, a method that a hook hands its
		// handle to. In an outbound adapter a method starts its queries from
		// gormdovela.Conn, as release v1.2.0 required.
		if fd.decl.Recv == nil || !outbound || gormHook(fn) {
			for _, f := range fd.decl.Type.Params.List {
				for _, name := range f.Names {
					if v, ok := info.Defs[name].(*types.Var); ok && isGormDB(v.Type()) {
						safeVars[v] = true
					}
				}
			}
		}
		reported := map[token.Pos]bool{}
		// report gives DOV500 with hint in an outbound adapter, and DOV501
		// with the hint outside in any other layer.
		report := func(at ast.Node, hint, outside string) {
			if !outbound {
				a.outsideLayer(at.Pos(), fn, outside)
				return
			}
			a.d.errorf(at.Pos(), "DOV500", hint, "%s queries the database without the request context's transaction", fn.FullName())
			a.unsafeDB = append(a.unsafeDB, a.source(at.Pos())+" "+fn.Name())
		}
		unsafeAt := func(at ast.Node, hint string) { report(at, hint, outsideLayerHint) }
		ast.Inspect(fd.decl.Body, func(n ast.Node) bool {
			track.visit(n)
			safeVars := track.safe
			switch x := n.(type) {
			case *ast.AssignStmt:
				ctxs.assign(info, x)
				// q, err := helper(gormdovela.Conn(ctx, r.db)): a helper with several
				// results whose *gorm.DB results derive from safe arguments.
				if call, ok := singleCall(x); ok && len(x.Lhs) > 1 {
					safe := a.safeHelperCall(info, call, safeVars)
					for _, lhs := range x.Lhs {
						if v := assignedVar(info, lhs); v != nil && isGormDB(v.Type()) && (safe || declared[v]) {
							safeVars[v] = safe
							delete(declared, v)
						}
					}
				}
				for i, lhs := range x.Lhs {
					if i < len(x.Rhs) && len(x.Lhs) == len(x.Rhs) {
						if id, ok := lhs.(*ast.Ident); ok {
							v, _ := info.Defs[id].(*types.Var)
							if v == nil {
								v, _ = info.Uses[id].(*types.Var)
							}
							if v != nil && isGormDB(v.Type()) {
								// A variable is safe while its value is: q = r.db
								// after q := gormdovela.Conn(ctx, r.db) is not.
								safeVars[v] = a.safeChain(info, x.Rhs[i], safeVars)
								delete(declared, v)
							}
						}
					}
				}
			case *ast.ValueSpec:
				ctxs.declare(info, x)
				for i, id := range x.Names {
					v, ok := info.Defs[id].(*types.Var)
					if !ok || !isGormDB(v.Type()) {
						continue
					}
					switch {
					case i < len(x.Values):
						safeVars[v] = a.safeChain(info, x.Values[i], safeVars)
					case len(x.Values) == 0:
						// nil until something is assigned, which decides.
						safeVars[v], declared[v] = true, true
					}
				}
			case *ast.CallExpr:
				callee := calleeOf(info, x)
				if pickTx(callee, gormDovelaPkg) && len(x.Args) > 0 && !ctxs.request(info, x.Args[0]) {
					hint := "pass the request's ctx (or a context derived from it) to gormdovela." + callee.Name() + ": the context picks the transaction, so context.Background() leaves it"
					report(x, hint, hint)
				}
				// A *gorm.DB passed to a function or method (a helper, a
				// closure, gorm.G) must come from gormdovela.Conn too.
				if sig, ok := types.Unalias(info.TypeOf(x.Fun)).(*types.Signature); ok && !inPackage(callee, gormDovelaPkg) {
					for i, arg := range x.Args {
						if pt := paramType(sig, i, x); pt == nil || !isGormDB(pt) {
							continue
						}
						if root := chainRoot(arg); !reported[root.Pos()] && !a.safeChain(info, arg, safeVars) {
							reported[root.Pos()] = true
							unsafeAt(arg, "pass gormdovela.Conn(ctx, r.db), not the raw handle, so the callee joins the request's unit of work")
						}
					}
				}
				if helper := gormDovelaFunc(info, x); (helper == "FindPage" || helper == "FindPageByKeys" || helper == "FindAfter" || helper == "Get") && len(x.Args) > 0 {
					// FindPage, FindPageByKeys, FindAfter and Get run the query they receive: that query is the access.
					if root := chainRoot(x.Args[0]); !reported[root.Pos()] && !a.safeChain(info, x.Args[0], safeVars) {
						reported[root.Pos()] = true
						unsafeAt(x, "start every query with gormdovela.Conn(ctx, r.db) so it joins the request's unit of work")
					}
					return true
				}
				sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr)
				if !ok || !isGormDB(info.TypeOf(sel.X)) && !embeddedHandle(info, sel, isGormDB) {
					return true
				}
				if sel.Sel.Name == "WithContext" || sel.Sel.Name == "Session" {
					return true // building a handle is not an access; its use is checked
				}
				if !outbound && sel.Sel.Name == "DB" && (a.usesSQL || !runsStatementOn(info, fd.decl.Body, x)) {
					// DB() runs nothing: a health check takes the *sql.DB
					// to ping it. The statements on that *sql.DB are those
					// of the database/sql check, which runs in a module
					// that uses sqldovela; in any other, a statement that
					// this function runs on it is reported here.
					return true
				}
				root := chainRoot(sel.X)
				if reported[root.Pos()] || a.safeChain(info, sel.X, safeVars) {
					return true
				}
				reported[root.Pos()] = true
				unsafeAt(x, "start every query with gormdovela.Conn(ctx, r.db) so it joins the request's unit of work")
			}
			return true
		})
	}
}

// runsStatementOn reports whether body runs a statement on the *sql.DB that
// call, a call of (*gorm.DB).DB, returns: a variable gets the result, and the
// body calls one of sqlRunners on that variable.
func runsStatementOn(info *types.Info, body ast.Node, call *ast.CallExpr) bool {
	var v *types.Var
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if len(x.Rhs) == 1 && ast.Unparen(x.Rhs[0]) == call {
				v = assignedVar(info, x.Lhs[0])
			}
		case *ast.ValueSpec:
			if len(x.Values) == 1 && ast.Unparen(x.Values[0]) == call {
				v, _ = info.Defs[x.Names[0]].(*types.Var)
			}
		}
		return v == nil
	})
	if v == nil {
		return false
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && !found {
			if sel, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok && sqlRunners[sel.Sel.Name] {
				id, _ := ast.Unparen(sel.X).(*ast.Ident)
				found = id != nil && info.Uses[id] == v
			}
		}
		return !found
	})
	return found
}

// gormHooks are the names of the methods that GORM calls on a model around a
// statement.
var gormHooks = map[string]bool{
	"BeforeSave": true, "AfterSave": true, "BeforeCreate": true, "AfterCreate": true,
	"BeforeUpdate": true, "AfterUpdate": true, "BeforeDelete": true, "AfterDelete": true, "AfterFind": true,
}

// gormHook reports whether fn is a hook of a GORM model: a method with one of
// the names of gormHooks and the form func(*gorm.DB) error.
func gormHook(fn *types.Func) bool {
	sig := fn.Type().(*types.Signature)
	return sig.Recv() != nil && gormHooks[fn.Name()] && sig.Params().Len() == 1 && isGormDB(sig.Params().At(0).Type()) &&
		sig.Results().Len() == 1 && isError(sig.Results().At(0).Type())
}

// singleCall returns the call of an assignment with one call on the right.
func singleCall(x *ast.AssignStmt) (*ast.CallExpr, bool) {
	if len(x.Rhs) != 1 {
		return nil, false
	}
	call, ok := ast.Unparen(x.Rhs[0]).(*ast.CallExpr)
	return call, ok
}

// singleResult returns the call of a return statement with one call.
func singleResult(x *ast.ReturnStmt) (*ast.CallExpr, bool) {
	if len(x.Results) != 1 {
		return nil, false
	}
	call, ok := ast.Unparen(x.Results[0]).(*ast.CallExpr)
	return call, ok
}

// assignedVar returns the variable an assignment target names, if any.
func assignedVar(info *types.Info, lhs ast.Expr) *types.Var {
	id, ok := lhs.(*ast.Ident)
	if !ok {
		return nil
	}
	if v, ok := info.Defs[id].(*types.Var); ok {
		return v
	}
	v, _ := info.Uses[id].(*types.Var)
	return v
}

// gormDovelaFunc returns the name of the gormdovela function that call calls,
// or "".
func gormDovelaFunc(info *types.Info, call *ast.CallExpr) string {
	id := funcIdent(call)
	if id == nil {
		return ""
	}
	fn, ok := info.Uses[id].(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != gormDovelaPkg {
		return ""
	}
	return fn.Name()
}

// funcIdent returns the name of a package-qualified function in a call, with
// or without explicit type arguments: pkg.F(...), pkg.F[T](...).
func funcIdent(call *ast.CallExpr) *ast.Ident {
	fun := ast.Unparen(call.Fun)
	switch x := fun.(type) {
	case *ast.IndexExpr:
		fun = x.X
	case *ast.IndexListExpr:
		fun = x.X
	}
	if sel, ok := fun.(*ast.SelectorExpr); ok {
		return sel.Sel
	}
	return nil
}

// chainRoot unwraps a method chain (a.b().c().d) down to its first operand.
func chainRoot(e ast.Expr) ast.Expr {
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.CallExpr:
			if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok {
				e = sel.X
				continue
			}
			return x
		case *ast.SelectorExpr:
			// A field access (r.db) is a root; a method value continues.
			return x
		default:
			return x
		}
	}
}

// safeChain reports whether a *gorm.DB expression starts at gormdovela.Conn or
// at a variable known to be safe.
func (a *analysis) safeChain(info *types.Info, e ast.Expr, safeVars map[*types.Var]bool) bool {
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.CallExpr:
			if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok {
				if fn, ok := info.Uses[sel.Sel].(*types.Func); ok && fn.Pkg() != nil && fn.Pkg().Path() == gormDovelaPkg && fn.Name() == "Conn" {
					return true
				}
				if isGormDB(info.TypeOf(sel.X)) || embeddedHandle(info, sel, isGormDB) {
					e = sel.X
					continue
				}
			}
			return a.safeHelperCall(info, x, safeVars)
		case *ast.Ident:
			v, _ := info.Uses[x].(*types.Var)
			return v != nil && safeVars[v]
		default:
			return false
		}
	}
}

// safeHelperCall reports whether call runs a helper that builds the *gorm.DB it
// returns from its *gorm.DB parameters, with every such argument safe, as in
// filter(gormdovela.Conn(ctx, r.db), f), or a method that starts it with
// gormdovela.Conn, as in r.conn(ctx).
func (a *analysis) safeHelperCall(info *types.Info, call *ast.CallExpr, safeVars map[*types.Var]bool) bool {
	var id *ast.Ident
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	}
	if id == nil {
		return false
	}
	fn, ok := info.Uses[id].(*types.Func)
	if !ok {
		return false
	}
	fn = fn.Origin()
	sig := fn.Type().(*types.Signature)
	gormArgs := 0
	for i, arg := range call.Args {
		if i >= sig.Params().Len() || !isGormDB(sig.Params().At(i).Type()) {
			continue
		}
		if !a.safeChain(info, arg, safeVars) {
			return false
		}
		gormArgs++
	}
	return (gormArgs > 0 || sig.Recv() != nil) && a.derivesFromParams(fn)
}

// derivesFromParams reports whether every *gorm.DB that fn returns is built
// from its *gorm.DB parameters (or from gormdovela.Conn), so its result is as
// safe as its arguments.
func (a *analysis) derivesFromParams(fn *types.Func) bool {
	if v, ok := a.derivedMemo[fn]; ok {
		return v
	}
	if a.derivedMemo == nil {
		a.derivedMemo = map[*types.Func]bool{}
	}
	a.derivedMemo[fn] = false // recursive helpers are not trusted
	fd, ok := a.funcs[fn]
	if !ok || fd.decl.Body == nil {
		return false
	}
	info := fd.pkg.TypesInfo
	safe := map[*types.Var]bool{}
	for _, f := range fd.decl.Type.Params.List {
		for _, name := range f.Names {
			if v, ok := info.Defs[name].(*types.Var); ok && isGormDB(v.Type()) {
				safe[v] = true
			}
		}
	}
	derived := true
	ast.Inspect(fd.decl.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false // its returns belong to the literal
		case *ast.AssignStmt:
			if len(x.Lhs) != len(x.Rhs) {
				return true
			}
			for i, lhs := range x.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}
				v, _ := info.Defs[id].(*types.Var)
				if v == nil {
					v, _ = info.Uses[id].(*types.Var)
				}
				if v != nil && isGormDB(v.Type()) {
					safe[v] = a.safeChain(info, x.Rhs[i], safe)
				}
			}
		case *ast.ReturnStmt:
			for _, r := range x.Results {
				if isGormDB(info.TypeOf(r)) && !a.safeChain(info, r, safe) {
					derived = false
				}
			}
			results := fn.Type().(*types.Signature).Results()
			if len(x.Results) >= results.Len() {
				return true
			}
			// return f(q), with the results of f, or a bare return.
			call, _ := singleResult(x)
			for i := 0; i < results.Len(); i++ {
				if v := results.At(i); isGormDB(v.Type()) && !safe[v] && (call == nil || !a.safeHelperCall(info, call, safe)) {
					derived = false
				}
			}
		}
		return true
	})
	a.derivedMemo[fn] = derived
	return derived
}
