package rabbitdovela

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/LautaroTiamat/dovela/messaging"
)

var (
	_ messaging.Publisher       = (*Broker)(nil)
	_ messaging.Subscriber      = (*Broker)(nil)
	_ messaging.DeadLetterQueue = (*Broker)(nil)
	_ messaging.HookedBroker    = (*Broker)(nil)
)

// AddHooks implements messaging.HookedBroker. Add hooks before Subscribe.
func (b *Broker) AddHooks(h messaging.BrokerHooks) {
	b.hooksMu.Lock()
	defer b.hooksMu.Unlock()
	hooks := append(slices.Clone(b.loadHooks()), h)
	b.hooks.Store(&hooks)
}

func (b *Broker) loadHooks() []messaging.BrokerHooks {
	if h := b.hooks.Load(); h != nil {
		return *h
	}
	return nil
}

func (b *Broker) deadLettered(topic, group string, attempts int) {
	for _, h := range b.loadHooks() {
		if h.DeadLettered != nil {
			h.DeadLettered(topic, group, attempts)
		}
	}
}

func (b *Broker) removed(topic, reason string, n int) {
	if n <= 0 {
		return
	}
	for _, h := range b.loadHooks() {
		if h.DeadLettersRemoved != nil {
			h.DeadLettersRemoved(topic, reason, int64(n))
		}
	}
}

// What browse does with a dead letter, and with the rest.
type verdict int

const (
	keep   verdict = iota // back to its place
	remove                // deleted
	stop                  // back to its place, and read no more
)

// browse shows f the dead letters of topic, oldest first, and how many there
// are. AMQP has no way to look at a queue: messages are received and given
// back, which puts them where they were. Meanwhile nobody else sees them, so
// an exclusive queue serves as a lock among the replicas. The server frees
// it, and gives the messages back, if this process dies.
func (b *Broker) browse(ctx context.Context, topic string, f func(d *amqp.Delivery, total int) (verdict, error)) (err error) {
	if err := b.checkTopic(topic); err != nil {
		return err
	}
	select {
	case b.busy <- struct{}{}:
		defer func() { <-b.busy }()
	case <-ctx.Done():
		return fmt.Errorf("waiting for another operation on the dead letters: %w", ctx.Err())
	}
	conn, err := b.dead.get(ctx)
	if err != nil {
		return err
	}
	// The client takes no context: closing the connection ends whatever
	// waits on it, and frees the lock.
	defer context.AfterFunc(ctx, func() { b.dead.drop(conn) })()
	defer func() {
		if err != nil && ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	lock, err := b.lock(ctx, conn, topic)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = lock.QueueDelete(b.lockQueue(topic), false, false, false)
		_ = lock.Close()
	}()

	ch, err := conn.Channel()
	if err != nil {
		return fmt.Errorf("open a channel: %w", err)
	}
	defer func() { _ = ch.Close() }()
	q, err := ch.QueueDeclare(b.deadQueue(topic), true, false, false, false, deadArgs)
	if err != nil {
		return fmt.Errorf("declare the queue %s: %w", b.deadQueue(topic), err)
	}
	seen, gone := 0, 0
	defer func() {
		if seen == gone {
			return
		}
		if nerr := ch.Nack(0, true, true); nerr != nil {
			err = errors.Join(err, nerr)
			return
		}
		// The server gives them back after answering: wait until it has, or
		// whoever reads next would miss them.
		for end := time.Now().Add(2 * time.Second); time.Now().Before(end) && ctx.Err() == nil; time.Sleep(2 * time.Millisecond) {
			now, derr := ch.QueueDeclarePassive(b.deadQueue(topic), true, false, false, false, deadArgs)
			if derr != nil || now.Messages >= q.Messages-gone {
				return
			}
		}
	}()
	// In windows that grow: most uses end within the first.
	for size := 32; seen < q.Messages; size = min(4*size, 2048) {
		n := min(size, q.Messages-seen)
		if err := ch.Qos(n, 0, false); err != nil {
			return fmt.Errorf("set the prefetch: %w", err)
		}
		tag := fmt.Sprintf("browse-%d", seen)
		ds, err := ch.Consume(b.deadQueue(topic), tag, false, false, false, false, nil)
		if err != nil {
			return fmt.Errorf("read the queue %s: %w", b.deadQueue(topic), err)
		}
		done, err := window(ds, n, &seen, &gone, func(d *amqp.Delivery) (verdict, error) { return f(d, q.Messages) })
		if cerr := ch.Cancel(tag, false); err == nil {
			err = cerr
		}
		for d := range ds {
			// Sent before the server knew of the cancel: each one removed made
			// room for another. The next window starts after them, so f sees
			// them now.
			seen++
			if err != nil || done {
				continue // given back with the rest
			}
			var v verdict
			if v, err = f(&d, q.Messages); err == nil && v == remove {
				if err = d.Ack(false); err == nil {
					gone++
				}
			}
			done = v == stop
		}
		if err != nil || done {
			return err
		}
	}
	return nil
}

// window shows f up to n deliveries of ds. done reports that f wants no more,
// or that there are none left.
func window(ds <-chan amqp.Delivery, n int, seen, gone *int, f func(*amqp.Delivery) (verdict, error)) (done bool, err error) {
	late := time.NewTimer(5 * time.Second)
	defer late.Stop()
	for range n {
		select {
		case d, ok := <-ds:
			if !ok {
				return true, errors.New("the connection was lost while reading the dead letters")
			}
			*seen++
			v, err := f(&d)
			if err != nil {
				return true, err
			}
			switch v {
			case remove:
				if err := d.Ack(false); err != nil {
					return true, err
				}
				*gone++
			case stop:
				return true, nil
			}
		case <-late.C: // expired or purged on the server meanwhile
			return true, nil
		}
	}
	return false, nil
}

// lock takes the lock of the dead letters of topic, waiting for another
// replica to free it.
func (b *Broker) lock(ctx context.Context, conn *amqp.Connection, topic string) (*amqp.Channel, error) {
	for {
		ch, err := conn.Channel()
		if err != nil {
			return nil, fmt.Errorf("open a channel: %w", err)
		}
		_, err = ch.QueueDeclare(b.lockQueue(topic), false, false, true, false, nil)
		if err == nil {
			return ch, nil
		}
		_ = ch.Close()
		var e *amqp.Error
		if !errors.As(err, &e) || e.Code != amqp.ResourceLocked {
			return nil, fmt.Errorf("lock the dead letters of %s: %w", topic, err)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("another replica is using the dead letters of %s: %w", topic, ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// disorder is how far from its place a dead letter may be: several replicas
// add them at once, each with an ID of its own clock. A page is complete once
// this many newer ones follow it.
const disorder = 256

func deadID(d *amqp.Delivery) string {
	id, _ := d.Headers[headerDeadID].(string)
	return id
}

// DeadLetters implements messaging.DeadLetterQueue. It reads the queue from
// the oldest to the last one returned, so a page far from the start takes
// longer. Meanwhile other operations on the dead letters wait.
func (b *Broker) DeadLetters(ctx context.Context, topic, after string, count int) ([]messaging.DeadLetter, error) {
	if count < 1 {
		return nil, errors.New("rabbitdovela: DeadLetters needs a count")
	}
	if after != "" && !validID(after) {
		return nil, fmt.Errorf("rabbitdovela: %q is not a dead letter ID", clip(after, 100))
	}
	var out []messaging.DeadLetter
	past := 0
	err := b.browse(ctx, topic, func(d *amqp.Delivery, _ int) (verdict, error) {
		id := deadID(d)
		if id <= after { // also "": put there by something else, and cannot be named
			return keep, nil
		}
		l := messaging.DeadLetter{ID: id, Attempts: number(d.Headers[headerDeaths]), Message: message(topic, d)}
		l.Group, _ = d.Headers[headerGroup].(string)
		l.Error, _ = d.Headers[headerError].(string)
		at, _ := slices.BinarySearchFunc(out, id, func(x messaging.DeadLetter, id string) int { return strings.Compare(x.ID, id) })
		if at < count {
			out = slices.Insert(out, at, l)
			if len(out) > count {
				out[count] = messaging.DeadLetter{}
				out = out[:count]
			}
			return keep, nil
		}
		if past++; past >= disorder {
			return stop, nil
		}
		return keep, nil
	})
	if err != nil {
		return nil, fmt.Errorf("rabbitdovela: read the dead letters of %s: %w", clip(topic, 100), err)
	}
	return out, nil
}

func validIDs(ids []string) error {
	for _, id := range ids {
		if !validID(id) {
			return fmt.Errorf("rabbitdovela: %q is not a dead letter ID", clip(id, 100))
		}
	}
	return nil
}

// take removes the dead letters of topic with these IDs, each once f
// succeeds with it, and returns how many. Dead letters without f's approval
// stay.
func (b *Broker) take(ctx context.Context, topic string, ids []string, f func(*amqp.Delivery) error) (int, error) {
	if err := validIDs(ids); err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	n := 0
	err := b.browse(ctx, topic, func(d *amqp.Delivery, _ int) (verdict, error) {
		id := deadID(d)
		switch {
		case len(wanted) == 0:
			return stop, nil
		case !wanted[id]:
			return keep, nil
		}
		if err := f(d); err != nil {
			return keep, err
		}
		delete(wanted, id)
		n++
		return remove, nil
	})
	return n, err
}

// Requeue implements messaging.DeadLetterQueue: each dead letter goes to the
// queue of the group that gave up on it, and no other group sees it. Fix the
// cause first: a message that fails again comes back to the dead letters,
// with a new ID.
//
// RabbitMQ has no way to move a message in one step: it is stored in the
// queue of the group first and deleted then. Two calls for the same dead
// letter send it once, but if this process dies in between, it stays among
// the dead letters too; it keeps its message ID, so a consumer with an Inbox
// still runs it once.
func (b *Broker) Requeue(ctx context.Context, topic string, ids ...string) (int, error) {
	n, err := b.take(ctx, topic, ids, func(d *amqp.Delivery) error {
		group, _ := d.Headers[headerGroup].(string)
		err := b.send(ctx, b.queue(group, topic), again(d))
		if errors.Is(err, errNoQueue) {
			return fmt.Errorf("the group %q no longer consumes the topic", clip(group, 100))
		}
		return err
	})
	b.removed(topic, messaging.RemovedRequeued, n)
	if err != nil {
		return n, fmt.Errorf("rabbitdovela: requeue dead letters of %s: %w", clip(topic, 100), err)
	}
	return n, nil
}

// Discard implements messaging.DeadLetterQueue.
func (b *Broker) Discard(ctx context.Context, topic string, ids ...string) (int, error) {
	n, err := b.take(ctx, topic, ids, func(*amqp.Delivery) error { return nil })
	b.removed(topic, messaging.RemovedDiscarded, n)
	if err != nil {
		return n, fmt.Errorf("rabbitdovela: discard dead letters of %s: %w", clip(topic, 100), err)
	}
	return n, nil
}

// oldest is when the oldest dead letter of a topic was added, as last seen.
type oldest struct {
	at    time.Time
	count int64     // how many dead letters there were
	seen  time.Time // when it was read
}

// oldestFor is how long DeadLetterStats trusts the oldest dead letter it saw
// while their number does not change: reading it again takes the lock.
const oldestFor = time.Minute

// DeadLetterStats implements messaging.DeadLetterQueue. While another
// replica reads the dead letters, the count leaves out the ones it holds.
// Each replica sees the same queues: aggregate a metric of several replicas
// with max, not sum.
func (b *Broker) DeadLetterStats(ctx context.Context, topics ...string) ([]messaging.DeadLetterStats, error) {
	out := make([]messaging.DeadLetterStats, len(topics))
	for i, t := range topics {
		if err := b.checkTopic(t); err != nil {
			return nil, fmt.Errorf("rabbitdovela: read the dead letter stats: %w", err)
		}
		n, err := b.countDead(ctx, t)
		if err != nil {
			return nil, fmt.Errorf("rabbitdovela: read the dead letter stats: %w", err)
		}
		out[i] = messaging.DeadLetterStats{Topic: t, Count: n, Limit: b.s.DeadMaxLen}
		if n == 0 {
			continue
		}
		b.oldestMu.Lock()
		o := b.oldest[t]
		b.oldestMu.Unlock()
		if o.count != n || time.Since(o.seen) > oldestFor {
			o = oldest{count: n, seen: time.Now()}
			if err := b.browse(ctx, t, func(d *amqp.Delivery, _ int) (verdict, error) {
				o.at = idTime(deadID(d))
				return stop, nil
			}); err != nil {
				return nil, fmt.Errorf("rabbitdovela: read the dead letter stats: %w", err)
			}
			b.oldestMu.Lock()
			b.oldest[t] = o
			b.oldestMu.Unlock()
		}
		out[i].Oldest = o.at
	}
	return out, nil
}

// countDead returns how many dead letters topic has.
func (b *Broker) countDead(ctx context.Context, topic string) (int64, error) {
	n := 0
	done := make(chan error, 1)
	go func() {
		done <- b.withChannel(ctx, func(ch *amqp.Channel) error {
			q, err := ch.QueueDeclare(b.deadQueue(topic), true, false, false, false, deadArgs)
			n = q.Messages
			return err
		})
	}()
	select {
	case err := <-done:
		return int64(n), err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// trim drops the oldest dead letters of topic past DeadMaxLen, which is
// logged and reported. When it fails, the next dead letter tries again.
func (b *Broker) trim(ctx context.Context, topic string) {
	ctx, cancel := context.WithTimeout(ctx, moveTimeout)
	defer cancel()
	n, err := b.countDead(ctx, topic)
	dropped := 0
	if err == nil && n > b.s.DeadMaxLen {
		err = b.browse(ctx, topic, func(_ *amqp.Delivery, total int) (verdict, error) {
			if int64(total-dropped) <= b.s.DeadMaxLen {
				return stop, nil
			}
			dropped++
			return remove, nil
		})
	}
	if err != nil {
		b.log.Warn("rabbitdovela: checking the limit of the dead letters failed", "dead_letters", b.deadQueue(topic), "error", err)
	}
	if dropped > 0 {
		b.log.Error("rabbitdovela: the dead letters are full: the oldest were dropped without being processed (RABBITMQ_DEAD_MAX_LEN)",
			"dead_letters", b.deadQueue(topic), "dropped", dropped, "limit", b.s.DeadMaxLen)
		b.removed(topic, messaging.RemovedDropped, dropped)
	}
}

// expireLoop deletes the dead letters of topics older than DeadRetention,
// at once and then every tenth of it (at most every minute), until ctx ends.
func (b *Broker) expireLoop(ctx context.Context, topics []string) {
	tick := time.NewTicker(min(max(b.s.DeadRetention/10, time.Second), time.Minute))
	defer tick.Stop()
	for {
		for _, t := range topics {
			if err := b.expire(ctx, t); err != nil && ctx.Err() == nil {
				b.log.Warn("rabbitdovela: deleting expired dead letters failed", "dead_letters", b.deadQueue(t), "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// expire deletes the dead letters of topic older than DeadRetention.
func (b *Broker) expire(ctx context.Context, topic string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if n, err := b.countDead(ctx, topic); err != nil || n == 0 {
		return err
	}
	cutoff := time.Now().Add(-b.s.DeadRetention)
	n := 0
	err := b.browse(ctx, topic, func(d *amqp.Delivery, _ int) (verdict, error) {
		switch at := idTime(deadID(d)); {
		case at.IsZero(): // not put there by this package
			return keep, nil
		case at.Before(cutoff):
			n++
			return remove, nil
		}
		return stop, nil
	})
	if n > 0 {
		b.log.Info("rabbitdovela: expired dead letters deleted", "dead_letters", b.deadQueue(topic), "deleted", n, "retention", b.s.DeadRetention.String())
		b.removed(topic, messaging.RemovedExpired, n)
	}
	return err
}
