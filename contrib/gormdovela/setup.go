package gormdovela

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/outage"
	"github.com/LautaroTiamat/dovela/env"
)

// Settings configure the connection pool and the SQL logs. They are read from
// the environment (see package dovela/env) together with the rest of the
// configuration; every variable is optional.
type Settings struct {
	// MaxOpenConns bounds the connections to the database server.
	MaxOpenConns int `env:"DB_MAX_OPEN_CONNS" default:"20" min:"1"`
	// MaxIdleConns are kept open for reuse; at most MaxOpenConns.
	MaxIdleConns int `env:"DB_MAX_IDLE_CONNS" default:"10" min:"0"`
	// ConnMaxLifetime recycles old connections (failover, DNS changes).
	ConnMaxLifetime time.Duration `env:"DB_CONN_MAX_LIFETIME" default:"30m" min:"0s"`
	// ConnMaxIdleTime closes connections idle for longer.
	ConnMaxIdleTime time.Duration `env:"DB_CONN_MAX_IDLE_TIME" default:"5m" min:"0s"`
	// ConnectTimeout bounds the ping at start, at least a second: the dialect
	// packages read the same variable for the connection, in whole seconds.
	ConnectTimeout time.Duration `env:"DB_CONNECT_TIMEOUT" default:"10s" min:"1s"`
	// SlowQuery logs statements slower than this as warnings (0 turns it off).
	SlowQuery time.Duration `env:"DB_SLOW_QUERY_THRESHOLD" default:"500ms" min:"0s"`
}

// Check reports settings that cannot work together. dovela.Run calls it.
func (s Settings) Check(st dovela.Settings) error {
	if s.MaxIdleConns > s.MaxOpenConns {
		if st.Language == "es" {
			return fmt.Errorf("DB_MAX_IDLE_CONNS (%d) no puede ser mayor que DB_MAX_OPEN_CONNS (%d)", s.MaxIdleConns, s.MaxOpenConns)
		}
		return fmt.Errorf("DB_MAX_IDLE_CONNS (%d) cannot exceed DB_MAX_OPEN_CONNS (%d)", s.MaxIdleConns, s.MaxOpenConns)
	}
	return nil
}

// DefaultSettings returns the settings with no variable set: the pool and
// log defaults listed on each field. Settings built in code should start
// from them: in a Settings{} literal, zero values mean what they mean in the
// variables (no idle connections, no recycling, no slow-query log).
func DefaultSettings() Settings {
	var s Settings
	none := func(string) (string, bool) { return "", false }
	if err := env.Load(&s, env.WithLookup(none)); err != nil {
		panic("the defaults of Settings are invalid: " + err.Error()) // a bug in this package
	}
	return s
}

// withDefaults fills the zero fields of s that cannot work at zero (no
// connection at all, a ping that times out at once) with their defaults.
func (s Settings) withDefaults() Settings {
	if s.MaxOpenConns == 0 {
		s.MaxOpenConns = 20
	}
	if s.ConnectTimeout == 0 {
		s.ConnectTimeout = 10 * time.Second
	}
	return s
}

// Open opens the database through dialector with settings that suit a Dovela
// service, and instruments it (Instrument):
//
//   - a bounded connection pool;
//   - GORM's statement cache off: while it prepares a statement, the requests
//     that need the same one wait, also those in a transaction, and a pool full
//     of them never gives the connection the preparation waits for. The drivers
//     of PostgreSQL and SQL Server already reuse plans without it;
//   - no implicit transaction around single writes (units of work are
//     explicit, see WithinTx);
//   - driver errors translated (a duplicate key is gorm.ErrDuplicatedKey);
//   - times in UTC;
//   - SQL logged through log: failed statements as errors, slow ones as
//     warnings, and every statement at debug level, always with placeholders
//     and never with the values of the arguments, which may be personal data.
//
// A database that does not answer at start is not an error: Open logs a
// warning and the readiness check reports it until it answers. Setup does
// this and also wires the database into the service.
func Open(ctx context.Context, dialector gorm.Dialector, s Settings, log *slog.Logger) (*gorm.DB, error) {
	s = s.withDefaults()
	if log == nil {
		log = slog.Default()
	}
	db, err := gorm.Open(dialector, &gorm.Config{
		Logger:                 &sqlLogger{log: log.With("component", "gorm"), slow: s.SlowQuery, dialect: dialector.Name()},
		SkipDefaultTransaction: true,
		TranslateError:         true,
		DisableAutomaticPing:   true,
		NowFunc:                func() time.Time { return time.Now().UTC() },
	})
	if err != nil {
		return nil, fmt.Errorf("gormdovela: open the database: %w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("gormdovela: open the database: %w", err)
	}
	sqlDB.SetMaxOpenConns(s.MaxOpenConns)
	sqlDB.SetMaxIdleConns(min(s.MaxIdleConns, s.MaxOpenConns))
	sqlDB.SetConnMaxLifetime(s.ConnMaxLifetime)
	sqlDB.SetConnMaxIdleTime(s.ConnMaxIdleTime)
	if err := errors.Join(Instrument(db), watchAvailability(db)); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	pctx, cancel := context.WithTimeout(ctx, s.ConnectTimeout)
	defer cancel()
	if err := sqlDB.PingContext(pctx); err != nil {
		log.Warn("gormdovela: the database does not answer yet; the readiness check will retry", "dialect", dialector.Name(), "error", err.Error())
	} else {
		log.Info("gormdovela: database connected", "dialect", dialector.Name(), "max_open_conns", s.MaxOpenConns)
	}
	return db, nil
}

// Setup opens the database for a service started by dovela.Run: it calls
// Open, closes the pool when the service stops, and adds to the service a
// readiness check named "database" and, when the docs offer simulations,
// the Simulator.
//
//	db, err := gormdovela.Setup(svc, cfg.DB.Dialector(cfg.Name), cfg.Pool)
func Setup(svc *dovela.Service, dialector gorm.Dialector, s Settings) (*gorm.DB, error) {
	db, err := Open(svc.Context(), dialector, s, svc.Logger)
	if err != nil {
		return nil, err
	}
	svc.OnStop(func() error { return Close(db) })
	svc.Use(dovela.WithHealthCheck("database", HealthCheck(db)))
	if svc.Settings.SimulationEnabled() {
		svc.Use(dovela.WithSimulator(Simulator(db)))
	}
	return db, nil
}

// HealthCheck returns a readiness check that pings the database with a
// timeout of two seconds. A failed ping is tried again, once for each idle
// connection the pool held, while time is left: when the server closed its
// sessions (it restarted, failed over or killed them) every idle connection
// fails once before it leaves the pool, and the database must not be reported
// down while it answers on a new one.
func HealthCheck(db *gorm.DB) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		sqlDB, err := db.DB()
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return ping(ctx, sqlDB)
	}
}

// maxPingTries bounds the pings of one health check.
const maxPingTries = 32

// ping pings db; after a failure it tries again, at most once more than the
// idle connections the pool held, until ctx ends.
func ping(ctx context.Context, db *sql.DB) error {
	tries := min(db.Stats().Idle+1, maxPingTries)
	var err error
	for range tries {
		if err = db.PingContext(ctx); err == nil || ctx.Err() != nil {
			return err
		}
	}
	return err
}

// Close closes the connection pool.
func Close(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// sqlLogger writes GORM's logs through slog. ParamsFilter drops the values
// of the arguments, so statements are logged with their placeholders.
type sqlLogger struct {
	log     *slog.Logger
	slow    time.Duration
	dialect string // for the text of errors, without the values servers repeat
}

func (l *sqlLogger) LogMode(gormlogger.LogLevel) gormlogger.Interface { return l }

// Info carries GORM's own notices (such as callbacks a dialect replaces); they
// are implementation details, logged at debug level.
func (l *sqlLogger) Info(ctx context.Context, msg string, args ...any) {
	l.log.DebugContext(ctx, strings.TrimSpace(fmt.Sprintf(msg, args...)), "request_id", dovela.RequestID(ctx))
}

func (l *sqlLogger) Warn(ctx context.Context, msg string, args ...any) {
	l.log.WarnContext(ctx, strings.TrimSpace(fmt.Sprintf(msg, args...)), "request_id", dovela.RequestID(ctx))
}

func (l *sqlLogger) Error(ctx context.Context, msg string, args ...any) {
	l.log.ErrorContext(ctx, strings.TrimSpace(fmt.Sprintf(msg, args...)), "request_id", dovela.RequestID(ctx))
}

func (l *sqlLogger) ParamsFilter(_ context.Context, sql string, _ ...any) (string, []any) {
	return sql, nil
}

func (l *sqlLogger) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	elapsed := time.Since(begin)
	switch {
	case err != nil && !errors.Is(err, gorm.ErrRecordNotFound) && !errors.Is(err, context.Canceled):
		sql, rows := fc()
		l.log.ErrorContext(ctx, "gormdovela: SQL statement failed", "sql", sql, "rows", rows,
			"duration_ms", elapsed.Milliseconds(), "error", outage.Text(l.dialect, err), "request_id", dovela.RequestID(ctx))
	case l.slow > 0 && elapsed > l.slow:
		sql, rows := fc()
		l.log.WarnContext(ctx, "gormdovela: slow SQL statement", "sql", sql, "rows", rows,
			"duration_ms", elapsed.Milliseconds(), "threshold_ms", l.slow.Milliseconds(), "request_id", dovela.RequestID(ctx))
	case l.log.Enabled(ctx, slog.LevelDebug):
		sql, rows := fc()
		l.log.DebugContext(ctx, "gormdovela: SQL statement", "sql", sql, "rows", rows,
			"duration_ms", elapsed.Milliseconds(), "request_id", dovela.RequestID(ctx))
	}
}
