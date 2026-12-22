package sqldovela_test

import (
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
)

// DefaultSettings are those of the variables' defaults, not zero values.
func TestDefaultSettings(t *testing.T) {
	s := sqldovela.DefaultSettings()
	if s.MaxOpenConns != 20 || s.MaxIdleConns != 10 || s.ConnMaxLifetime != 30*time.Minute || s.ConnMaxIdleTime != 5*time.Minute ||
		s.ConnectTimeout != 10*time.Second || s.SlowQuery != 500*time.Millisecond {
		t.Errorf("DefaultSettings() = %+v", s)
	}
}
