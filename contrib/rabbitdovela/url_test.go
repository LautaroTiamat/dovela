package rabbitdovela

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The error of a URL that cannot be read ends in the log: it must not repeat
// any part of the URL, which holds the password.
func TestUnreadableURLHidesThePassword(t *testing.T) {
	t.Parallel()
	for _, u := range []string{
		"amqp://app:hunter/2@broker:5672/",
		"amqp://app:hunter%zz@broker:5672/",
		"amqp://app:hunter@broker:hunter2/",
		"amqp://app:hunter 2@broker:5672/",
		"http://app:hunter@broker:5672/",
	} {
		b, err := New(Settings{URL: u})
		if err != nil {
			t.Fatalf("New: %v", strings.ReplaceAll(err.Error(), "hunter", "***"))
		}
		_, err = b.dial(context.Background())
		if !errors.Is(err, errURL) || strings.Contains(err.Error(), "hunter") {
			t.Errorf("%q: %v", u, err)
		}
		_ = b.Close()
	}
}
