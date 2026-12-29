package analyzer_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/testmod"
)

const (
	bearerRoute = "//dovela:security bearer\n"
	// readCaller is a handler body that reads the caller.
	readCaller = "if p, ok := dovela.PrincipalFrom(ctx); !ok || p.Subject == \"\" {\n\t\treturn nil\n\t}\n\treturn nil"
)

// TestObjectAccessInputs: an endpoint without path parameters addresses a
// resource when a query parameter or a top-level field of its body is named
// like an identifier (DOV700). The message names those inputs.
func TestObjectAccessInputs(t *testing.T) {
	t.Parallel()
	w := map[string]int{"DOV700": 1}
	query := func(name string) string { return "Value int64 `query:\"" + name + "\"`" }
	body := func(typ string) string { return "Body " + typ + " `body:\"\"`" }
	cases := []handlerCase{
		// Reported: identifiers in the query.
		{name: "query customer_id", route: "GET", directives: bearerRoute, fields: query("customer_id"), want: w},
		{name: "query id", route: "GET", directives: bearerRoute, fields: query("id"), want: w},
		{name: "query ids", route: "GET", directives: bearerRoute, fields: "Value []int64 `query:\"ids\"`", want: w},
		{name: "query in camel case", route: "GET", directives: bearerRoute, fields: query("customerId"), want: w},
		{name: "query uuid", route: "GET", directives: bearerRoute, fields: "Value string `query:\"order_uuid\"`", want: w},
		{name: "query with a dash", route: "GET", directives: bearerRoute, fields: query("account-id"), want: w},
		{name: "either scheme", route: "GET", directives: "//dovela:security apikey bearer\n", fields: query("customer_id"), want: w},
		{name: "POST with a query identifier", route: "POST", directives: bearerRoute, fields: query("customer_id"), want: w},
		// Reported: identifiers at the top of the body.
		{name: "body account_id", route: "POST", directives: bearerRoute, fields: body("Transfer"), want: w},
		{name: "body ids", route: "POST", directives: bearerRoute, fields: body("Batch"), want: w},
		{name: "body id", route: "PUT", directives: bearerRoute, fields: body("Note"), want: w},
		{name: "body field by its Go name", route: "POST", directives: bearerRoute, fields: body("Untagged"), want: w},
		{name: "body field of an embedded struct", route: "POST", directives: bearerRoute, fields: body("Embeds"), want: w},
		{name: "pointer to a body", route: "PATCH", directives: bearerRoute, fields: body("*Transfer"), want: w},
		{name: "query and body", route: "POST", directives: bearerRoute, fields: query("customer_id") + "\n" + body("Transfer"), want: w},
		{name: "path and query", route: "GET", suffix: "/{id}", directives: bearerRoute, fields: "ID int64 `path:\"id\"`\n" + query("customer_id"), want: w},

		// Not reported: values that page or trace, and names that only
		// contain the letters.
		{name: "query after_id", route: "GET", directives: bearerRoute, fields: query("after_id")},
		{name: "query before_id", route: "GET", directives: bearerRoute, fields: query("before_id")},
		{name: "query since_id and max_id", route: "GET", directives: bearerRoute, fields: query("since_id") + "\nMax int64 `query:\"max_id\"`"},
		{name: "query cursor_id and page_id", route: "GET", directives: bearerRoute, fields: query("cursor_id") + "\nPage int64 `query:\"page_id\"`"},
		{name: "query last_id and first_id", route: "GET", directives: bearerRoute, fields: query("last_id") + "\nFirst int64 `query:\"first_id\"`"},
		{name: "query request_id and trace_id", route: "GET", directives: bearerRoute, fields: "Value string `query:\"request_id\"`\nTrace string `query:\"trace_id\"`"},
		{name: "query q", route: "GET", directives: bearerRoute, fields: "Value string `query:\"q\"`"},
		{name: "query limit", route: "GET", directives: bearerRoute, fields: query("limit")},
		{name: "query valid", route: "GET", directives: bearerRoute, fields: "Value bool `query:\"valid\"`"},
		{name: "query paid", route: "GET", directives: bearerRoute, fields: "Value string `query:\"paid\"`"},
		{name: "query android", route: "GET", directives: bearerRoute, fields: "Value string `query:\"android\"`"},
		{name: "query identity", route: "GET", directives: bearerRoute, fields: "Value string `query:\"identity\"`"},
		{name: "query flag named like an identifier", route: "GET", directives: bearerRoute, fields: "Value bool `query:\"with_id\"`"},
		// Not reported: other inputs and other bodies.
		{name: "header", route: "GET", directives: bearerRoute, fields: "Value string `header:\"X-Customer-Id\"`"},
		{name: "cookie", route: "GET", directives: bearerRoute, fields: "Value string `cookie:\"customer_id\"`"},
		{name: "nested body field", route: "POST", directives: bearerRoute, fields: body("Nested")},
		{name: "body without identifiers", route: "POST", directives: bearerRoute, fields: body("Draft")},
		{name: "body field left out of JSON", route: "POST", directives: bearerRoute, fields: body("Hidden")},
		{name: "body that is a list", route: "POST", directives: bearerRoute, fields: body("[]int64")},
		{name: "body that is a map", route: "POST", directives: bearerRoute, fields: body("map[string]int64")},
		{name: "upload", route: "POST", directives: bearerRoute + "//dovela:accepts text/csv\n", fields: "File dovela.Upload `body:\"\"`"},
		{name: "no input", route: "GET", directives: bearerRoute},
		// Not reported: the caller is read, or every caller may.
		{name: "the caller is read", route: "GET", directives: bearerRoute, fields: query("customer_id"), body: readCaller},
		{name: "the caller is read, body", route: "POST", directives: bearerRoute, fields: body("Transfer"), body: readCaller},
		{name: "shared", route: "GET", directives: bearerRoute + "//dovela:shared every caller sees every customer\n", fields: query("customer_id")},
		{name: "shared, body", route: "POST", directives: bearerRoute + "//dovela:shared a public ledger\n", fields: body("Transfer")},
		// Not reported: an API key names a trusted service.
		{name: "API key only", route: "GET", fields: query("customer_id")},
		{name: "API key only, body", route: "POST", directives: "//dovela:security apikey\n", fields: body("Transfer")},
		{name: "public", route: "GET", directives: "//dovela:security none\n", fields: query("customer_id")},
	}
	const decls = `
// Draft is a note that is not stored yet.
type Draft struct {
	// Text is the text.
	Text string ` + "`json:\"text\"`" + `
	// Paid says whether it is paid.
	Paid bool ` + "`json:\"paid\"`" + `
}

// Transfer moves money.
type Transfer struct {
	// AccountID is the source account.
	AccountID int64 ` + "`json:\"account_id\"`" + `
	// Amount is the amount.
	Amount int64 ` + "`json:\"amount\"`" + `
}

// Batch names several notes.
type Batch struct {
	// IDs are the notes.
	IDs []int64 ` + "`json:\"ids\"`" + `
}

// Untagged has no JSON names.
type Untagged struct {
	// OwnerID is the owner.
	OwnerID string
}

// Owned is embedded.
type Owned struct {
	// OwnerID is the owner.
	OwnerID string ` + "`json:\"owner_id\"`" + `
}

// Embeds embeds Owned.
type Embeds struct {
	Owned
	// Text is a text.
	Text string ` + "`json:\"text\"`" + `
}

// Nested holds a transfer.
type Nested struct {
	// Transfer is the transfer.
	Transfer Transfer ` + "`json:\"transfer\"`" + `
}

// Hidden keeps its identifier out of JSON.
type Hidden struct {
	// AccountID is not read from the body.
	AccountID int64 ` + "`json:\"-\"`" + `
	// Text is a text.
	Text string ` + "`json:\"text\"`" + `
}
`
	res := runHandlers(t, testmod.Base(), []string{"DOV700"}, cases, decls)
	messages := map[string]string{}
	for _, d := range diagnosticsOf(res, "DOV700") {
		messages[d.Message] = d.Hint
	}
	hint := "load the resource by its ID and the caller (dovela.PrincipalFrom) and answer 404 when it is not theirs; mark the handler //dovela:shared if every caller may access every resource"
	for name, part := range map[string]string{
		"query customer_id":                " addresses a resource by the query parameter customer_id but never checks who the caller is",
		"query ids":                        " by the query parameter ids but",
		"query in camel case":              " by the query parameter customerId but",
		"body account_id":                  " addresses a resource by the body field account_id but never checks who the caller is",
		"body ids":                         " by the body field ids but",
		"body field by its Go name":        " by the body field OwnerID but",
		"body field of an embedded struct": " by the body field owner_id but",
		"query and body":                   " by the query parameter customer_id, the body field account_id but",
		// With a path parameter, the message is the one of v1.2.0.
		"path and query": "/{id} addresses a resource by {id} but never checks who the caller is",
	} {
		found := false
		for m, h := range messages {
			if strings.Contains(m, part) {
				found = true
				if h != hint {
					t.Errorf("%s: hint %q", name, h)
				}
			}
		}
		if !found {
			t.Errorf("%s: no DOV700 message with %q", name, part)
		}
	}
}

// TestObjectAccessThrownAway: a check whose results are all thrown away
// decides nothing, so it does not count as reading the caller (DOV700). A
// result that is kept, a function without results and a read in the function
// itself still count.
func TestObjectAccessThrownAway(t *testing.T) {
	t.Parallel()
	const helpers = `
func (s *Service) owns(ctx context.Context, id int64) error {
	if p, ok := dovela.PrincipalFrom(ctx); !ok || p.Subject == "" {
		return domain.ErrNoteNotFound
	}
	return nil
}

func (s *Service) current(ctx context.Context) (string, error) {
	p, _ := dovela.PrincipalFrom(ctx)
	return p.Subject, nil
}

func (s *Service) mustOwn(ctx context.Context, id int64) {
	if _, ok := dovela.PrincipalFrom(ctx); !ok {
		panic("no caller")
	}
}

func record(subject string) error { return nil }

func each(check func(context.Context, int64) error) error { return nil }
`
	for name, c := range map[string]struct {
		body string
		want int
	}{
		// Thrown away.
		"assigned to blank":     {"_ = s.owns(ctx, id)", 1},
		"bare call":             {"s.owns(ctx, id)", 1},
		"go statement":          {"go s.owns(ctx, id)", 1},
		"defer statement":       {"defer s.owns(ctx, id)", 1},
		"every result to blank": {"_, _ = s.current(ctx)", 1},
		"in parentheses":        {"_ = (s.owns(ctx, id))", 1},
		"in a closure":          {"func() { _ = s.owns(ctx, id) }()", 1},
		"twice":                 {"_ = s.owns(ctx, id)\n\ts.owns(ctx, id)", 1},
		"no check at all":       {"_ = id", 1},
		// Not thrown away.
		"checked":                   {"if err := s.owns(ctx, id); err != nil {\n\t\treturn nil, err\n\t}", 0},
		"assigned and checked":      {"err := s.owns(ctx, id)\n\tif err != nil {\n\t\treturn nil, err\n\t}", 0},
		"one result kept":           {"u, _ := s.current(ctx)\n\t_ = u", 0},
		"function without results":  {"s.mustOwn(ctx, id)", 0},
		"read in the function":      {"_ = s.owns(ctx, id)\n\t_, _ = dovela.PrincipalFrom(ctx)", 0},
		"thrown away and checked":   {"_ = s.owns(ctx, id)\n\tif err := s.owns(ctx, id); err != nil {\n\t\treturn nil, err\n\t}", 0},
		"argument of a thrown call": {"_ = record(func() string { u, _ := s.current(ctx); return u }())", 0},
		"passed on to be called":    {"if err := each(s.owns); err != nil {\n\t\treturn nil, err\n\t}", 0},
		"returned":                  {"if id < 0 {\n\t\treturn nil, s.owns(ctx, id)\n\t}", 0},
		"deferred function literal": {"defer func() { s.mustOwn(ctx, id) }()", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f.Replace(t, rest, "//dovela:route GET", "//dovela:security bearer\n//dovela:route GET")
			f.Replace(t, app, "\t\"example.com/notes/internal/ports\"\n", "\t\"example.com/notes/internal/ports\"\n\t\"github.com/LautaroTiamat/dovela\"\n")
			f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\t"+c.body+"\n\treturn s.store.Find(ctx, id)")
			f[app] += helpers
			res := run(t, f)
			got := diagnosticsOf(res, "DOV700")
			if len(got) != c.want {
				t.Fatalf("%d DOV700 diagnostics, want %d: %v", len(got), c.want, res.Diagnostics)
			}
			for _, d := range got {
				line := strings.Count(f[rest][:strings.Index(f[rest], "func (h *NoteHandler) GetNote(")], "\n") + 1
				if d.Pos.Filename != rest || d.Pos.Line != line || d.Pos.Column != len("func (h *NoteHandler) ")+1 {
					t.Errorf("DOV700 at %s:%d:%d, want the name of the handler at line %d", d.Pos.Filename, d.Pos.Line, d.Pos.Column, line)
				}
				if d.Message != "GET /notes/{id} addresses a resource by {id} but never checks who the caller is" {
					t.Errorf("message %q", d.Message)
				}
			}
			for _, d := range res.Diagnostics {
				if d.Rule != "DOV700" {
					t.Errorf("unexpected diagnostic: %s", d)
				}
			}
		})
	}
}

// TestObjectAccessBodyFields: the fields of a body that DOV700 reads are
// those that encoding/json reads at its top, and an identifier that another
// system gave (tax_id, external_id) is data of the resource, not the address
// of one. In the query the same name looks a resource up, and is reported.
func TestObjectAccessBodyFields(t *testing.T) {
	t.Parallel()
	w := map[string]int{"DOV700": 1}
	body := func(typ string) string { return "Body " + typ + " `body:\"\"`" }
	cases := []handlerCase{
		// Not reported: identifiers of another system.
		{name: "tax_id and external_id", route: "POST", directives: bearerRoute, fields: body("Customer")},
		{name: "other names of another system", route: "POST", directives: bearerRoute, fields: body("Registration")},
		{name: "another system by the Go name", route: "POST", directives: bearerRoute, fields: body("Imported")},
		// Not reported: fields that encoding/json does not read.
		{name: "embedded field hidden by a flag", route: "POST", directives: bearerRoute, fields: body("Shadows")},
		{name: "two embedded fields with one name", route: "POST", directives: bearerRoute, fields: body("Twice")},
		{name: "embedded twice", route: "POST", directives: bearerRoute, fields: body("Diamond")},
		// Reported.
		{name: "query external_id", route: "GET", directives: bearerRoute, fields: "Value string `query:\"external_id\"`", want: w},
		{name: "tax_id next to account_id", route: "POST", directives: bearerRoute, fields: body("Invoice"), want: w},
		{name: "embedded field that hides a deeper one", route: "POST", directives: bearerRoute, fields: body("Outer"), want: w},
		{name: "two embedded fields, one with a JSON name", route: "POST", directives: bearerRoute, fields: body("Tagged"), want: w},
		{name: "recursive body", route: "POST", directives: bearerRoute, fields: body("Node"), want: w},
	}
	tag := func(name string) string { return " `json:\"" + name + "\"`" }
	decls := `
// Customer is a new customer.
type Customer struct {
	// Name is the name.
	Name string` + tag("name") + `
	// TaxID is the number that the tax office gave.
	TaxID string` + tag("tax_id") + `
	// ExternalID is the identifier in the system of the caller.
	ExternalID string` + tag("external_id") + `
}

// Registration is a new company.
type Registration struct {
	// VATID is the VAT number.
	VATID string` + tag("vat_id") + `
	// NationalID is the number of an identity card.
	NationalID string` + tag("nationalId") + `
	// FiscalID is the fiscal number.
	FiscalID string` + tag("fiscal-id") + `
	// PassportID is the number of a passport.
	PassportID string` + tag("passport_id") + `
	// LegacyIDs are the identifiers in the old system.
	LegacyIDs []string` + tag("legacy_ids") + `
	// IdempotencyID tells a retry from a new request.
	IdempotencyID string` + tag("idempotency_id") + `
}

// Imported comes from another system.
type Imported struct {
	// ExternalID is the identifier there.
	ExternalID string` + tag("ref") + `
	// TaxUUID is the number of the tax office.
	TaxUUID string
}

// Invoice is a new invoice.
type Invoice struct {
	// TaxID is the number that the tax office gave.
	TaxID string` + tag("tax_id") + `
	// AccountID is the account that pays.
	AccountID int64` + tag("account_id") + `
}

// Keyed has an identifier.
type Keyed struct {
	// ID is the identifier.
	ID string` + tag("id") + `
}

// Shadows hides the identifier of Keyed with a flag.
type Shadows struct {
	Keyed
	// ID says whether to return an identifier.
	ID bool` + tag("id") + `
}

// Owner names an owner.
type Owner struct {
	// OwnerID is the owner.
	OwnerID string` + tag("owner_id") + `
}

// Holder names an owner too.
type Holder struct {
	// HolderID is the owner.
	HolderID string` + tag("owner_id") + `
}

// Twice gets owner_id from two structs: encoding/json reads neither.
type Twice struct {
	Owner
	Holder
}

// Left embeds Owner.
type Left struct{ Owner }

// Right embeds Owner.
type Right struct{ Owner }

// Diamond gets Owner on two ways: encoding/json reads neither.
type Diamond struct {
	Left
	Right
}

// Deep has a flag named like an identifier.
type Deep struct {
	// OwnerID says whether the owner is returned.
	OwnerID bool` + tag("owner_id") + `
}

// Middle hides the flag of Deep with an identifier.
type Middle struct {
	Deep
	// OwnerID is the owner.
	OwnerID string` + tag("owner_id") + `
}

// Outer embeds Middle.
type Outer struct{ Middle }

// Plain names an owner without a JSON name.
type Plain struct {
	// OwnerID is the owner.
	OwnerID string
}

// Named gives another field the same name.
type Named struct {
	// Subject is the owner.
	Subject string` + tag("OwnerID") + `
}

// Tagged gets OwnerID from two structs: the one with the JSON name wins.
type Tagged struct {
	Plain
	Named
}

// Node embeds a pointer to itself.
type Node struct {
	*Node
	// ParentID is the parent.
	ParentID int64` + tag("parent_id") + `
}
`
	res := runHandlers(t, testmod.Base(), []string{"DOV700"}, cases, decls)
	var messages []string
	for _, d := range diagnosticsOf(res, "DOV700") {
		messages = append(messages, d.Message)
	}
	for name, part := range map[string]string{
		"query external_id":                         " by the query parameter external_id but",
		"tax_id next to account_id":                 " by the body field account_id but",
		"embedded field that hides a deeper one":    " by the body field owner_id but",
		"two embedded fields, one with a JSON name": " by the body field OwnerID but",
		"recursive body":                            " by the body field parent_id but",
	} {
		if !slices.ContainsFunc(messages, func(m string) bool { return strings.Contains(m, part) }) {
			t.Errorf("%s: no DOV700 message with %q in %q", name, part, messages)
		}
	}
}

// TestObjectAccessWorkKept: a call whose results are dropped still counts as
// a read of the caller when its work is kept elsewhere: a method that
// returns its receiver (a builder), or a function that fills a value whose
// address it gets. v1.2.0 accepted both.
func TestObjectAccessWorkKept(t *testing.T) {
	t.Parallel()
	const helpers = `
type scope struct{ subject string }

func (q *scope) mine(ctx context.Context) *scope {
	p, _ := dovela.PrincipalFrom(ctx)
	q.subject = p.Subject
	return q
}

func (q scope) with(ctx context.Context) (scope, error) {
	p, _ := dovela.PrincipalFrom(ctx)
	q.subject = p.Subject
	return q, nil
}

func load(ctx context.Context, sub *string) error {
	p, _ := dovela.PrincipalFrom(ctx)
	*sub = p.Subject
	return nil
}

func (s *Service) owns(ctx context.Context, id int64, strict bool) error {
	if p, ok := dovela.PrincipalFrom(ctx); !ok || p.Subject == "" {
		return domain.ErrNoteNotFound
	}
	return nil
}
`
	for name, c := range map[string]struct {
		body string
		want int
	}{
		"builder that returns its receiver":     {"q := &scope{}\n\tq.mine(ctx)\n\t_ = q", 0},
		"builder by value":                      {"q := scope{}\n\t_, _ = q.with(ctx)", 0},
		"function that fills a value":           {"var sub string\n\t_ = load(ctx, &sub)\n\t_ = sub", 0},
		"function that fills a value, bare":     {"var sub string\n\tload(ctx, &sub)", 0},
		"check with another result, thrown":     {"_ = s.owns(ctx, id, true)", 1},
		"check with a value argument, deferred": {"strict := true\n\tdefer s.owns(ctx, id, strict)", 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f.Replace(t, rest, "//dovela:route GET", "//dovela:security bearer\n//dovela:route GET")
			f.Replace(t, app, "\t\"example.com/notes/internal/ports\"\n", "\t\"example.com/notes/internal/ports\"\n\t\"github.com/LautaroTiamat/dovela\"\n")
			f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\t"+c.body+"\n\treturn s.store.Find(ctx, id)")
			f[app] += helpers
			res := run(t, f)
			if got := diagnosticsOf(res, "DOV700"); len(got) != c.want || len(res.Diagnostics) != c.want {
				t.Fatalf("%d DOV700 diagnostics, want %d: %v", len(got), c.want, res.Diagnostics)
			}
		})
	}
}
