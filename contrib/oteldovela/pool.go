package oteldovela

import (
	"context"
	"database/sql"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// observePool registers the pool gauges and counters of db under name.
func observePool(m metric.Meter, name string, db interface{ Stats() sql.DBStats }) error {
	count, err := m.Int64ObservableUpDownCounter("db.client.connection.count",
		metric.WithUnit("{connection}"), metric.WithDescription("Connections of the pool, by state (used or idle)."))
	if err != nil {
		return err
	}
	max, err := m.Int64ObservableUpDownCounter("db.client.connection.max",
		metric.WithUnit("{connection}"), metric.WithDescription("Maximum connections of the pool (0: unlimited)."))
	if err != nil {
		return err
	}
	waits, err := m.Int64ObservableCounter("db.client.connection.waits",
		metric.WithUnit("{wait}"), metric.WithDescription("Times a query waited for a free connection."))
	if err != nil {
		return err
	}
	waited, err := m.Float64ObservableCounter("db.client.connection.wait_duration",
		metric.WithUnit("s"), metric.WithDescription("Total time spent waiting for a free connection."))
	if err != nil {
		return err
	}
	pool := attribute.String("db.client.connection.pool.name", name)
	used := metric.WithAttributes(pool, attribute.String("db.client.connection.state", "used"))
	idle := metric.WithAttributes(pool, attribute.String("db.client.connection.state", "idle"))
	only := metric.WithAttributes(pool)
	_, err = m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		st := db.Stats()
		o.ObserveInt64(count, int64(st.InUse), used)
		o.ObserveInt64(count, int64(st.Idle), idle)
		o.ObserveInt64(max, int64(st.MaxOpenConnections), only)
		o.ObserveInt64(waits, st.WaitCount, only)
		o.ObserveFloat64(waited, st.WaitDuration.Seconds(), only)
		return nil
	}, count, max, waits, waited)
	return err
}
