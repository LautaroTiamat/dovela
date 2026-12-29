package grpcdovela

import (
	"context"
	"strings"
	"time"

	"google.golang.org/grpc/tap"
)

// The message of a call is read before anyone is authenticated, for as long as
// the client takes: without a limit, calls that never send theirs would hold
// memory, and the shutdown, without a credential.

type receiveKey struct{}

// receive is the time a call has left to send its message, and the way to
// end the call: canceling its context unblocks what waits for the client,
// to send or to receive.
type receive struct {
	timer   *time.Timer
	stop    func() bool
	cancel  context.CancelFunc
	closing context.Context // done when the transport stops
	// deadline is the one that the client gave to the call, at which gRPC ends
	// it; zero without one. An interceptor may add another to the context,
	// which gRPC does not know.
	deadline time.Time
}

// tap runs when a call arrives, before its message does, and returns the
// context of the call: it is canceled when the message takes longer than
// ReadTimeout. Reflection is a conversation, which lasts as long as the client
// wants and ends with the shutdown.
func (t *Transport) tap(ctx context.Context, info *tap.Info) (context.Context, error) {
	ctx, cancel := context.WithCancel(ctx)
	if strings.HasPrefix(info.FullMethodName, "/grpc.reflection.") {
		stop := context.AfterFunc(t.closing, cancel)
		context.AfterFunc(ctx, func() { stop() })
		return ctx, nil
	}
	timer := time.AfterFunc(t.settings.ReadTimeout, cancel)
	deadline, _ := ctx.Deadline()
	return context.WithValue(ctx, receiveKey{}, receive{timer, context.AfterFunc(ctx, func() { timer.Stop() }), cancel, t.closing, deadline}), nil
}

// canceler returns the function that cancels the call of ctx, or nil when
// ctx does not come from tap (an interceptor replaced the context of the
// call with one of its own).
func canceler(ctx context.Context) context.CancelFunc {
	r, _ := ctx.Value(receiveKey{}).(receive)
	return r.cancel
}

// receiveOf returns what tap left in the context of a call. ctx comes from
// tap.
func receiveOf(ctx context.Context) receive {
	return ctx.Value(receiveKey{}).(receive)
}

// received tells the timer of tap that the message arrived.
func received(ctx context.Context) {
	if r, ok := ctx.Value(receiveKey{}).(receive); ok {
		r.timer.Stop()
		r.stop()
	}
}
