package oteldovela

import (
	"context"

	"github.com/LautaroTiamat/dovela"
	"go.opentelemetry.io/otel/metric"
)

// observeMemory exports how the process stands with its memory
// (dovela.Memory), read at each collection. The limit, the use and the
// pressure are absent while no server watches memory (no limit known, or
// MEMORY_GUARD=false).
func observeMemory(m metric.Meter) error {
	limit, err := m.Int64ObservableGauge("dovela.memory.limit",
		metric.WithUnit("By"), metric.WithDescription("Memory the process may use: the limit of its container, or MEMORY_LIMIT."))
	if err != nil {
		return err
	}
	used, err := m.Int64ObservableGauge("dovela.memory.used",
		metric.WithUnit("By"), metric.WithDescription("Memory in use at the last check, as the container counts it."))
	if err != nil {
		return err
	}
	pressure, err := m.Int64ObservableGauge("dovela.memory.pressure",
		metric.WithDescription("1 while the memory in use is over 90 % of the limit and new requests get 503 overloaded, 0 otherwise."))
	if err != nil {
		return err
	}
	bodies, err := m.Int64ObservableGauge("dovela.memory.bodies",
		metric.WithUnit("By"), metric.WithDescription("Memory taken by the request bodies being read."))
	if err != nil {
		return err
	}
	refused, err := m.Int64ObservableCounter("dovela.memory.refused",
		metric.WithUnit("{request}"), metric.WithDescription("Requests refused for memory: while it was nearly exhausted, or with no room for their body."))
	if err != nil {
		return err
	}
	_, err = m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s := dovela.Memory()
		if s.Limit > 0 {
			o.ObserveInt64(limit, s.Limit)
			o.ObserveInt64(used, s.Used)
			p := int64(0)
			if s.Pressure {
				p = 1
			}
			o.ObserveInt64(pressure, p)
		}
		o.ObserveInt64(bodies, s.Bodies)
		o.ObserveInt64(refused, s.Refused)
		return nil
	}, limit, used, pressure, bodies, refused)
	return err
}
