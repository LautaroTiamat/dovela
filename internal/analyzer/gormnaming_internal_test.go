package analyzer

import (
	"os"
	"path/filepath"
	"testing"
)

// TestGormNames: the names are those that gorm.io/gorm v1.31.2 gives with
// its default naming strategy and github.com/jinzhu/inflection v1.0.0. The
// values of this table were printed by those libraries.
func TestGormNames(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ in, plural, singular, column, join string }{
		{"People", "Peoples", "Person", "people", "peoples"},
		{"Children", "Childrens", "Child", "children", "childrens"},
		{"Statuses", "Statuses", "Status", "statuses", "statuses"},
		{"Movies", "Movies", "Movie", "movies", "movies"},
		{"Leaves", "Leaves", "Leafe", "leaves", "leaves"},
		{"AccountRoles", "AccountRoles", "AccountRole", "account_roles", "account_roles"},
		{"ACCOUNT_TAGS", "ACCOUNT_TAGS", "ACCOUNT_TAG", "account_tags", "account_tags"},
		{"Account_Tags", "Account_Tags", "Account_Tag", "account_tags", "account_tags"},
		{"UserIDs", "UserIDs", "UserID", "user_ids", "user_ids"},
		{"APIKeys", "APIKeys", "APIKey", "api_keys", "api_keys"},
		{"OAuth2Token", "OAuth2Tokens", "OAuth2Token", "o_auth2_token", "o_auth2_tokens"},
		{"SHA256Sum", "SHA256Sums", "SHA256Sum", "sha256_sum", "sha256_sums"},
		{"IPv4", "IPv4", "IPv4", "ipv4", "ipv4"},
		{"User2FA", "User2FAS", "User2FA", "user2_fa", "user2_fas"},
		{"Abc_Def", "Abc_Defs", "Abc_Def", "abc_def", "abc_defs"},
		{"abc__def", "abc__defs", "abc__def", "abc__def", "abc__def"},
		{"HTTPPeerID", "HTTPPeerIDS", "HTTPPeerID", "http_peer_id", "http_peer_ids"},
		{"Person", "People", "Person", "person", "people"},
		{"Status", "Statuses", "Status", "status", "statuses"},
		{"UserRole", "UserRoles", "UserRole", "user_role", "user_roles"},
		{"person", "people", "person", "person", "person"},
		{"category", "categories", "category", "category", "category"},
		{"box", "boxes", "box", "box", "box"},
		{"quiz", "quizzes", "quiz", "quiz", "quiz"},
		{"ox", "oxen", "ox", "ox", "ox"},
		{"mouse", "mice", "mouse", "mouse", "mouse"},
		{"hero", "heros", "hero", "hero", "hero"},
		{"human", "humen", "human", "human", "human"},
		{"virus", "viri", "virus", "virus", "virus"},
		{"wife", "wives", "wife", "wife", "wife"},
		{"sheep", "sheep", "sheep", "sheep", "sheep"},
		{"leaf", "leafs", "leaf", "leaf", "leaf"},
		{"datum", "data", "datum", "datum", "datum"},
	} {
		if got := gormPlural(c.in); got != c.plural {
			t.Errorf("gormPlural(%q) = %q, want %q", c.in, got, c.plural)
		}
		if got := gormSingular(c.in); got != c.singular {
			t.Errorf("gormSingular(%q) = %q, want %q", c.in, got, c.singular)
		}
		if got := gormDBName(c.in); got != c.column {
			t.Errorf("gormDBName(%q) = %q, want %q", c.in, got, c.column)
		}
		if got, ok := gormJoinTableName(c.in); got != c.join || !ok {
			t.Errorf("gormJoinTableName(%q) = %q, %v, want %q", c.in, got, ok, c.join)
		}
	}
	// A tag in lower case is the name, whatever its characters.
	for _, in := range []string{"user-roles", "app.user_roles", "rôles", "1st", "user roles", "_roles"} {
		if got, ok := gormJoinTableName(in); !ok || got != in {
			t.Errorf("gormJoinTableName(%q) = %q, %v, want the tag", in, got, ok)
		}
	}
	// A name that GORM's rules read byte by byte in a way the analyzer does
	// not repeat is not a known name.
	for _, in := range []string{"", "User-Roles", "App.UserRoles", "Rôles", "1St", "User Roles", "_Roles"} {
		if got, ok := gormJoinTableName(in); ok || got != "" {
			t.Errorf("gormJoinTableName(%q) = %q, %v, want no name", in, got, ok)
		}
	}
}

// TestNamingNotKnown: the naming counts as the application's own when the
// analyzer cannot look: the imports of the module could not be listed, or
// the files of a package outside the layers cannot be read.
func TestNamingNotKnown(t *testing.T) {
	t.Parallel()
	failed := &analysis{modImports: map[string][]string{}}
	for range 2 { // the second answer is the one that was kept
		if !failed.customNaming() {
			t.Error("no list of imports: the naming is taken as the default one")
		}
	}
	root := t.TempDir()
	for name, src := range map[string]string{
		"cmd/api/main.go":      "package main\n\nfunc main() {}\n",
		"cmd/api/notes.txt":    "NamingStrategy",
		"cmd/job/main.go":      "package main\n\nfunc main() {}\n",
		"cmd/job/main_test.go": "package main\n\n// NamingStrategy\n",
		"cmd/api/sub/x.go":     "package sub\n\n// NamingStrategy\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a := &analysis{root: root, module: "example.com/app"}
	for path, want := range map[string]bool{
		"example.com/app/cmd/api":     false, // only a file that is not Go, and a directory below
		"example.com/app/cmd/job":     true,  // a test file counts
		"example.com/app/cmd/api/sub": true,
		"example.com/app/cmd/missing": true, // not read: not known
	} {
		if got := a.namesNaming(path); got != want {
			t.Errorf("namesNaming(%q) = %v, want %v", path, got, want)
		}
	}
}
