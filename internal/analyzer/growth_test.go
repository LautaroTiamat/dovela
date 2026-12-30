package analyzer_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// largeInputLimit is how long the analysis of one of the large applications
// below may take. Each takes a few seconds on a busy machine; a check whose
// work grows with the square of its input, or faster, takes hours.
const largeInputLimit = 3 * time.Minute

// runWithin analyzes f like run, and fails the test when the analysis takes
// longer than largeInputLimit.
func runWithin(t *testing.T, f testmod.Files, gomodExtra ...string) *analyzer.Result {
	t.Helper()
	dir := testmod.Write(t, f, gomodExtra...)
	type result struct {
		res *analyzer.Result
		err error
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		res, err := analyzer.Run(analyzer.Options{Dir: dir, Version: "test"})
		done <- result{res, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatal(r.err)
		}
		t.Logf("analyzed in %s", time.Since(start).Round(time.Millisecond))
		return r.res
	case <-time.After(largeInputLimit):
		t.Fatalf("the analysis did not end in %s", largeInputLimit)
	}
	return nil
}

// TestLargeFunctions: the checks that follow values inside a function read
// it a fixed number of times, whatever its shape. A text built by
// msg = msg + "..." in thousands of statements, and four variables that each
// get the next one in hundreds of statements, are analyzed in seconds, with
// the same answers as a small function (DOV706).
func TestLargeFunctions(t *testing.T) {
	t.Parallel()
	f, extra := errorTextApp(t)
	var b strings.Builder
	// A message of constants: nothing to report.
	b.WriteString("\nfunc describeFields(in map[string]string) *fault.Error {\n\tmsg := \"\"\n")
	for i := 0; i < 3000; i++ {
		fmt.Fprintf(&b, "\tif in[\"f%d\"] == \"\" {\n\t\tmsg = msg + \"f%d is empty; \"\n\t}\n", i, i)
	}
	b.WriteString("\treturn domain.ErrNoteNotFound.WithDetail(msg)\n}\n")
	// The same with the text of an error in the middle.
	b.WriteString("\nfunc describeCause(in map[string]string, err error) *fault.Error {\n\tmsg := \"\"\n")
	for i := 0; i < 3000; i++ {
		if i == 1500 {
			b.WriteString("\tmsg = msg + err.Error()\n")
		}
		fmt.Fprintf(&b, "\tif in[\"f%d\"] == \"\" {\n\t\tmsg = msg + \"f%d is empty; \"\n\t}\n", i, i)
	}
	b.WriteString("\treturn domain.ErrNoteNotFound.WithDetail(msg)\n}\n")
	// Four variables, each built from the next one many times: the text of
	// the error reaches the first through the other three.
	b.WriteString("\nfunc describeChain(err error) *fault.Error {\n\tp, q, r, s := \"\", \"\", \"\", \"\"\n")
	for i := 0; i < 400; i++ {
		b.WriteString("\ts = s + \"s\" + r\n\tr = r + \"r\" + q\n\tq = q + \"q\" + p\n\tp = p + \"p\" + s\n")
	}
	b.WriteString("\tp = p + err.Error()\n\treturn domain.ErrNoteNotFound.WithDetail(s)\n}\n")
	// Many places that send the same long text.
	b.WriteString("\nfunc describeEach(in map[string]string, err error) []*fault.Error {\n\tvar out []*fault.Error\n\tmsg := err.Error()\n")
	for i := 0; i < 1500; i++ {
		fmt.Fprintf(&b, "\tmsg = msg + in[\"f%d\"]\n\tout = append(out, domain.ErrNoteNotFound.WithDetail(msg)) //dovela:public a test\n", i)
	}
	b.WriteString("\treturn out\n}\n")
	f[memory] += b.String()
	res := runWithin(t, f, extra...)
	lines := strings.Split(f[memory], "\n")
	var got []string
	for _, d := range diagnosticsOf(res, "DOV706") {
		// The function of the application marked //dovela:public aside.
		for i := d.Pos.Line - 1; i >= 0; i-- {
			if strings.HasPrefix(lines[i], "func ") {
				got = append(got, strings.SplitN(strings.TrimPrefix(lines[i], "func "), "(", 2)[0])
				break
			}
		}
	}
	if want := "describeCause describeChain"; strings.Join(got, " ") != want {
		t.Errorf("DOV706 in %q, want one in each of %q", got, want)
	}
	for _, d := range res.Diagnostics {
		if d.Severity == analyzer.Error {
			t.Errorf("unexpected error: %s", d)
		}
	}
}

// TestLargeModules: the checks that follow values from one function to
// another do it once for the module. A pool passed down a long chain of
// helpers is reported where the chain starts (DOV502), and a body whose
// struct embeds two structs at each of ten levels, which is the same struct
// on a thousand ways, is read level by level, each struct once (DOV700).
// (The Go command itself does not finish on many more levels than that.)
func TestLargeModules(t *testing.T) {
	t.Parallel()
	t.Run("chain of helpers", func(t *testing.T) {
		t.Parallel()
		const n = 600
		var b strings.Builder
		// Declared from the first to the last, so that each one calls a
		// helper that the analyzer has not read yet.
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, "\nfunc pass%d(ctx context.Context, pool *pgxpool.Pool) { pass%d(ctx, pool) }\n", i, i+1)
		}
		fmt.Fprintf(&b, "\nfunc pass%d(ctx context.Context, pool *pgxpool.Pool) { _ = pool.Exec(ctx, \"DELETE FROM notes\") }\n", n)
		b.WriteString("\nfunc (s *Store) sweep(ctx context.Context) { pass0(ctx, s.pool) }\n")
		f, extra := handleApp(t, b.String(), true)
		res := runWithin(t, f, extra...)
		got := diagnosticsOf(res, "DOV502")
		if len(got) != 1 || !strings.Contains(got[0].Message, "Store).sweep runs a statement on *pgxpool.Pool") || len(res.Diagnostics) != 1 {
			t.Errorf("diagnostics: %v, want one DOV502 in sweep", res.Diagnostics)
		}
	})
	t.Run("body with many ways to one struct", func(t *testing.T) {
		t.Parallel()
		const levels = 10
		var b strings.Builder
		b.WriteString("package rest\n\nimport \"context\"\n\n")
		for i := 0; i < levels; i++ {
			for _, side := range "AB" {
				fmt.Fprintf(&b, "// L%d%c is a level of the body.\ntype L%d%c struct {\n\tL%dA\n\tL%dB\n}\n\n", i, side, i, side, i+1, i+1)
			}
		}
		for _, side := range "AB" {
			fmt.Fprintf(&b, "// L%d%c is the last level.\ntype L%d%c struct {\n\t// OwnerID is the owner.\n\tOwnerID string `json:\"owner_id\"`\n}\n\n", levels, side, levels, side)
		}
		b.WriteString("// Wide is a body with many levels.\ntype Wide struct {\n\tL0A\n\tL0B\n\t// AccountID is the account.\n\tAccountID int64 `json:\"account_id\"`\n}\n\n" +
			"// WideInput is the input of PostWide.\ntype WideInput struct {\n\t// Body is the body.\n\tBody Wide `body:\"\"`\n}\n\n" +
			"// PostWide takes the wide body.\n//\n//dovela:route POST /wide\n//dovela:security bearer\nfunc (h *NoteHandler) PostWide(ctx context.Context, in WideInput) error { return nil }\n")
		f := testmod.Base()
		f["internal/rest/wide.go"] = b.String()
		res := runWithin(t, f)
		got := diagnosticsOf(res, "DOV700")
		// owner_id comes from two structs of the last level: encoding/json
		// reads neither.
		if len(got) != 1 || !strings.Contains(got[0].Message, " addresses a resource by the body field account_id but ") || len(res.Diagnostics) != 1 {
			t.Errorf("DOV700: %v, want one that names account_id alone", got)
		}
	})
}
