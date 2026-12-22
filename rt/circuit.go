package rt

import (
	"context"

	"github.com/LautaroTiamat/dovela/internal/resil"
)

// Circuit is a call to an outbound port admitted by its circuit breaker.
// Report how the call ended with End.
type Circuit struct{ t resil.Ticket }

// CircuitStart asks the circuit breaker of port to admit a call. It returns
// an error (503 dependency_unavailable, with Retry-After) while the breaker
// is open. Without breakers in ctx (see dovela.BreakerSettings) every call is
// admitted. Generated decorators call it when dovela.json enables
// resilience.breakers.
func CircuitStart(ctx context.Context, port string) (Circuit, error) {
	set := resil.From(ctx)
	if set == nil {
		return Circuit{}, nil
	}
	t, err := set.Get(port).Allow(ctx)
	return Circuit{t}, err
}

// End reports the outcome of the call: err is the error the port returned.
func (c Circuit) End(ctx context.Context, err error) { c.t.Done(ctx, err) }
