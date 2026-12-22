package rabbitdovela

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/LautaroTiamat/dovela/messaging"
)

// publishBatch is how many messages wait for their confirmation together.
const publishBatch = 256

// outgoing is a message on its way to the server.
type outgoing struct {
	index int    // in the arguments of Publish
	key   string // the routing key
	p     amqp.Publishing
}

// confirmed is a channel where the server confirms each message.
type confirmed struct {
	ch      *amqp.Channel
	conn    *amqp.Connection
	returns chan amqp.Return
	closed  chan *amqp.Error
}

// channel returns a channel to publish on; give it back with release.
func (b *Broker) channel(ctx context.Context) (*confirmed, error) {
	conn, err := b.pub.get(ctx)
	if err != nil {
		return nil, err
	}
	for {
		select {
		case c := <-b.idle:
			if !c.ch.IsClosed() {
				return c, nil
			}
			continue
		default:
		}
		break
	}
	type opened struct {
		c   *confirmed
		err error
	}
	// The client takes no context: one that does not answer is left behind,
	// and ends with the connection.
	done := make(chan opened, 1)
	go func() {
		ch, err := conn.Channel()
		if err == nil {
			err = ch.Confirm(false)
		}
		if err != nil {
			done <- opened{err: fmt.Errorf("open a channel: %w", err)}
			return
		}
		c := &confirmed{ch: ch, conn: conn, returns: ch.NotifyReturn(make(chan amqp.Return, publishBatch)), closed: ch.NotifyClose(make(chan *amqp.Error, 1))}
		if ctx.Err() != nil {
			_ = ch.Close()
		}
		done <- opened{c: c}
	}()
	select {
	case o := <-done:
		return o.c, o.err
	case <-ctx.Done():
		return nil, fmt.Errorf("open a channel: %w", ctx.Err())
	}
}

// release gives c back, unless err left it in an unknown state.
func (b *Broker) release(c *confirmed, err error) {
	if err == nil && !c.ch.IsClosed() {
		select {
		case b.idle <- c:
			return
		default:
		}
	}
	go func() { _ = c.ch.Close() }()
}

// publish sends out and waits for the server to confirm them. nacked are the
// ones it could not store; returned, the routing keys without a queue.
func (c *confirmed) publish(ctx context.Context, l *link, exchange string, mandatory bool, out []outgoing) (nacked []outgoing, returned map[string]bool, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	// Writing blocks while the server does not read, with no other way out.
	stop := context.AfterFunc(ctx, func() { l.drop(c.conn) })
	type sent struct {
		o outgoing
		w *amqp.DeferredConfirmation
	}
	waits := make([]sent, 0, len(out))
	for _, o := range out {
		var w *amqp.DeferredConfirmation
		if w, err = c.ch.PublishWithDeferredConfirm(exchange, o.key, mandatory, false, o.p); err != nil {
			break
		}
		waits = append(waits, sent{o, w})
	}
	stop()
	if err != nil {
		return nil, nil, c.cause(err)
	}
	for _, s := range waits {
		ok, err := s.w.WaitContext(ctx)
		switch {
		case err != nil:
			return nil, nil, fmt.Errorf("the server did not confirm in time: %w", err)
		case !ok && c.ch.IsClosed():
			return nil, nil, c.cause(amqp.ErrClosed)
		case !ok:
			nacked = append(nacked, s.o)
		}
	}
	// The server returns a message before confirming it.
	for {
		select {
		case r, ok := <-c.returns:
			if !ok {
				return nacked, returned, nil
			}
			if returned == nil {
				returned = map[string]bool{}
			}
			returned[r.RoutingKey] = true
			continue
		default:
		}
		return nacked, returned, nil
	}
}

// cause is why the server closed the channel, or err.
func (c *confirmed) cause(err error) error {
	if !c.ch.IsClosed() {
		return err
	}
	select {
	case e, ok := <-c.closed:
		if ok && e != nil {
			return e
		}
	case <-time.After(time.Second):
	}
	return err
}

// Publish implements messaging.Publisher: it returns once RabbitMQ has
// stored every message in the queues of its topic. A message that cannot
// travel (without a topic, with a reserved header, larger than the server
// takes) is refused permanently. One of a topic that no group consumes is
// refused until a group does (see Settings.DropUnrouted). The error is then a
// *messaging.PublishError that names them. A failure of the server or the
// connection (unreachable, out of memory or disk, without permission) fails
// the whole call instead, even if some messages went through: the messages
// are not to blame, and publishing them again is safe.
func (b *Broker) Publish(ctx context.Context, msgs ...messaging.Message) error {
	failed := map[int]error{}
	out := make([]outgoing, 0, len(msgs))
	for i, m := range msgs {
		err := b.checkTopic(m.Topic)
		var p amqp.Publishing
		if err == nil {
			p, err = publishing(m)
		}
		if err != nil {
			failed[i] = messaging.Permanent(fmt.Errorf("rabbitdovela: publish: %w", err))
			continue
		}
		out = append(out, outgoing{index: i, key: m.Topic, p: p})
	}
	denied := 0
	for batch := range slices.Chunk(out, publishBatch) {
		n, err := b.publish(ctx, batch, failed)
		if err != nil {
			return fmt.Errorf("rabbitdovela: publish: %w", err)
		}
		denied += n
	}
	if len(failed) == 0 {
		return nil
	}
	if denied > 0 && denied == len(msgs) {
		// A missing permission, not something about each message.
		return failed[0]
	}
	return &messaging.PublishError{Failed: failed}
}

// publish sends a batch, and records in failed the messages refused for
// their own sake. denied counts those the account may not publish.
func (b *Broker) publish(ctx context.Context, batch []outgoing, failed map[int]error) (denied int, err error) {
	var nacked []outgoing
	var returned map[string]bool
	for declared := false; ; declared = true {
		c, err := b.channel(ctx)
		if err != nil {
			return 0, err
		}
		nacked, returned, err = c.publish(ctx, b.pub, b.exchange(), !b.s.DropUnrouted, batch)
		b.release(c, err)
		if err == nil {
			break
		}
		var e *amqp.Error
		if !errors.As(err, &e) || !e.Server {
			return 0, err
		}
		switch {
		case e.Code == amqp.NotFound && !declared: // nobody created the exchange yet
			if err := b.withChannel(ctx, b.declareExchange); err != nil {
				return 0, err
			}
			continue
		case e.Code != amqp.PreconditionFailed && e.Code != amqp.AccessRefused:
			return 0, err
		case len(batch) > 1:
			// The server closed the channel because of one message, and
			// does not say which. The halves may send some again.
			half := len(batch) / 2
			n, err := b.publish(ctx, batch[:half], failed)
			if err != nil {
				return 0, err
			}
			m, err := b.publish(ctx, batch[half:], failed)
			return n + m, err
		}
		err = fmt.Errorf("rabbitdovela: publish: %w", err)
		if e.Code == amqp.AccessRefused {
			failed[batch[0].index] = err
			return 1, nil
		}
		failed[batch[0].index] = messaging.Permanent(err) // larger than the server takes
		return 0, nil
	}
	if len(nacked) == len(batch) {
		return 0, errors.New("the server could not store the messages")
	}
	for _, o := range nacked {
		failed[o.index] = errors.New("rabbitdovela: publish: the server could not store the message")
	}
	for _, o := range batch {
		if returned[o.key] {
			failed[o.index] = fmt.Errorf("rabbitdovela: publish: no consumer group has a queue for the topic %s: start its consumer, or set RABBITMQ_DROP_UNROUTED=true if nobody will consume it", clip(o.key, 100))
		}
	}
	return 0, nil
}

// withChannel runs f on a channel for publishing.
func (b *Broker) withChannel(ctx context.Context, f func(*amqp.Channel) error) error {
	c, err := b.channel(ctx)
	if err != nil {
		return err
	}
	err = f(c.ch)
	b.release(c, err)
	return err
}

// errNoQueue: the queue a message was moved to does not exist.
var errNoQueue = errors.New("the queue does not exist")

// errNotStored: the server refused to confirm a message.
var errNotStored = errors.New("the server could not store the message")

// send stores p in queue.
func (b *Broker) send(ctx context.Context, queue string, p amqp.Publishing) error {
	c, err := b.channel(ctx)
	if err != nil {
		return err
	}
	nacked, returned, err := c.publish(ctx, b.pub, "", true, []outgoing{{key: queue, p: p}})
	b.release(c, err)
	switch {
	case err != nil:
		return err
	case len(nacked) > 0:
		return errNotStored
	case len(returned) > 0:
		return errNoQueue
	}
	return nil
}
