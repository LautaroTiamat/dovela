// Package live sends events to clients as they happen. A handler that returns
// Events is an endpoint of server-sent events (text/event-stream): Dovela
// keeps the connection open, sends each event as JSON, and takes care of
// heartbeats, limits, credentials that stop being valid and shutdowns.
//
//	// WatchStockInput is the input of WatchStock.
//	type WatchStockInput struct {
//		// LastEventID is the last event the client received, sent when it reconnects.
//		LastEventID string `header:"Last-Event-ID" validate:"max=200"`
//	}
//
//	// WatchStock sends the stock of the books as it changes.
//	//
//	//dovela:route GET /api/v1/books/stock/events
//	func (h *BookHandler) WatchStock(ctx context.Context, in WatchStockInput) (live.Events[Stock], error) {
//		return live.Map(h.feed.Watch(ctx, in.LastEventID), toStock), nil
//	}
//
// The events may come from anywhere. A Hub is the usual source: the parts of
// the application publish to it, and every client that listens receives what
// was published, also what it missed while it reconnected. A Broadcaster, such
// as the one of contrib/redisdovela/broadcast, makes the replicas of a service
// share one.
//
// The package imports neither the server (the dovela package) nor any
// third-party library, so ports and use cases may use it.
package live

import (
	"context"
	"iter"
)

// Kind is what an Event tells the client.
type Kind int

const (
	// Data is an event with data: the usual one.
	Data Kind = iota
	// Position has no data and the client's code never sees it: it only
	// tells the browser the ID to resume from if it reconnects before the
	// first event.
	Position
	// Reset tells the client that it missed events that are no longer kept,
	// so it has to load again the state that it follows. It is sent with the
	// name "dovela.reset" and null as data.
	Reset
)

// Event is something to send to a client.
type Event[T any] struct {
	// ID is the position of the event. A client that reconnects sends the
	// last one it received in the header Last-Event-ID. Empty for events
	// that cannot be resumed.
	ID string
	// Name is the type of the event, for clients that listen to several;
	// empty for "message", the one that EventSource.onmessage receives.
	// Names that start with "dovela." are reserved.
	Name string
	// Data is sent as JSON.
	Data T
	// Kind is Data unless the event has none.
	Kind Kind
}

// Events are the events of a stream, in order. The loop that reads them stops
// when the client leaves, and then the context of the request ends: an
// iterator that waits for something must also wait for it.
//
//	return func(yield func(live.Event[Progress], error) bool) {
//		for p := range job.Progress(ctx) {
//			if !yield(live.Event[Progress]{Data: p}, nil) {
//				return
//			}
//		}
//	}, nil
//
// Yielding an error ends the stream with an event "dovela.problem", whose data
// is the problem document that a response with that error would have. A failure
// that is known before the first event is better returned by the handler, as a
// response with its own status.
type Events[T any] = iter.Seq2[Event[T], error]

// Socket is a conversation over a WebSocket: the client receives events, as
// those of a stream, and sends messages. A handler that returns one, on a GET
// route, is such an endpoint. It needs contrib/wsdovela.
//
//	// Desk sells books from a till that stays connected.
//	//
//	//dovela:route GET /api/v1/books/desk
//	func (h *BookHandler) Desk(ctx context.Context, in DeskInput) (live.Socket[Sale, Stock], error) {
//		return live.Socket[Sale, Stock]{
//			Events:  live.Map(h.feed.Watch(ctx, in.After), toStock),
//			Receive: func(ctx context.Context, s Sale) error { return h.catalog.Sell(ctx, s.BookID, s.Quantity) },
//		}, nil
//	}
//
// As with events, what can be checked before the conversation is better
// returned as an error by the handler.
type Socket[In, Out any] struct {
	// Events are sent to the client, and the conversation ends when they do.
	// When nil, nothing is sent besides the answers to the messages, and it
	// lasts as long as the client wants.
	//
	// To send something to this client alone, subscribe it to a topic of its
	// own in a Hub.
	Events Events[Out]
	// Receive is called with each message, already validated: one at a time,
	// in order (see Concurrency), each with the timeout of a request. The
	// client knows whether it worked if its message had an "id", and always
	// if it failed: the error is sent as the problem document that a response
	// would have had. It does not end the conversation.
	//
	// ctx is that of the message. It is canceled if the client leaves, but not
	// when the server stops, which waits for the message.
	Receive func(ctx context.Context, in In) error
	// ReceiveBinary is called with each binary message of the client, as it
	// arrived. When nil, a binary message ends the conversation. Receive is
	// required also with it.
	//
	// Each one is a message like those of Receive, with the same limits and
	// timeout. But nothing validates it: the bytes come from outside, so check
	// them. It has no "id": nothing is answered when it works, and the problem
	// document of a failure does not say which message it was. The slice
	// belongs to ReceiveBinary. It needs contrib/wsdovela v1.3.0.
	ReceiveBinary func(ctx context.Context, message []byte) error
	// Concurrency is how many messages of the client are handled at once. 0
	// and 1 are one at a time, in order; the most is 64, also for a larger
	// value.
	//
	// With more than one, Receive and ReceiveBinary must be safe for
	// concurrent use, messages may be handled in another order than the one
	// they were sent in, and the answers come as each one is done: the "id"
	// tells which is which. It is a maximum: while the memory for request
	// bodies (HTTP_BODY_MEMORY) or the requests of the client
	// (HTTP_MAX_IN_FLIGHT_PER_CLIENT) are used up, fewer are handled at once,
	// and never less than one.
	Concurrency int
}

// Map returns events with the data converted by f, usually from a type of the
// domain to the one that the API shows.
func Map[A, B any](events Events[A], f func(A) B) Events[B] {
	return func(yield func(Event[B], error) bool) {
		if events == nil {
			return
		}
		for e, err := range events {
			out := Event[B]{ID: e.ID, Name: e.Name, Kind: e.Kind}
			if err == nil && e.Kind == Data {
				out.Data = f(e.Data)
			}
			if !yield(out, err) {
				return
			}
		}
	}
}
