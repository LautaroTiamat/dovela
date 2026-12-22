package schedule

import (
	"strings"
	"testing"
	"time"
)

// BenchmarkCronNext is kept out of cron_test.go, the file of FuzzCron:
// ClusterFuzzLite builds that file with a replacement of package testing that
// has no B (see .clusterfuzzlite/build.sh).
func BenchmarkCronNext(b *testing.B) {
	loc, err := zone("Europe/Madrid")
	if err != nil {
		b.Fatal(err)
	}
	for _, expr := range []string{"0 3 * * *", "*/5 * * * *", "0 0 29 2 *"} {
		b.Run(strings.ReplaceAll(expr, " ", "_"), func(b *testing.B) {
			c, _ := ParseCron(expr, loc)
			at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
			b.ReportAllocs()
			for b.Loop() {
				c.Next(at)
			}
		})
	}
}
