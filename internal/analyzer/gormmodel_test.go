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
	// the table, with a link to each side through the columns that GORM uses.
	if tables := tablesNamed(m, "order_items"); len(tables) != 1 || tables[0].Model != "memory.OrderItem" {
		t.Errorf("order_items: %+v", tables)
	} else if got, want := tableText(tables[0]), "user_id bigint pk -> app_users.id; item_id bigint pk -> items_v2.id; belongs_to app_users.id by user_id (User); belongs_to items_v2.id by item_id (Item)"; got != want {
		t.Errorf("order_items:\n got %s\nwant %s", got, want)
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
	// key: the columns of the join table are not known, so it is not added,
	// and the field keeps the link that v1.2.0 drew.
	for _, name := range []string{"team_broken", "person_boxes"} {
		if tables := tablesNamed(m, name); len(tables) != 0 {
			t.Errorf("%s: %s", name, tableText(tables[0]))
		}
	}
	var others []string
	for _, table := range m.Tables {
		for _, r := range table.Relations {
			if r.Kind != model.RelBelongsTo {
				others = append(others, fmt.Sprintf("%s %s %s.%s by %s (%s)", table.Name, r.Kind, r.Table, r.References, r.ForeignKey, r.Field))
			}
		}
	}
	if got, want := strings.Join(others, "; "), "persons has_many boxes.id by person_id (Boxes); teams has_many persons.id by missing (Broken)"; got != want {
		t.Errorf("the relations that are not of a join table:\n got %s\nwant %s", got, want)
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

// namedJoinModels are many2many relations whose names GORM does not take as
// written: tags that are not in lower case, a join table that a model
// declares, relations of a model to itself with fields in irregular plurals,
// a key with the tag of older versions of GORM, and a relation in an
// embedded struct.
const namedJoinModels = `package memory

// Account has relations whose tags are not in lower case.
type Account struct {
	ID       uint     ` + "`gorm:\"primarykey\"`" + `
	Roles    []Role   ` + "`gorm:\"many2many:AccountRoles\"`" + `
	More     []Role   ` + "`gorm:\"many2many:AccountRole\"`" + `
	Tags     []Tag    ` + "`gorm:\"many2many:ACCOUNT_TAGS\"`" + `
	Statuses []Status ` + "`gorm:\"many2many:AccountStatus\"`" + `
	APIKeys  []APIKey ` + "`gorm:\"many2many:AccountAPIKeys\"`" + `
	People   []Person ` + "`gorm:\"many2many:AccountPerson\"`" + `
}

// AccountRole declares the join table of the roles of an account.
type AccountRole struct {
	AccountID uint ` + "`gorm:\"primaryKey\"`" + `
	RoleID    uint ` + "`gorm:\"primaryKey\"`" + `
}

// Role is a role.
type Role struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

// Tag is a tag.
type Tag struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

// Status is a status.
type Status struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

// APIKey is a key.
type APIKey struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

// Person has a field with the plural of its own name.
type Person struct {
	ID     uint      ` + "`gorm:\"primarykey\"`" + `
	People []*Person ` + "`gorm:\"many2many:person_people\"`" + `
}

// Node has relations to itself.
type Node struct {
	ID        uint    ` + "`gorm:\"primarykey\"`" + `
	Children  []*Node ` + "`gorm:\"many2many:node_children\"`" + `
	Movies    []*Node ` + "`gorm:\"many2many:node_movies\"`" + `
	Statuses  []*Node ` + "`gorm:\"many2many:node_statuses\"`" + `
	People    []*Node ` + "`gorm:\"many2many:node_people\"`" + `
	Leaves    []*Node ` + "`gorm:\"many2many:node_leaves\"`" + `
	HTTPPeers []*Node ` + "`gorm:\"many2many:node_peers\"`" + `
}

// Legacy has a key with the tag of older versions of GORM.
type Legacy struct {
	Code string ` + "`gorm:\"primary_key\"`" + `
	Tags []Tag  ` + "`gorm:\"many2many:legacy_tags\"`" + `
}

// Shared is embedded in Doc.
type Shared struct {
	Tags []Tag ` + "`gorm:\"many2many:shared_tags\"`" + `
}

// Doc embeds a struct with a relation.
type Doc struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
	Shared
}

// HTTPRoute has a name with an initialism.
type HTTPRoute struct {
	ID   uint  ` + "`gorm:\"primarykey\"`" + `
	Tags []Tag ` + "`gorm:\"many2many:route_tags\"`" + `
}
`

// joinTableShapes writes the join tables that the analyzer added, each as
// "name(column, column)", and the relations of the models that are not
// belongs_to.
func joinTableShapes(m *model.Manifest) (joins, others []string) {
	for _, table := range m.Tables {
		if strings.Count(table.Model, ".") == 2 { // memory.Type.Field
			var cols []string
			for _, c := range table.Columns {
				cols = append(cols, c.Name)
			}
			joins = append(joins, table.Name+"("+strings.Join(cols, ", ")+")")
		}
		for _, r := range table.Relations {
			if r.Kind != model.RelBelongsTo {
				others = append(others, fmt.Sprintf("%s %s %s by %s (%s)", table.Name, r.Kind, r.Table, r.ForeignKey, r.Field))
			}
		}
	}
	return joins, others
}

// TestJoinTableNamesOfGORM: the join tables have the names and the columns
// that GORM v1.31.2 gives them (schema.Parse of these models, with its
// default naming).
func TestJoinTableNamesOfGORM(t *testing.T) {
	t.Parallel()
	m := modelTables(t, map[string]string{"named.go": namedJoinModels})
	joins, others := joinTableShapes(m)
	// account_roles is declared by the model AccountRole, so it is not here;
	// "leafe_id" is what GORM's singular rules give for Leaves.
	want := []string{
		"account_api_keys(account_id, api_key_id)",
		"account_people(account_id, person_id)",
		"account_statuses(account_id, status_id)",
		"account_tags(account_id, tag_id)",
		"legacy_tags(legacy_code, tag_id)",
		"node_children(node_id, child_id)",
		"node_leaves(node_id, leafe_id)",
		"node_movies(node_id, movie_id)",
		"node_peers(node_id, http_peer_id)",
		"node_people(node_id, person_id)",
		"node_statuses(node_id, status_id)",
		"person_people(person_id)",
		"route_tags(http_route_id, tag_id)",
		"shared_tags(doc_id, tag_id)",
	}
	if got := strings.Join(joins, "\n"); got != strings.Join(want, "\n") {
		t.Errorf("join tables:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	// The model that declares account_roles is the join table of both
	// fields, with one link to each side.
	if tables := tablesNamed(m, "account_roles"); len(tables) != 1 || tables[0].Model != "memory.AccountRole" {
		t.Errorf("account_roles: %+v", tables)
	} else if got, want := tableText(tables[0]), "account_id bigint pk -> accounts.id; role_id bigint pk -> roles.id; belongs_to accounts.id by account_id (Account); belongs_to roles.id by role_id (Role)"; got != want {
		t.Errorf("account_roles:\n got %s\nwant %s", got, want)
	}
	for _, name := range []string{"AccountRoles", "AccountRole", "ACCOUNT_TAGS", "AccountStatus"} {
		if tables := tablesNamed(m, name); len(tables) != 0 {
			t.Errorf("a table has the name of the tag as written: %s", name)
		}
	}
	// The key of Legacy is a key, and its column is the one of the join table.
	for _, table := range tablesNamed(m, "legacy_tags") {
		if got, want := tableText(table), "legacy_code text pk -> legacies.code; tag_id bigint pk -> tags.id; belongs_to legacies.code by legacy_code (Legacy); belongs_to tags.id by tag_id (Tag)"; got != want {
			t.Errorf("legacy_tags:\n got %s\nwant %s", got, want)
		}
	}
	// The relation of the embedded struct belongs to the model that embeds
	// it. The struct itself is not a table for GORM unless the application
	// uses it as one; its link is the one of v1.2.0.
	for _, table := range tablesNamed(m, "shared_tags") {
		if table.Model != "memory.Doc.Tags" || !strings.Contains(tableText(table), "doc_id bigint pk -> docs.id") {
			t.Errorf("shared_tags: model %q, %s", table.Model, tableText(table))
		}
	}
	if got, want := strings.Join(others, "; "), "shareds has_many tags by shared_id (Tags)"; got != want {
		t.Errorf("the relations that are not of a join table:\n got %s\nwant %s", got, want)
	}
}

// namingRelations are the links that v1.2.0 drew for namedJoinModels: one
// has_many for each many2many field.
const namingRelations = "accounts has_many roles by account_id (Roles); accounts has_many roles by account_id (More); " +
	"accounts has_many tags by account_id (Tags); accounts has_many statuses by account_id (Statuses); " +
	"accounts has_many api_keys by account_id (APIKeys); accounts has_many persons by account_id (People); " +
	"http_routes has_many tags by http_route_id (Tags); legacies has_many tags by legacy_id (Tags); " +
	"nodes has_many nodes by node_id (Children); nodes has_many nodes by node_id (Movies); nodes has_many nodes by node_id (Statuses); " +
	"nodes has_many nodes by node_id (People); nodes has_many nodes by node_id (Leaves); nodes has_many nodes by node_id (HTTPPeers); " +
	"persons has_many persons by person_id (People); shareds has_many tags by shared_id (Tags)"

// TestJoinTablesWithOwnNaming: an application that may set its own naming
// strategy, or its own plurals, gets no join table, because its name is not
// known, and keeps the links that v1.2.0 drew.
func TestJoinTablesWithOwnNaming(t *testing.T) {
	t.Parallel()
	const schemaStub = "// Package schema is a test stub.\npackage schema\n\n// Namer is a stub.\ntype Namer interface{ TableName(string) string }\n\n// NamingStrategy is a stub.\ntype NamingStrategy struct{ SingularTable bool }\n\n// TableName is a stub.\nfunc (NamingStrategy) TableName(s string) string { return s }\n\n// Tabler is a stub.\ntype Tabler interface{ TableName() string }\n"
	const inflectionStub = "// Package inflection is a test stub.\npackage inflection\n\n// AddUncountable is a stub.\nfunc AddUncountable(values ...string) {}\n"
	inflection := []string{"require github.com/jinzhu/inflection v1.0.0", "replace github.com/jinzhu/inflection => ./third_party/inflection"}
	for _, c := range []struct {
		name  string
		files map[string]string
		lines []string
		own   bool
	}{
		// main, where the connection is opened, is outside the layers.
		{"strategy in main", map[string]string{
			"cmd/api/main.go": "// Command api is the application.\npackage main\n\nimport \"gorm.io/gorm/schema\"\n\nvar naming = schema.NamingStrategy{SingularTable: true}\n\nfunc main() { _ = naming }\n",
		}, nil, true},
		{"strategy in an adapter", map[string]string{
			"internal/memory/naming.go": "package memory\n\nimport \"gorm.io/gorm/schema\"\n\n// Naming is the naming of the tables.\nvar Naming schema.Namer = schema.NamingStrategy{}\n",
		}, nil, true},
		{"field of the configuration", map[string]string{
			"third_party/gorm/config.go": "package gorm\n\n// Config is a stub.\ntype Config struct{ NamingStrategy any }\n",
			"internal/memory/config.go":  "package memory\n\nimport \"gorm.io/gorm\"\n\n// Config is the configuration.\nfunc Config(n any) *gorm.Config { return &gorm.Config{NamingStrategy: n} }\n",
		}, nil, true},
		{"plurals in main", map[string]string{
			"third_party/inflection/go.mod":        "module github.com/jinzhu/inflection\n\ngo 1.26.0\n",
			"third_party/inflection/inflection.go": inflectionStub,
			"cmd/api/main.go":                      "// Command api is the application.\npackage main\n\nimport \"github.com/jinzhu/inflection\"\n\nfunc main() { inflection.AddUncountable(\"tag\") }\n",
		}, inflection, true},
		// The field of the configuration, set with a value of another
		// package, in a package that the analyzer does not type-check.
		{"field set in main", map[string]string{
			"third_party/gorm/config.go": "package gorm\n\n// Config is a stub.\ntype Config struct{ NamingStrategy any }\n",
			"cmd/api/main.go":            "// Command api is the application.\npackage main\n\nimport \"gorm.io/gorm\"\n\nfunc main() { _ = gorm.Config{NamingStrategy: nil} }\n",
		}, nil, true},
		// GORM in main without that name does not change the names.
		{"gorm in main", map[string]string{
			"cmd/api/main.go": "// Command api is the application.\npackage main\n\nimport \"gorm.io/gorm\"\n\nfunc main() { _ = gorm.DB{} }\n",
		}, nil, false},
		// Another type of the package of the naming strategy, in a layer, does
		// not change the names.
		{"another type of the package", map[string]string{
			"internal/memory/tabler.go": "package memory\n\nimport \"gorm.io/gorm/schema\"\n\nvar _ schema.Tabler = nil\n",
		}, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f["internal/memory/named.go"] = namedJoinModels
			lines := tableGormStubs(f)
			f["third_party/gorm/schema/schema.go"] = schemaStub
			for name, src := range c.files {
				f[name] = src
			}
			res := run(t, f, append(lines, c.lines...)...)
			if res.Manifest == nil {
				t.Fatalf("no manifest: %v", res.Diagnostics)
			}
			for _, d := range res.Diagnostics {
				t.Errorf("unexpected diagnostic: %s", d)
			}
			joins, others := joinTableShapes(res.Manifest)
			if !c.own {
				if len(joins) != 14 || len(others) != 1 {
					t.Errorf("join tables %q, relations %q", joins, others)
				}
				return
			}
			if len(joins) != 0 {
				t.Errorf("join tables whose names are not known: %q", joins)
			}
			if got := strings.Join(others, "; "); got != namingRelations {
				t.Errorf("relations:\n got %s\nwant %s", got, namingRelations)
			}
			// The model that declares a join table has no links that the
			// analyzer is not sure of.
			for _, table := range tablesNamed(res.Manifest, "account_roles") {
				if len(table.Relations) != 0 {
					t.Errorf("account_roles: %s", tableText(table))
				}
			}
		})
	}
}

// uncertainJoinModels are many2many relations whose join table the analyzer
// leaves out, next to ones that it adds: a type whose name is not ASCII, two
// columns with one name, and a model that has the name of the join table
// without its columns. GORM names the table of Child "children", so Child
// declares the join table of Parent.Kids.
const uncertainJoinModels = `package memory

// Señal has a name that is not ASCII.
type Señal struct {
	ID   uint  ` + "`gorm:\"primarykey\"`" + `
	Tags []Tag ` + "`gorm:\"many2many:senal_tags\"`" + `
}

// Tag is a tag.
type Tag struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

// Host has keys whose names have digits and initialisms.
type Host struct {
	IPv4      string ` + "`gorm:\"primaryKey\"`" + `
	SHA256Sum string ` + "`gorm:\"primaryKey\"`" + `
	Tags      []Tag  ` + "`gorm:\"many2many:host_tags\"`" + `
	Twice     []Tag  ` + "`gorm:\"many2many:host_twice;joinForeignKey:Ref,Ref\"`" + `
	Labels    []Tag  ` + "`gorm:\"many2many:host_labels\"`" + `
}

// HostLabel has the name of the join table of Host.Labels. The analyzer
// gives to its columns other names than GORM does, so it does not link it.
type HostLabel struct {
	HostIPv4      string ` + "`gorm:\"primaryKey\"`" + `
	HostSHA256Sum string ` + "`gorm:\"primaryKey\"`" + `
	TagID         uint   ` + "`gorm:\"primaryKey\"`" + `
}

// Año is the other side of a relation, with a name that is not ASCII.
type Año struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

// Coded has a key and a field whose names are not ASCII.
type Coded struct {
	Código  string ` + "`gorm:\"primaryKey\"`" + `
	Tags    []Tag  ` + "`gorm:\"many2many:coded_tags\"`" + `
}

// Plain has plain keys, a field that is not ASCII, a relation to Año, and
// tags that are not plain names: one in lower case, which is the name of
// the table as it is, and one that is not.
type Plain struct {
	ID      uint  ` + "`gorm:\"primarykey\"`" + `
	Señales []Tag ` + "`gorm:\"many2many:plain_signals\"`" + `
	Años    []Año ` + "`gorm:\"many2many:plain_years\"`" + `
	Dotted  []Tag ` + "`gorm:\"many2many:app.plain_tags\"`" + `
	Dashed  []Tag ` + "`gorm:\"many2many:Plain-Tags\"`" + `
}

// Club has a join table with the name that GORM would give to the table
// of Membership, which has another table.
type Club struct {
	ID      uint  ` + "`gorm:\"primarykey\"`" + `
	Members []Kid ` + "`gorm:\"many2many:memberships\"`" + `
}

// Membership is not the join table of Club.Members.
type Membership struct {
	ClubID uint ` + "`gorm:\"primaryKey\"`" + `
	KidID  uint ` + "`gorm:\"primaryKey\"`" + `
}

// TableName is another table.
func (Membership) TableName() string { return "member_rows" }

// Parent has a join table that the model Child declares, and one that the
// model PetOwner declares with other columns.
type Parent struct {
	ID   uint  ` + "`gorm:\"primarykey\"`" + `
	Kids []Kid ` + "`gorm:\"many2many:children\"`" + `
	Pets []Pet ` + "`gorm:\"many2many:pet_owners\"`" + `
}

// Kid is a kid.
type Kid struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

// Child is the join table of Parent.Kids.
type Child struct {
	ParentID uint ` + "`gorm:\"primaryKey\"`" + `
	KidID    uint ` + "`gorm:\"primaryKey\"`" + `
}

// Pet is a pet.
type Pet struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

// PetOwner has the name of the join table of Parent.Pets, and not its columns.
type PetOwner struct {
	ParentID uint ` + "`gorm:\"primaryKey\"`" + `
	Animal   uint ` + "`gorm:\"primaryKey\"`" + `
}
`

// TestJoinTablesLeftOut: a join table whose name or columns the analyzer is
// not sure of is not added, and its field keeps the link of v1.2.0. The
// names of host_tags are those that GORM v1.31.2 gives; with the two columns
// of host_twice, GORM cannot build the join table at all.
// TestJoinTablesNotOfGORM: a field that GORM does not read has no join
// table, and neither has a model with primaryKey:false, whose key the
// analyzer reads as v1.2.0 did and GORM does not. The link of v1.2.0 stays.
func TestJoinTablesNotOfGORM(t *testing.T) {
	t.Parallel()
	m := modelTables(t, map[string]string{"notgorm.go": `package memory

// Tag is a tag.
type Tag struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

// Note has a field that GORM does not read, and one that it only leaves
// out of the migrations.
type Note struct {
	ID      uint  ` + "`gorm:\"primarykey\"`" + `
	Skipped []Tag ` + "`gorm:\"-;many2many:note_skipped\"`" + `
	Hidden  []Tag ` + "`gorm:\"-:all;many2many:note_hidden\"`" + `
	Manual  []Tag ` + "`gorm:\"-:migration;many2many:note_manual\"`" + `
}

// Coded has a field that is not a part of its key for GORM.
type Coded struct {
	Code string ` + "`gorm:\"primaryKey\"`" + `
	ID   uint   ` + "`gorm:\"primaryKey:false\"`" + `
	Tags []Tag  ` + "`gorm:\"many2many:coded_tags\"`" + `
}
`})
	joins, others := joinTableShapes(m)
	if got, want := strings.Join(joins, "; "), "note_manual(note_id, tag_id)"; got != want {
		t.Errorf("join tables:\n got %s\nwant %s", got, want)
	}
	if got, want := strings.Join(others, "; "), "codeds has_many tags by coded_id (Tags); notes has_many tags by note_id (Skipped); notes has_many tags by note_id (Hidden)"; got != want {
		t.Errorf("the relations that are not of a join table:\n got %s\nwant %s", got, want)
	}
}

func TestJoinTablesLeftOut(t *testing.T) {
	t.Parallel()
	m := modelTables(t, map[string]string{"uncertain.go": uncertainJoinModels})
	joins, others := joinTableShapes(m)
	if got, want := strings.Join(joins, "; "), "app.plain_tags(plain_id, tag_id); host_tags(host_ipv4, host_sha256_sum, tag_id); memberships(club_id, kid_id); plain_signals(plain_id, tag_id)"; got != want {
		t.Errorf("join tables:\n got %s\nwant %s", got, want)
	}
	if got, want := strings.Join(others, "; "), "codeds has_many tags by coded_id (Tags); hosts has_many tags by host_id (Twice); hosts has_many tags by host_id (Labels); "+
		"parents has_many pets by parent_id (Pets); plains has_many años by plain_id (Años); plains has_many tags by plain_id (Dashed); señals has_many tags by señal_id (Tags)"; got != want {
		t.Errorf("the relations that are not of a join table:\n got %s\nwant %s", got, want)
	}
	// The model Child is the join table of Parent.Kids, by the name that
	// GORM gives to its table: it is linked to both sides.
	for _, table := range m.Tables {
		switch table.Model {
		case "memory.Child":
			if got, want := tableText(table), "parent_id bigint pk -> parents.id; kid_id bigint pk -> kids.id; belongs_to parents.id by parent_id (Parent); belongs_to kids.id by kid_id (Kid)"; got != want {
				t.Errorf("the model that declares children:\n got %s\nwant %s", got, want)
			}
		case "memory.Membership":
			if got, want := tableText(table), "club_id bigint pk; kid_id bigint pk"; table.Name != "member_rows" || got != want {
				t.Errorf("the model with another table: %s: %s", table.Name, got)
			}
		case "memory.HostLabel":
			if len(table.Relations) != 0 {
				t.Errorf("the model whose columns have other names: %s", tableText(table))
			}
		case "memory.PetOwner":
			if got, want := tableText(table), "parent_id bigint pk; animal bigint pk"; got != want {
				t.Errorf("the model that lacks a column of pet_owners:\n got %s\nwant %s", got, want)
			}
		}
	}
	for _, name := range []string{"children", "senal_tags", "host_twice", "coded_tags", "plain_years", "Plain-Tags", "plain_tags"} {
		if tables := tablesNamed(m, name); len(tables) != 0 {
			t.Errorf("%s: %s", name, tableText(tables[0]))
		}
	}
}
