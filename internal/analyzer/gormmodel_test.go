package analyzer_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/diagram"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// modelTables runs the analyzer on the base application with the GORM
// models of src and returns its manifest.
func modelTables(t *testing.T, files map[string]string) *model.Manifest {
	t.Helper()
	f := testmod.Base()
	for name, src := range files {
		f["internal/memory/"+name] = src
	}
	res := run(t, f, tableGormStubs(f)...)
	if res.Manifest == nil {
		t.Fatalf("no manifest: %v", res.Diagnostics)
	}
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected diagnostic: %s", d)
	}
	return res.Manifest
}

// tablesNamed returns the tables of the manifest with this name.
func tablesNamed(m *model.Manifest, name string) []model.Table {
	var out []model.Table
	for _, t := range m.Tables {
		if t.Name == name {
			out = append(out, t)
		}
	}
	return out
}

// tableText writes the columns and the relations of a table.
func tableText(t model.Table) string {
	var parts []string
	for _, c := range t.Columns {
		s := fmt.Sprintf("%s %s", c.Name, c.Type)
		if c.PrimaryKey {
			s += " pk"
		}
		if c.ForeignKey != "" {
			s += " -> " + c.ForeignKey
		}
		parts = append(parts, s)
	}
	for _, r := range t.Relations {
		parts = append(parts, fmt.Sprintf("%s %s.%s by %s (%s)", r.Kind, r.Table, r.References, r.ForeignKey, r.Field))
	}
	return strings.Join(parts, "; ")
}

// lineOf returns the line of src that holds text, counted from 1.
func lineOf(t *testing.T, src, text string) int {
	t.Helper()
	i := strings.Index(src, text)
	if i < 0 {
		t.Fatalf("the source does not hold %q", text)
	}
	return strings.Count(src[:i], "\n") + 1
}

// TestTableNameForms: the name of a table follows what TableName returns
// when it can only be one text.
func TestTableNameForms(t *testing.T) {
	t.Parallel()
	m := modelTables(t, map[string]string{"models.go": tableModels})
	got := map[string]string{}
	for _, table := range m.Tables {
		got[table.Model] = table.Name
	}
	for typ, want := range map[string]string{
		"memory.User":       "app_users",    // a literal
		"memory.Language":   "langs",        // a named constant
		"memory.Role":       "app_roles",    // a constant expression
		"memory.Profile":    "profile_rows", // the return after an if
		"memory.Item":       "items_v2",     // a package variable that nothing changes
		"memory.OrderItem":  "order_items",  // a local variable with one value
		"memory.Draft":      "drafts",       // a package variable that the package changes: the default name
		"memory.Audit":      "audits",       // an exported package variable: the default name
		"memory.Entry":      "app_roles",    // the method of the embedded model
		"memory.Stamps":     "stampses",     // no method: the default name
		"memory.Thing":      "",             // not a model
		"memory.User.Roles": "user_roles",   // a join table
	} {
		if got[typ] != want {
			t.Errorf("%s: table %q, want %q", typ, got[typ], want)
		}
	}
}

// moreTableNames are forms of TableName that give the default name, and
// forms that give the name returned.
const moreTableNames = `package memory

// Alpha is a model.
type Alpha struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

var alphaSuffix = "_v2"

// TableName adds two things that are known.
func (Alpha) TableName() string {
	name := "alphas" + alphaSuffix
	return name
}

// Beta is a model.
type Beta struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

var tenant string

// TableName has a part that is known at run time only.
func (Beta) TableName() string { return tenant + "_betas" }

// Gamma is a model.
type Gamma struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

var old bool

// TableName has a local variable with two values.
func (Gamma) TableName() string {
	name := "gammas_new"
	if old {
		name = "gammas_old"
	}
	return name
}

// Delta is a model.
type Delta struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

func deltaName() string { return "deltas_v3" }

// TableName calls a function that returns one text.
func (Delta) TableName() string { return deltaName() }

// Epsilon is a model.
type Epsilon struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

// TableName is empty text, which is not a name.
func (Epsilon) TableName() string {
	var name string
	return name
}
`

func TestTableNameOfBuiltText(t *testing.T) {
	t.Parallel()
	m := modelTables(t, map[string]string{"names.go": moreTableNames})
	got := map[string]string{}
	for _, table := range m.Tables {
		got[table.Model] = table.Name
	}
	for typ, want := range map[string]string{
		"memory.Alpha":   "alphas_v2",
		"memory.Beta":    "betas",
		"memory.Gamma":   "gammas",
		"memory.Delta":   "deltas_v3",
		"memory.Epsilon": "epsilons",
	} {
		if got[typ] != want {
			t.Errorf("%s: table %q, want %q", typ, got[typ], want)
		}
	}
}

// TestManyToMany: a many2many field adds its join table once, with the two
// keys that GORM gives it, and is not a has_many relation; an embedded
// struct is not a relation.
func TestManyToMany(t *testing.T) {
	t.Parallel()
	m := modelTables(t, map[string]string{"models.go": tableModels})
	source := func(field string) string {
		return fmt.Sprintf("internal/memory/models.go:%d", lineOf(t, tableModels, field))
	}
	for _, c := range []struct{ name, model, source, want string }{
		// Declared by both models: the table is added once, from the model
		// whose type comes first by name.
		{"user_languages", "memory.Language.Users", source("\tUsers []User"),
			"language_code text pk -> langs.code; user_id bigint pk -> app_users.id; belongs_to langs.code by language_code (Language); belongs_to app_users.id by user_id (User)"},
		{"user_roles", "memory.User.Roles", source("\tRoles     []Role"),
			"user_refer bigint pk -> app_users.id; role_refer bigint pk -> app_roles.id; belongs_to app_users.id by user_refer (User); belongs_to app_roles.id by role_refer (Role)"},
		{"user_friends", "memory.User.Friends", source("\tFriends   []*User"),
			"user_id bigint pk -> app_users.id; friend_id bigint pk -> app_users.id; belongs_to app_users.id by user_id (User); belongs_to app_users.id by friend_id (Friend)"},
		{"user_profiles", "memory.User.Profiles", source("\tProfiles  []Profile"),
			"user_refer_id bigint pk -> app_users.refer; profile_refer bigint pk -> profile_rows.user_refer; belongs_to app_users.refer by user_refer_id (User); belongs_to profile_rows.user_refer by profile_refer (Profile)"},
	} {
		tables := tablesNamed(m, c.name)
		if len(tables) != 1 {
			t.Errorf("%s: %d tables, want 1", c.name, len(tables))
			continue
		}
		table := tables[0]
		if got := tableText(table); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
		if table.Model != c.model || table.Source != c.source || table.Package != "internal/memory" || table.SoftDelete {
			t.Errorf("%s: model %q, source %q, package %q; want %q, %q", c.name, table.Model, table.Source, table.Package, c.model, c.source)
		}
		for _, col := range table.Columns {
			if col.GoType == "" || col.AutoIncrement || col.Nullable {
				t.Errorf("%s.%s: %+v", c.name, col.Name, col)
			}
		}
	}
	// A model declares the join table: nothing is added, and the model is
	// the table.
	if tables := tablesNamed(m, "order_items"); len(tables) != 1 || tables[0].Model != "memory.OrderItem" {
		t.Errorf("order_items: %+v", tables)
	}
	// The other side is not a model: as in v1.2.0, a column and no table.
	if tables := tablesNamed(m, "user_things"); len(tables) != 0 {
		t.Errorf("user_things: %+v", tables)
	}
	users := tablesNamed(m, "app_users")
	if len(users) != 1 {
		t.Fatalf("app_users: %d tables", len(users))
	}
	if len(users[0].Relations) != 0 {
		t.Errorf("app_users has relations for its many2many fields or its embedded struct: %s", tableText(users[0]))
	}
	found := false
	for _, col := range users[0].Columns {
		found = found || col.Name == "created_at" // of the embedded struct
	}
	if !found {
		t.Errorf("app_users lost the column of its embedded struct: %s", tableText(users[0]))
	}
	for _, table := range m.Tables {
		if table.Model == "memory.Entry" && len(table.Relations) != 0 {
			t.Errorf("a model that embeds another has a relation to it: %s", tableText(table))
		}
		if table.Model == "memory.Language" && len(table.Relations) != 0 {
			t.Errorf("langs: %s", tableText(table))
		}
	}
	// The join tables come after the tables of the models, sorted by name.
	var order []string
	for _, table := range m.Tables[max(0, len(m.Tables)-4):] {
		order = append(order, table.Name)
	}
	if got := strings.Join(order, " "); got != "user_friends user_languages user_profiles user_roles" {
		t.Errorf("the last tables are %q", got)
	}
	// They are not components of the architecture.
	arch, _ := json.Marshal(m.Architecture)
	if strings.Contains(string(arch), "user_languages") {
		t.Errorf("a join table is a component: %s", arch)
	}

	// The diagrams draw both links of each join table, and no link between
	// the two models.
	er := diagram.ERMermaid(m, "en")
	for _, want := range []string{
		"  app_users ||--o{ user_languages : \"user_id\"\n",
		"  langs ||--o{ user_languages : \"language_code\"\n",
		"  app_users ||--o{ user_friends : \"user_id\"\n",
		"  app_users ||--o{ user_friends : \"friend_id\"\n",
		"  profile_rows ||--o{ user_profiles : \"profile_refer\"\n",
		"  user_roles {\n    bigint user_refer PK,FK\n    bigint role_refer PK,FK\n  }\n",
	} {
		if !strings.Contains(er, want) {
			t.Errorf("the ER diagram has no %q:\n%s", want, er)
		}
	}
	for _, not := range []string{"app_users ||--o{ langs", "langs ||--o{ app_users", "stampses ||", "|| stampses", "app_roles ||--o| app_roles"} {
		if strings.Contains(er, not) {
			t.Errorf("the ER diagram has %q:\n%s", not, er)
		}
	}
	if svg := diagram.ERSVG(m, "en"); !strings.Contains(svg, "user_languages.user_id → app_users.id") || !strings.Contains(svg, "user_languages.language_code → langs.code") {
		t.Errorf("the drawing of the data model has no link of user_languages")
	}
}

// joinModels are many2many relations with a documented field, keys of
// several columns, a field named as its type, a key that is not a column,
// and names of fields in the tags written in lower case.
const joinModels = `package memory

// Team has members.
type Team struct {
	TenantID uint ` + "`gorm:\"primarykey\"`" + `
	Code     string ` + "`gorm:\"primarykey;type:varchar(8)\"`" + `
	// Members are the people of the team. They can be in many teams.
	Members []Person ` + "`gorm:\"many2many:team_members\"`" + `
	Broken  []Person ` + "`gorm:\"many2many:team_broken;foreignKey:Missing\"`" + `
	Leads   []Person ` + "`gorm:\"many2many:team_leads;joinForeignKey:team_code,Tenant;foreignKey:Code,TenantID;references:Email\"`" + `
}

// Person is a member.
type Person struct {
	ID     uint   ` + "`gorm:\"primarykey\"`" + `
	Email  string ` + "`gorm:\"column:mail;unique\"`" + `
	Person []Person ` + "`gorm:\"many2many:person_links\"`" + `
	Peers  []*Person ` + "`gorm:\"many2many:person_peers\"`" + `
	Boxes  []Box ` + "`gorm:\"many2many:person_boxes\"`" + `
}

// Box has no primary key.
type Box struct {
	Label string ` + "`gorm:\"size:10\"`" + `
}
`

func TestManyToManyKeys(t *testing.T) {
	t.Parallel()
	m := modelTables(t, map[string]string{"join.go": joinModels})
	for name, want := range map[string]string{
		// Every column of the primary key of each side.
		"team_members": "team_tenant_id bigint pk -> teams.tenant_id; team_code varchar(8) pk -> teams.code; person_id bigint pk -> persons.id; " +
			"belongs_to teams.tenant_id by team_tenant_id (Team); belongs_to teams.code by team_code (Team); belongs_to persons.id by person_id (Person)",
		// The keys and the names of the tags, in their order; a key that is
		// not the primary key.
		"team_leads": "team_code varchar(8) pk -> teams.code; tenant bigint pk -> teams.tenant_id; person_email text pk -> persons.mail; " +
			"belongs_to teams.code by team_code (Team); belongs_to teams.tenant_id by tenant (Team); belongs_to persons.mail by person_email (Person)",
		// A field named as its type: GORM adds Reference.
		"person_links": "person_id bigint pk -> persons.id; person_id_reference bigint pk -> persons.id; " +
			"belongs_to persons.id by person_id (Person); belongs_to persons.id by person_id_reference (Person)",
		"person_peers": "person_id bigint pk -> persons.id; peer_id bigint pk -> persons.id; " +
			"belongs_to persons.id by person_id (Person); belongs_to persons.id by peer_id (Peer)",
	} {
		tables := tablesNamed(m, name)
		if len(tables) != 1 {
			t.Errorf("%s: %d tables, want 1", name, len(tables))
			continue
		}
		if got := tableText(tables[0]); got != want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, want)
		}
	}
	for _, got := range tablesNamed(m, "team_members") {
		if got.Doc != "Members are the people of the team." || got.Source != fmt.Sprintf("internal/memory/join.go:%d", lineOf(t, joinModels, "\tMembers []Person")) {
			t.Errorf("team_members: doc %q, source %q", got.Doc, got.Source)
		}
	}
	// A key that is not a column of the model, or a model without a primary
	// key: the columns of the join table are not known, so it is not added.
	// The field is still not a has_many relation.
	for _, name := range []string{"team_broken", "person_boxes"} {
		if tables := tablesNamed(m, name); len(tables) != 0 {
			t.Errorf("%s: %s", name, tableText(tables[0]))
		}
	}
	for _, table := range m.Tables {
		for _, r := range table.Relations {
			if r.Kind != model.RelBelongsTo {
				t.Errorf("%s has the relation %+v", table.Name, r)
			}
		}
	}
}

// TestModelsDoNotDependOnOrder: the tables of the models, their names and
// their join tables are the same when the declarations are in another order
// and in other files.
func TestModelsDoNotDependOnOrder(t *testing.T) {
	t.Parallel()
	tables := func(files map[string]string) string {
		m := modelTables(t, files)
		var b strings.Builder
		for _, table := range m.Tables {
			table.Source = ""
			j, _ := json.Marshal(table)
			b.Write(j)
			b.WriteByte('\n')
		}
		return b.String()
	}
	const header = "package memory\n"
	body := strings.TrimPrefix(joinModels, header)
	decls := strings.Split(strings.TrimSpace(body), "\n\n")
	if len(decls) != 3 {
		t.Fatalf("%d declarations", len(decls))
	}
	one := tables(map[string]string{"join.go": joinModels, "names.go": moreTableNames})
	other := tables(map[string]string{
		"a.go": header + "\n" + decls[2] + "\n\n" + decls[1] + "\n",
		"z.go": header + "\n" + decls[0] + "\n",
		"b.go": moreTableNames,
	})
	if one != other {
		t.Errorf("the tables depend on the order of the declarations:\n%s\nand\n%s", one, other)
	}
	if !strings.Contains(one, `"name":"team_members"`) || !strings.Contains(one, `"name":"alphas_v2"`) {
		t.Errorf("the tables are not those of the models:\n%s", one)
	}
}

// TestPreloadOfManyToMany: loading a many2many relation reads the other
// table, as in v1.2.0.
func TestPreloadOfManyToMany(t *testing.T) {
	t.Parallel()
	a := tableApp{
		name:    "gorm_preload",
		imports: []string{"github.com/LautaroTiamat/dovela/contrib/gormdovela", "gorm.io/gorm"},
		fields:  "\tdb *gorm.DB\n",
		cases: []tableCase{
			{"Languages", "var users []User\n\tgormdovela.Conn(ctx, s.db).Preload(\"Languages\").Find(&users)"},
			{"Roles", "var users []User\n\tgormdovela.Conn(ctx, s.db).Joins(\"Roles\").Preload(\"Profiles.Owner\").Find(&users)"},
			{"Plain", "var users []User\n\tgormdovela.Conn(ctx, s.db).Find(&users)"},
		},
		stubs: func(f testmod.Files) []string {
			f["internal/memory/models.go"] = tableModels
			lines := tableGormStubs(f)
			f["third_party/gorm/preload.go"] = "package gorm\n\n// Preload is a stub.\nfunc (db *DB) Preload(query string, args ...any) *DB { return db }\n\n// Joins is a stub.\nfunc (db *DB) Joins(query string, args ...any) *DB { return db }\n\n// Find is a stub.\nfunc (db *DB) Find(dest any, conds ...any) *DB { return db }\n"
			return lines
		},
	}
	_, got := caseTables(t, a)
	for name, want := range map[string]string{
		"Languages": "app_users: SELECT; langs: SELECT",
		"Roles":     "app_roles: SELECT; app_users: SELECT; profile_rows: SELECT",
		"Plain":     "app_users: SELECT",
	} {
		if got[name] != want {
			t.Errorf("%s: tables %q, want %q", name, got[name], want)
		}
	}
}
