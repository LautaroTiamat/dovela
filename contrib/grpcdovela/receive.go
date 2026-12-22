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

// receive is the time a call has left to send its message.
type receive struct {
	timer *time.Timer
	stop  func() bool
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
	return context.WithValue(ctx, receiveKey{}, receive{timer, context.AfterFunc(ctx, func() { timer.Stop() })}), nil
}

// received tells the timer of tap that the message arrived.
func received(ctx context.Context) {
	if r, ok := ctx.Value(receiveKey{}).(receive); ok {
		r.timer.Stop()
		r.stop()
	}
}
