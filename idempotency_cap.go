package dovela

import "context"

// The copy of a response that a request keeps for the idempotency store is
// at most HTTP_IDEMPOTENCY_MAX_BYTES. Up to 1 MiB, the size it always had,
// the copy is outside every budget. A larger one takes its size from the
// budget of request bodies (HTTP_BODY_MEMORY) for the time of the request,
// so a raised cap cannot multiply memory outside the guard.

// idempotentStep is how much room in the body budget a copy over 1 MiB
// takes at a time.
const idempotentStep = 256 << 10

// room reports whether the copy may grow by n bytes: within the cap and,
// over 1 MiB, within the body budget. It does not wait for room: a response
// that finds none is sent and not stored, like one over the cap.
func (rw *idempotencyRecorder) room(n int) bool {
	limit := int64(maxIdempotentResponseBytes)
	if rw.srv != nil {
		limit = rw.srv.settings.idempotencyCap()
	}
	size := int64(rw.body.Len()) + int64(n)
	switch {
	case size > limit:
		return false
	case size <= maxIdempotentResponseBytes || size <= rw.held:
		return true
	}
	b := rw.srv.bodies
	if b == nil {
		return false // New refuses a raised cap without a budget (checkMemoryCover)
	}
	want := min(limit, (size+idempotentStep-1)/idempotentStep*idempotentStep)
	if b.take(context.Background(), want-rw.held, 0) != nil {
		return false
	}
	memWatch.bodies.Add(want - rw.held)
	rw.held = want
	return true
}

// release gives back the room that the copy took, once the store has the
// response or the copy was dropped.
func (rw *idempotencyRecorder) release() {
	if rw.held > 0 {
		rw.srv.bodies.give(rw.held)
		memWatch.bodies.Add(-rw.held)
		rw.held = 0
	}
}
