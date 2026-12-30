package live

import (
	"context"
	crand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/LautaroTiamat/dovela/internal/sim"
)

// ErrClosed is returned by Publish and Subscribe after Close.
var ErrClosed = errors.New("live: the hub is closed")

// Message is an event on its way through a Broadcaster.
type Message struct {
	ID    string // given by the broadcaster, the same for every replica
	Topic string
	Name  string
	Data  []byte // JSON
	// Key is that of PublishOnce; empty otherwise. Carry it along.
	Key string
}

// Broadcaster carries the events of a Hub to the hubs of the other replicas.
// It never gets a new method.
type Broadcaster interface {
	// Publish hands m (without ID) to every replica, this one included.
	Publish(ctx context.Context, m Message) error
	// Follow calls deliver with each message, in the same order in every
	// replica, until ctx ends or it fails; the hub then calls it again. With
	// after empty it starts with the last history messages that are still
	// kept, and otherwise with the one that follows after; it returns ErrGap
	// when some of those are gone. It calls ready, once, when it has
	// delivered what there was at the start.
	Follow(ctx context.Context, after string, history int, deliver func(Message), ready func()) error
}

// ErrGap is returned by Broadcaster.Follow when messages after the given one
// are no longer kept.
var ErrGap = errors.New("live: some messages are no longer kept")

// Option configures a Hub.
type Option func(*options)

type options struct {
	history int
	keys    int // of PublishOnce remembered, at least
	via     Broadcaster
	log     *slog.Logger
}

// WithHistory sets how many events the hub keeps, of all topics, for the
// clients that reconnect or fall behind (1,000 by default). One that needs an
// older event gets a Reset.
func WithHistory(n int) Option {
	return func(o *options) { o.history = max(n, 1) }
}

// maxKeysKept is the largest window of WithDedupWindow.
const maxKeysKept = 10_000_000

// WithDedupWindow sets how many keys of PublishOnce the hub remembers, at
// least: an event whose key is among the last n that this replica received is
// left out. The default is 10,000, and n is kept from 1 to 10,000,000.
//
// The hub holds up to twice n keys for as long as it lives. Each takes about
// 60 bytes and its own length: with n = 1,000,000 and IDs of 36 bytes, about
// 200 MiB. No setting counts that memory, and nothing bounds the length of a
// key, so do not take keys from clients as they are.
func WithDedupWindow(n int) Option {
	return func(o *options) { o.keys = min(max(n, 1), maxKeysKept) }
}

// WithBroadcaster shares the events with the hubs of the other replicas.
func WithBroadcaster(b Broadcaster) Option { return func(o *options) { o.via = b } }

// WithLogger sets the logger (slog.Default otherwise).
func WithLogger(l *slog.Logger) Option {
	return func(o *options) {
		if l != nil {
			o.log = l
		}
	}
}

// Hub gives every subscriber of a topic what is published to it. It keeps the
// last events, once for all subscribers, so a slow or disconnected one holds
// nothing back and costs no memory. It is safe for concurrent use.
//
// Without a Broadcaster it reaches the clients connected to this process, and
// a restart forgets the events.
type Hub[T any] struct {
	o    options
	ctx  context.Context // ends with Close
	stop context.CancelFunc
	bg   sync.WaitGroup

	ready     chan struct{} // closed once the history of the broadcaster is in
	readyOnce sync.Once

	mu       sync.Mutex
	run      string // starts the IDs of a hub without broadcaster
	ring     []entry[T]
	first    uint64 // sequence number of the oldest entry kept; they start at 1
	next     uint64 // and of the next one
	topics   map[string]*topic
	byID     map[string]uint64      // entries kept, by ID
	keys     [2]map[string]struct{} // of PublishOnce: the latest, and those before
	lastID   string                 // of the last event, kept or not
	followed string                 // of the last message of the broadcaster, also if it was left out
	startID  string                 // the position before the first event, which is
	start    uint64                 // after this entry; "" if there were events then
	catching bool                   // what arrives is history, not news
	since    uint64                 // it continues the stream, empty then, from this entry; 0 if it does not
	forgot   bool                   // some were lost
	count    int
}

// entry is an event kept. prev is the one before it of the same topic, kept
// or not; 0 if there is none to speak of.
type entry[T any] struct {
	e     Event[T]
	topic string
	prev  uint64
}

// topic is known while it has subscribers or events kept.
type topic struct {
	last uint64 // its last entry
	subs map[*subscriber]struct{}
}

// subscriber is a Subscribe under way.
type subscriber struct {
	wake  chan struct{} // there is something new in its topics
	reset bool          // events were lost for everyone
	blind bool          // it began amid the history
}

// NewHub returns a hub. Call Close when done: svc.OnStop(hub.Close).
func NewHub[T any](opts ...Option) *Hub[T] {
	o := options{history: 1000, keys: keysKept, log: slog.Default()}
	for _, f := range opts {
		f(&o)
	}
	h := &Hub[T]{
		o: o, ready: make(chan struct{}), run: crand.Text()[:10], ring: make([]entry[T], o.history), first: 1, next: 1,
		topics: map[string]*topic{}, byID: map[string]uint64{},
	}
	h.ctx, h.stop = context.WithCancel(context.Background())
	if o.via == nil {
		h.begin(h.run + "-0")
		close(h.ready)
		return h
	}
	h.catching = true
	h.bg.Go(h.follow)
	return h
}

// begin gives an ID to the position before the first event: a client that loses
// the connection before there is any resumes from it.
func (h *Hub[T]) begin(id string) {
	h.startID, h.start, h.byID[id] = id, h.next-1, h.next-1
}

// now is the ID of the last position, or "" if it has none.
func (h *Hub[T]) now() string {
	if h.lastID != "" {
		return h.lastID
	}
	return h.startID
}

// Close ends every subscription. It always returns nil.
func (h *Hub[T]) Close() error {
	h.stop()
	h.bg.Wait()
	return nil
}

// Subscribers returns how many subscriptions there are, for a metric.
func (h *Hub[T]) Subscribers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.count
}

// Publish sends data to the subscribers of topic, as an event with the given
// name ("" for "message"). Every subscriber receives the same value, so do not
// change what it points to afterwards.
//
// Publish once the change is committed, after the unit of work: inside it, a
// client could load the old state, or hear of a change that is rolled back.
// When no event may be lost, publish with a messaging.Feed instead. In a
// simulation of the docs it does nothing.
//
// Without a Broadcaster it only fails after Close. With one, it fails when the
// event could not be handed over within 5 seconds; it goes on if ctx is
// canceled meanwhile.
func (h *Hub[T]) Publish(ctx context.Context, topic, name string, data T) error {
	return h.PublishOnce(ctx, "", topic, name, data)
}

// PublishOnce is Publish for who may have to try again without knowing whether
// the last attempt worked: an event whose key is among the last 10,000, at
// least, that this replica received is left out (see WithDedupWindow). Keys
// are unique across topics, such as the ID of a message.
func (h *Hub[T]) PublishOnce(ctx context.Context, key, topic, name string, data T) error {
	if h.ctx.Err() != nil {
		return ErrClosed
	}
	if sim.IsSimulation(ctx) {
		return nil
	}
	if h.o.via == nil {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.add(topic, key, Event[T]{ID: h.run + "-" + strconv.FormatUint(h.next, 10), Name: name, Data: data})
		return nil
	}
	b, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("live: encode an event: %w", err)
	}
	// The change is done, even if the client that asked for it has left.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), publishTimeout)
	defer cancel()
	if err := h.o.via.Publish(ctx, Message{Topic: topic, Name: name, Data: b, Key: key}); err != nil {
		return fmt.Errorf("live: publish: %w", err)
	}
	return nil
}

// repeated reports whether there was an event with key, and remembers it. The
// caller holds h.mu.
func (h *Hub[T]) repeated(key string) bool {
	if key == "" {
		return false
	}
	if _, ok := h.keys[0][key]; ok {
		return true
	}
	_, known := h.keys[1][key] // and from now on, among the latest
	if h.keys[0] == nil || len(h.keys[0]) >= h.o.keys {
		h.keys[0], h.keys[1] = map[string]struct{}{}, h.keys[0]
	}
	h.keys[0][key] = struct{}{}
	return known
}

// add keeps an event and wakes its subscribers. The caller holds h.mu.
func (h *Hub[T]) add(name, key string, e Event[T]) {
	if h.repeated(key) {
		// Nobody gets it, but it keeps its place: in a replica that started
		// after the first one it is an event, from which its clients resume.
		name, e = noTopic, Event[T]{ID: e.ID}
	}
	size := uint64(len(h.ring))
	if h.next-h.first == size {
		old := &h.ring[h.first%size]
		if t := h.topics[old.topic]; t != nil && t.last == h.first && len(t.subs) == 0 {
			delete(h.topics, old.topic)
		}
		if h.byID[old.e.ID] == h.first {
			delete(h.byID, old.e.ID)
		}
		if h.startID != "" && h.first == h.start+1 {
			delete(h.byID, h.startID)
		}
		h.first++
	}
	t := h.topic(name)
	h.ring[h.next%size] = entry[T]{e: e, topic: name, prev: t.last}
	t.last, h.byID[e.ID], h.lastID = h.next, h.next, e.ID
	h.next++
	if !h.catching {
		for s := range t.subs {
			s.signal()
		}
	}
}

func (h *Hub[T]) topic(name string) *topic {
	t := h.topics[name]
	if t == nil {
		t = &topic{subs: map[*subscriber]struct{}{}}
		h.topics[name] = t
	}
	return t
}

func (s *subscriber) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// follow receives the events of the broadcaster until Close.
func (h *Hub[T]) follow() {
	deliver := func(m Message) {
		e := Event[T]{ID: m.ID, Name: m.Name}
		err := json.Unmarshal(m.Data, &e.Data)
		h.mu.Lock()
		defer h.mu.Unlock()
		h.followed = m.ID
		if err != nil {
			h.o.log.Error("live: an event could not be read, and was left out", "topic", m.Topic, "id", m.ID, "error", err)
			return
		}
		h.add(m.Topic, m.Key, e)
	}
	failed := false
	for wait := 100 * time.Millisecond; ; wait = min(2*wait, followWait) {
		h.mu.Lock()
		after := h.followed
		if after == "" && !h.catching {
			// The stream was empty, so there is no event to go on from: what
			// comes is all of it, unless it is more than what is asked for.
			h.catching, h.since = true, h.next
		}
		h.mu.Unlock()
		start := time.Now()
		err := h.o.via.Follow(h.ctx, after, len(h.ring), deliver, func() {
			h.caughtUp()
			if failed {
				h.o.log.Info("live: receiving events again")
			}
			failed = false
		})
		if h.ctx.Err() != nil {
			return
		}
		if errors.Is(err, ErrGap) && after != "" {
			h.o.log.Warn("live: events were lost while the connection was down: the clients are told to load their state again")
			h.forget()
			continue
		}
		if time.Since(start) > time.Minute {
			wait = 100 * time.Millisecond
		}
		if !failed {
			h.o.log.Warn("live: receiving events failed; trying again", "error", err)
		}
		failed = true
		select {
		case <-h.ctx.Done():
			return
		case <-time.After(wait/2 + rand.N(wait)): // not all the replicas at once
		}
	}
}

// forget drops every event kept: what follows does not continue them.
func (h *Hub[T]) forget() {
	h.mu.Lock()
	defer h.mu.Unlock()
	clear(h.ring)
	clear(h.byID)
	h.keys = [2]map[string]struct{}{} // what is still kept comes again
	for name, t := range h.topics {
		if len(t.subs) == 0 {
			delete(h.topics, name)
		}
	}
	h.first, h.lastID, h.followed, h.startID, h.catching, h.forgot, h.since = h.next, "", "", "", true, true, 0
}

// caughtUp ends the history. Who subscribed before it may have missed some of
// what it brought, and is told so, unless it continues what there was.
func (h *Hub[T]) caughtUp() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.catching {
		lost := h.since == 0 || h.next-h.since >= uint64(len(h.ring))
		h.catching, h.since = false, 0
		if lost && h.startID != "" {
			delete(h.byID, h.startID)
			h.startID = ""
		}
		if h.now() == "" {
			// Every replica that saw the stream empty knows this position. If
			// events were lost, only this one does.
			id := "start"
			if h.forgot {
				id = h.run + "-" + strconv.FormatUint(h.next-1, 10)
			}
			h.begin(id)
		}
		for _, t := range h.topics {
			for s := range t.subs {
				s.reset = s.reset || lost || s.blind
				s.blind = false
				s.signal()
			}
		}
	}
	h.readyOnce.Do(func() { close(h.ready) })
}

const (
	// noTopic is that of the events that nobody gets.
	noTopic = "\x00dovela"
	// keysKept is how many keys of PublishOnce are remembered, at least,
	// without WithDedupWindow.
	keysKept = 10_000
	// readyWait is how long Subscribe waits for the history of the
	// broadcaster before it goes on without it.
	readyWait = 3 * time.Second
	// followWait is the longest wait before following the broadcaster again.
	followWait = 2 * time.Second
	// publishTimeout bounds each event handed to a broadcaster.
	publishTimeout = 5 * time.Second
	// batch is how many events a subscriber copies at a time.
	batch = 64
)

// positionEvery is how often a client is told how far it is, when there were
// events of other topics: without that, it would resume from an event that may
// no longer be kept. The tests shorten it.
var positionEvery = 15 * time.Second

// Subscribe returns the events of topics from now on, until ctx ends. With
// after, the ID of the last event the client received, it starts with those
// published since then; if some are no longer kept, it starts with a Reset.
//
// The client should connect first and load the state that it follows after
// that, so nothing that changes in between is missed: call Subscribe in the
// handler, before the response starts, as "now" is when it is called. Whoever
// calls decides the topics: check that the client may see them.
func (h *Hub[T]) Subscribe(ctx context.Context, after string, topics ...string) Events[T] {
	topics = slices.Compact(slices.Sorted(slices.Values(topics)))
	late := time.NewTimer(readyWait)
	select {
	case <-h.ready:
	case <-ctx.Done():
	case <-h.ctx.Done():
	case <-late.C:
	}
	late.Stop()
	blind := false
	if after == "" {
		after, blind = h.from()
	}
	return func(yield func(Event[T], error) bool) {
		if h.ctx.Err() != nil {
			yield(Event[T]{}, ErrClosed)
			return
		}
		s, at, first := h.enter(after, blind, topics)
		defer h.leave(s, topics)
		sent := first.ID
		if (first.ID != "" || first.Kind == Reset) && !yield(first, nil) {
			return
		}
		position := time.NewTicker(positionEvery)
		defer position.Stop()
		events := make([]Event[T], 0, 4)
		for due := false; ; {
			var more bool
			events, at, more = h.collect(s, topics, at, events[:0])
			for i := range events {
				if ctx.Err() != nil || !yield(events[i], nil) {
					return
				}
				sent = events[i].ID
			}
			if more {
				continue
			}
			clear(events) // keeps nothing of them while it waits
			if due {
				due = false
				if id := h.position(at); id != "" && id != sent {
					if !yield(Event[T]{ID: id, Kind: Position}, nil) {
						return
					}
					sent = id
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-h.ctx.Done():
				return
			case <-s.wake:
			case <-position.C:
				due = true
			}
		}
	}
}

// from returns the position of a client that starts now. It is blind if that is
// not known, because the history of the broadcaster is not in yet.
func (h *Hub[T]) from() (id string, blind bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.catching {
		return "", true
	}
	return h.now(), false
}

// enter registers a subscriber. It returns the last entry that it has seen and
// the event to start with.
func (h *Hub[T]) enter(after string, blind bool, topics []string) (*subscriber, uint64, Event[T]) {
	s := &subscriber{wake: make(chan struct{}, 1)}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.count++
	for _, name := range topics {
		h.topic(name).subs[s] = struct{}{}
	}
	if after != "" && after != h.now() {
		if n, ok := h.byID[after]; ok {
			return s, n, Event[T]{ID: after, Kind: Position}
		}
		return s, h.next - 1, Event[T]{ID: h.now(), Kind: Reset}
	}
	kind := Position
	if blind && !h.catching { // caughtUp tells the others
		kind = Reset
	}
	s.blind = blind
	return s, h.next - 1, Event[T]{ID: h.now(), Kind: kind}
}

func (h *Hub[T]) leave(s *subscriber, topics []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.count--
	for _, name := range topics {
		t := h.topics[name]
		if delete(t.subs, s); len(t.subs) == 0 && t.last < h.first {
			delete(h.topics, name)
		}
	}
}

// position returns the ID to resume from for a subscriber that has seen
// everything up to at, or "" if there is more for it to see.
func (h *Hub[T]) position(at uint64) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.catching || at < h.first {
		return ""
	}
	if at == h.next-1 {
		return h.now()
	}
	return h.ring[at%uint64(len(h.ring))].e.ID
}

// collect appends to out the events of topics after the entry at, oldest
// first. It returns the last entry seen, and whether there are more.
func (h *Hub[T]) collect(s *subscriber, topics []string, at uint64, out []Event[T]) ([]Event[T], uint64, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.catching {
		return out, at, false
	}
	size, last := uint64(len(h.ring)), h.next-1
	var found []uint64
	missed := s.reset
	s.reset = false
	for _, name := range topics {
		for n := h.topics[name].last; n > at && !missed; n = h.ring[n%size].prev {
			if missed = n < h.first; !missed {
				found = append(found, n)
			}
		}
	}
	if missed {
		return append(out, Event[T]{ID: h.now(), Kind: Reset}), last, false
	}
	slices.Sort(found)
	more := len(found) > batch
	if more {
		found = found[:batch]
		last = found[batch-1]
	}
	for _, n := range found {
		out = append(out, h.ring[n%size].e)
	}
	return out, last, more
}
