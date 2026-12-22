//go:build integration

// Integration tests against real servers, with the variables of
// contrib/sqldovela's integration tests; a server whose variables are missing
// is skipped:
//
//	SQLDOVELA_PG_HOST, SQLDOVELA_PG_PASSWORD         (user postgres, database dovela_test)
//	SQLDOVELA_MYSQL_HOST, SQLDOVELA_MYSQL_PASSWORD   (user root, database dovela_test)
//	SQLDOVELA_MSSQL_HOST, SQLDOVELA_MSSQL_PASSWORD   (user sa, database master)
package queue_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	gmysql "github.com/LautaroTiamat/dovela/contrib/gormdovela/mysql"
	gpostgres "github.com/LautaroTiamat/dovela/contrib/gormdovela/postgres"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/queue"
	gsqlserver "github.com/LautaroTiamat/dovela/contrib/gormdovela/sqlserver"
	smysql "github.com/LautaroTiamat/dovela/contrib/sqldovela/mysql"
	spostgres "github.com/LautaroTiamat/dovela/contrib/sqldovela/postgres"
	sqlqueue "github.com/LautaroTiamat/dovela/contrib/sqldovela/queue"
	"github.com/LautaroTiamat/dovela/messaging"
)

func TestIntegration(t *testing.T) {
	for _, s := range []struct {
		name string
		open func(host, pw string) (gorm.Dialector, error)
	}{
		{"PG", func(host, pw string) (gorm.Dialector, error) {
			return gpostgres.Settings{Settings: spostgres.Settings{Host: host, Port: 5432, Name: "dovela_test", User: "postgres", Password: pw, SSLMode: "disable"}}.Dialector("queue-it"), nil
		}},
		{"MYSQL", func(host, pw string) (gorm.Dialector, error) {
			return gmysql.Settings{Settings: smysql.Settings{Host: host, Port: 3306, Name: "dovela_test", User: "root", Password: pw, TLS: "skip-verify"}}.Dialector("queue-it")
		}},
		{"MSSQL", func(host, pw string) (gorm.Dialector, error) {
			return gsqlserver.Settings{Host: host, Port: 1433, Name: "master", User: "sa", Password: pw, Encrypt: "true", TrustServerCertificate: true}.Dialector("queue-it"), nil
		}},
	} {
		t.Run(s.name, func(t *testing.T) {
			host, pw := os.Getenv("SQLDOVELA_"+s.name+"_HOST"), os.Getenv("SQLDOVELA_"+s.name+"_PASSWORD")
			if host == "" {
				t.Skip("SQLDOVELA_" + s.name + "_HOST is not set")
			}
			dial, err := s.open(host, pw)
			if err != nil {
				t.Fatal(err)
			}
			db, err := gormdovela.Open(context.Background(), dial, gormdovela.Settings{MaxOpenConns: 50, MaxIdleConns: 50}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer gormdovela.Close(db)
			defer func() {
				_ = db.Exec("DROP TABLE dovela_queue").Error
				_ = db.Exec("DROP TABLE notes").Error
			}()
			check(t, db)
			deadLetters(t, db)
			replicas(t, db)
		})
	}
}

// replicas: with several consumers, and jobs that fail, panic and outlive their
// lease, what each job changes with GORM happens once.
func replicas(t *testing.T, db *gorm.DB) {
	t.Helper()
	set := fast
	set.Lease, set.Concurrency, set.MaxAttempts = 1500*time.Millisecond, 8, 1000
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var wg sync.WaitGroup
	var deliveries atomic.Int64
	var q *sqlqueue.Queue
	for range 3 {
		r, err := queue.New(db, set, silent)
		if err != nil {
			t.Fatal(err)
		}
		q = r
		wg.Go(func() {
			if err := r.Subscribe(ctx, "shop", []string{"x", "y"}, func(ctx context.Context, d messaging.Delivery) error {
				deliveries.Add(1)
				return r.Once(ctx, "", d.ID, func(ctx context.Context) error {
					if err := gormdovela.Conn(ctx, db).Create(&note{Body: d.ID}).Error; err != nil {
						return err
					}
					switch rand.N(12) {
					case 0:
						return errors.New("no")
					case 1:
						panic("no")
					case 2:
						time.Sleep(2 * time.Second)
					}
					return nil
				})
			}); err != nil {
				t.Errorf("subscribe: %v", err)
			}
		})
	}
	const jobs = 200
	for i := range jobs {
		if err := gormdovela.WithinTx(ctx, db, func(ctx context.Context) error {
			return q.Publish(ctx, messaging.Message{ID: fmt.Sprint("job-", i), Topic: string(rune('x' + i%2))})
		}); err != nil {
			t.Fatal(err)
		}
	}
	for start := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		b, err := q.Backlog(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if b.Pending+b.Failed == 0 {
			break
		}
		if time.Since(start) > time.Minute {
			t.Fatalf("the jobs did not end: %+v", b)
		}
	}
	cancel()
	wg.Wait()
	var notes, different int64
	made := db.Model(&note{}).Where("body LIKE ?", "job-%")
	if err := errors.Join(made.Session(&gorm.Session{}).Count(&notes).Error, made.Session(&gorm.Session{}).Distinct("body").Count(&different).Error); err != nil {
		t.Fatal(err)
	}
	if notes != jobs || different != jobs {
		t.Errorf("%d notes of %d jobs, not of %d", notes, different, jobs)
	}
	t.Logf("%d jobs in %d deliveries", jobs, deliveries.Load())
}
