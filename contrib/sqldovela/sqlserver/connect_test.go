package sqlserver

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
)

// fakeConnector fails with errs in turn, then connects.
type fakeConnector struct {
	errs  []error
	calls int
}

func (f *fakeConnector) Connect(context.Context) (driver.Conn, error) {
	f.calls++
	if len(f.errs) > 0 {
		err := f.errs[0]
		f.errs = f.errs[1:]
		return nil, err
	}
	return nil, nil
}

func (f *fakeConnector) Driver() driver.Driver { return nil }

func retrying(f *fakeConnector, budget time.Duration) (*retryConnector, *[]time.Duration) {
	var waits []time.Duration
	c := &retryConnector{Connector: f, budget: budget}
	c.sleepFunc = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}
	return c, &waits
}

var refused = mssql.Error{Number: 18456, Message: "Login failed for user 'app'."}

func TestLoginRefusedBeforeAnySuccessFails(t *testing.T) {
	f := &fakeConnector{errs: []error{refused}}
	c, _ := retrying(f, time.Minute)
	_, err := c.Connect(context.Background())
	if f.calls != 1 || !loginFailed(err) || Unavailable(err) {
		t.Fatalf("wrong credentials: %d calls, %v (unavailable %v)", f.calls, err, Unavailable(err))
	}
}

func TestLoginRefusedAfterSuccessIsRetried(t *testing.T) {
	f := &fakeConnector{}
	c, waits := retrying(f, time.Minute)
	if _, err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.errs = []error{refused, refused, refused, mssql.Error{Number: 952}, refused, refused}
	if _, err := c.Connect(context.Background()); err != nil {
		t.Fatalf("the database came back: %v", err)
	}
	want := []time.Duration{50, 100, 200, 400, 500, 500}
	if len(*waits) != len(want) {
		t.Fatalf("waits %v", *waits)
	}
	for i, w := range want {
		if (*waits)[i] != w*time.Millisecond {
			t.Fatalf("waits %v, want %v ms", *waits, want)
		}
	}
}

func TestLoginRetryStopsAtTheBudget(t *testing.T) {
	f := &fakeConnector{}
	c, _ := retrying(f, 0)
	if _, err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.errs = []error{refused}
	_, err := c.Connect(context.Background())
	if f.calls != 2 || !Unavailable(err) || !loginFailed(err) {
		t.Fatalf("%d calls, %v: a login refused after a success must become 503", f.calls, err)
	}
	f.errs = []error{mssql.Error{Number: 4060}}
	if _, err := c.Connect(context.Background()); !Unavailable(err) {
		t.Fatalf("unavailable stays unavailable: %v", err)
	}
}

func TestLoginRetryNeverRetriesOtherErrors(t *testing.T) {
	f := &fakeConnector{}
	c, _ := retrying(f, time.Minute)
	_, _ = c.Connect(context.Background())
	other := errors.New("dial tcp: connection refused")
	f.errs = []error{other, nil}
	if _, err := c.Connect(context.Background()); !errors.Is(err, other) || f.calls != 2 {
		t.Fatalf("%d calls, %v", f.calls, err)
	}
}

func TestLoginRetryHonorsTheContext(t *testing.T) {
	f := &fakeConnector{}
	c := &retryConnector{Connector: f, budget: time.Minute}
	_, _ = c.Connect(context.Background())
	f.errs = []error{refused, refused, refused}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if _, err := c.Connect(ctx); err == nil || time.Since(start) > time.Second || f.calls != 2 {
		t.Fatalf("%d calls in %s: %v", f.calls, time.Since(start), err)
	}
}

func TestNewConnector(t *testing.T) {
	if _, err := NewConnector("sqlserver://app:pw@db:1433?database=x"); err != nil {
		t.Fatal(err)
	}
	if _, err := NewConnector("sqlserver://app:pw@db:1433?dial+timeout=x"); err == nil {
		t.Error("a bad DSN was accepted")
	}
}
