package dovela

import (
	"bytes"
	"context"
)

// The copy of a response that a request keeps for the idempotency store is
// at most HTTP_IDEMPOTENCY_MAX_BYTES. Up to 1 MiB, the size it always had,
// the copy is outside every budget. A larger one takes room in the budget of
// request bodies (HTTP_BODY_MEMORY) for the time of the request, so a raised
// cap cannot multiply memory outside the guard. The request holds two copies
// until the response is stored, and both are counted: the buffer that the
// response is recorded in, and the one of its exact size that the store gets
// (endIdempotent). On a route with extended limits, that room comes from the
// share of those routes (bodyshare.go).

// idempotentStep is how much room in the body budget a copy over 1 MiB
// takes at a time.
const idempotentStep = 256 << 10

// room reports whether the copy may grow by n bytes: within the cap and,
// over 1 MiB, within the body budget. It does not wait for room: a response
// that finds none is sent and not stored, like one over the cap. Over 1 MiB
// the buffer grows here and not by itself, twice at a time and never over
// the cap, so that its capacity is the one that was counted.
func (rw *idempotencyRecorder) room(n int) bool {
	limit := int64(maxIdempotentResponseBytes)
	if rw.srv != nil {
		limit = rw.srv.settings.idempotencyCap()
	}
	size := int64(rw.body.Len()) + int64(n)
	switch {
	case size > limit:
		return false
	case size <= maxIdempotentResponseBytes:
		return true
	}
	b := rw.srv.bodies
	if b == nil {
		return false // New refuses a raised cap without a budget (checkMemoryCover)
	}
	capacity := int64(rw.body.Cap())
	if rw.held == 0 || size > capacity {
		capacity = maxIdempotentResponseBytes
		for capacity < size {
			capacity *= 2
		}
		capacity = min(capacity, limit)
	}
	// The buffer, and the copy for the store.
	want := capacity + min(limit, (size+idempotentStep-1)/idempotentStep*idempotentStep)
	if want > rw.held {
		part := int64(0)
		if rw.share != nil {
			part = min(want, rw.share.max) - rw.heldShare
		}
		if takeEach(context.Background(), rw.share, b, part, want-rw.held, 0) != nil {
			return false
		}
		memWatch.bodies.Add(want - rw.held)
		rw.held, rw.heldShare = want, rw.heldShare+part
	}
	if capacity != int64(rw.body.Cap()) {
		grown := make([]byte, rw.body.Len(), capacity)
		copy(grown, rw.body.Bytes())
		rw.body = *bytes.NewBuffer(grown)
	}
	return true
}

// release gives back the room that the copies took, once the store has the
// response or the copy was dropped.
func (rw *idempotencyRecorder) release() {
	if rw.held > 0 {
		giveEach(rw.share, rw.srv.bodies, rw.heldShare, rw.held)
		memWatch.bodies.Add(-rw.held)
		rw.held, rw.heldShare = 0, 0
	}
}
