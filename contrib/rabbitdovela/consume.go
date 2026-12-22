package rabbitdovela

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/LautaroTiamat/dovela/messaging"
)

// Subscribe implements messaging.Subscriber. While the server is down, also
// at the start, it keeps trying until ctx ends; it fails only when the server
// refuses at the start (the credentials, a permission, a queue that exists
// with other arguments).
func (b *Broker) Subscribe(ctx context.Context, group string, topics []string, h messaging.Handler) error {
	if group == "" || len(topics) == 0 {
		return errors.New("rabbitdovela: Subscribe needs a group and topics")
	}
	if strings.Contains(group, ":") {
		return fmt.Errorf("rabbitdovela: the group %q holds a colon, which separates it from the topic in the names of its queues", group)
	}
	topics = slices.Clone(topics)
	slices.Sort(topics)
	topics = slices.Compact(topics)
	for _, t := range topics {
		if err := b.checkTopic(t); err != nil {
			return fmt.Errorf("rabbitdovela: %w", err)
		}
		if n := b.retry(group, t); len(n) > maxName {
			return fmt.Errorf("rabbitdovela: the queue name %q is too long: %d bytes, and RabbitMQ takes %d", n, len(n), maxName)
		}
	}

	var bg sync.WaitGroup
	defer bg.Wait()
	if b.s.DeadRetention > 0 {
		bg.Go(func() { b.expireLoop(ctx, topics) })
	}
	const longest = 30 * time.Second
	wait, joined := time.Second, false
	for {
		began := time.Now()
		started, err := b.session(ctx, group, topics, h)
		if ctx.Err() != nil {
			return nil
		}
		joined = joined || started
		if !joined && refused(err) {
			return fmt.Errorf("rabbitdovela: %w", err)
		}
		if started && time.Since(began) > longest {
			wait = time.Second
		}
		b.log.Warn("rabbitdovela: not consuming; connecting again", "group", group, "error", err, "retry_in", wait)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		wait = min(2*wait, longest)
	}
}

type job struct {
	group, topic string
	d            amqp.Delivery
}

// session consumes on a connection of its own until ctx ends or the
// connection, the channel or a queue is lost. Then it waits for the messages
// being processed, and leaves the others to be delivered again. started
// reports whether it got to consume.
func (b *Broker) session(ctx context.Context, group string, topics []string, h messaging.Handler) (started bool, err error) {
	conn, err := b.dial(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.CloseDeadline(time.Now().Add(5 * time.Second)) }()
	ch, err := conn.Channel()
	if err != nil {
		return false, fmt.Errorf("open a channel: %w", err)
	}
	for _, t := range topics {
		// Without its dead letters, a topic is consumed all the same.
		if err := b.prepareDead(conn, t); err != nil {
			return false, err
		}
	}
	closed := ch.NotifyClose(make(chan *amqp.Error, 1))
	canceled := ch.NotifyCancel(make(chan string, len(topics)))
	for _, t := range topics {
		if err := b.declare(ch, group, t); err != nil {
			return false, err
		}
	}
	if err := ch.Qos(b.s.Prefetch, 0, false); err != nil {
		return false, fmt.Errorf("set the prefetch: %w", err)
	}
	// Ends when the session does, for whatever reason.
	live, end := context.WithCancel(ctx)
	defer end()
	jobs := make(chan job)
	var readers, workers sync.WaitGroup
	defer workers.Wait()
	defer close(jobs)
	defer readers.Wait()
	defer end()
	for i, t := range topics {
		ds, err := ch.Consume(b.queue(group, t), strconv.Itoa(i), false, false, false, false, nil)
		if err != nil {
			_ = ch.Close()
			return false, fmt.Errorf("consume the queue %s: %w", b.queue(group, t), err)
		}
		readers.Go(func() {
			// Read to the end: the client keeps what nobody takes. The
			// messages left over are not acknowledged, so the server
			// delivers them again.
			for d := range ds {
				select {
				case <-live.Done():
					continue
				default:
				}
				select {
				case jobs <- job{group: group, topic: t, d: d}:
				case <-live.Done():
				}
			}
		})
	}
	// Messages being processed finish after ctx is canceled.
	work := context.WithoutCancel(ctx)
	for range b.s.Concurrency {
		workers.Go(func() {
			for j := range jobs {
				b.process(work, live, &j, h)
			}
		})
	}
	b.log.Info("rabbitdovela: consuming", "group", group, "topics", topics)
	select {
	case <-ctx.Done():
	case e := <-closed:
		err = errors.New("the connection was lost")
		if e != nil {
			err = e
		}
	case tag := <-canceled:
		err = errors.New("a queue was deleted")
		if i, aerr := strconv.Atoi(tag); aerr == nil && i < len(topics) {
			err = fmt.Errorf("the queue %s was deleted or lost its leader", b.queue(group, topics[i]))
		}
	}
	end()
	for i := range topics {
		// Stops the deliveries and ends the readers; a closed channel ended
		// them already.
		_ = ch.Cancel(strconv.Itoa(i), true)
	}
	return true, err
}

// deadTimeout is how long the dead letters may take to answer before they
// count as out of reach: a cluster takes up to a minute to notice that a node
// is gone, and says nothing until then.
const deadTimeout = 5 * time.Second

// prepareDead declares the dead letters of topic on a channel of its own,
// which the server closes if it cannot. It is not an error that they are out
// of reach.
func (b *Broker) prepareDead(conn *amqp.Connection, topic string) error {
	done := make(chan error, 1)
	go func() { // ends with the connection at the latest
		ch, err := conn.Channel()
		if err != nil {
			done <- fmt.Errorf("open a channel: %w", err)
			return
		}
		done <- b.declareDead(ch, topic)
		_ = ch.Close()
	}()
	late := time.NewTimer(deadTimeout)
	defer late.Stop()
	var err error
	select {
	case err = <-done:
	case <-late.C:
		err = context.DeadlineExceeded
	}
	if deadDown(err) {
		b.log.Warn("rabbitdovela: the dead letters are out of reach; consuming without them", "dead_letters", b.deadQueue(topic), "error", err)
		return nil
	}
	return err
}

// interrupted is how many deliveries past MaxAttempts a message gets when
// they end without an outcome: a process that stopped before handling it, or
// died while doing so.
const interrupted = 3

// process runs h on a message and settles it: acknowledged, waiting for
// another attempt, or among the dead letters.
func (b *Broker) process(ctx, live context.Context, j *job, h messaging.Handler) {
	if j.d.MessageId == "" {
		// Another producer left it out. The copies made from here on keep
		// this one.
		j.d.MessageId = messaging.NewID()
	}
	n := attempt(&j.d)
	if n > b.s.MaxAttempts+interrupted {
		b.bury(ctx, live, j, n, n-1, fmt.Errorf("rabbitdovela: not handled again after %d deliveries: the last ones ended without an outcome, because the process died (for this message or another handled along with it); the logs tell which", n-1))
		return
	}
	err := b.run(ctx, j, n, h)
	switch {
	case err == nil:
		b.ack(j)
	case messaging.IsPermanent(err) || n >= b.s.MaxAttempts:
		b.bury(ctx, live, j, n, n, err)
	default:
		b.later(ctx, live, j, n)
	}
}

// later delivers a message again after RetryDelay, as if it had had n
// deliveries.
func (b *Broker) later(ctx, live context.Context, j *job, n int) {
	p := again(&j.d)
	p.Headers[headerAttempt] = int64(n)
	p.Expiration = strconv.FormatInt(b.s.RetryDelay.Milliseconds(), 10)
	if b.move(ctx, live, j, b.retry(j.group, j.topic), p) == nil {
		b.ack(j)
	}
}

// run calls h, turning a panic into an ordinary failure: the message is
// retried, and goes to the dead letters like any other.
func (b *Broker) run(ctx context.Context, j *job, n int, h messaging.Handler) (err error) {
	defer func() {
		if v := recover(); v != nil {
			b.log.Error("rabbitdovela: the handler of a message panicked", "topic", j.topic, "group", j.group, "message_id", j.d.MessageId, "attempt", n, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			err = fmt.Errorf("rabbitdovela: the handler panicked: %v", v)
		}
	}()
	return h(ctx, messaging.Delivery{Message: message(j.topic, &j.d), Attempt: n})
}

func (b *Broker) ack(j *job) {
	if err := j.d.Ack(false); err != nil {
		b.log.Warn("rabbitdovela: acknowledging failed; the message will be delivered again", "topic", j.topic, "group", j.group, "message_id", j.d.MessageId, "error", err)
	}
}

// moveTimeout bounds one attempt to move a message to another queue.
const moveTimeout = 15 * time.Second

// move stores p, made from j, in queue, trying until it can: a message is
// acknowledged only once it is safe elsewhere. It fails if the session ended
// first, and then the server delivers the message again, or if the dead
// letters are out of reach (see deadDown). A crash between storing the copy
// and the acknowledgement leaves both: the consumer's inbox runs the message
// once.
func (b *Broker) move(ctx, live context.Context, j *job, queue string, p amqp.Publishing) error {
	dead, timeout := queue == b.deadQueue(j.topic), moveTimeout
	if dead {
		timeout = deadTimeout
	}
	for wait := 100 * time.Millisecond; ; wait = min(2*wait, 10*time.Second) {
		sctx, cancel := context.WithTimeout(ctx, timeout)
		err := b.send(sctx, queue, p)
		if errors.Is(err, errNoQueue) { // deleted while consuming
			err = b.withChannel(sctx, func(ch *amqp.Channel) error {
				if dead {
					return b.declareDead(ch, j.topic)
				}
				return b.declare(ch, j.group, j.topic)
			})
			if err == nil {
				err = b.send(sctx, queue, p)
			}
		}
		cancel()
		if err == nil || dead && deadDown(err) {
			return err
		}
		b.log.Warn("rabbitdovela: moving a failed message failed; trying again", "queue", queue, "topic", j.topic, "group", j.group, "message_id", j.d.MessageId, "error", err, "retry_in", wait)
		select {
		case <-live.Done():
			return err
		case <-time.After(wait):
		}
	}
}

// bury moves a message, on its n-th delivery, to the dead letters of its
// topic. attempts is how many times it was handled.
func (b *Broker) bury(ctx, live context.Context, j *job, n, attempts int, cause error) {
	p := again(&j.d)
	p.Headers[headerDeadID] = messaging.NewID()
	p.Headers[headerGroup] = j.group
	p.Headers[headerDeaths] = int64(attempts)
	p.Headers[headerError] = clip(cause.Error(), 1000)
	if err := b.move(ctx, live, j, b.deadQueue(j.topic), p); err != nil {
		if deadDown(err) && live.Err() == nil {
			// This delivery again later, rather than holding back the others
			// until then.
			b.log.Warn("rabbitdovela: the dead letters are out of reach; a failed message waits for another attempt", "dead_letters", b.deadQueue(j.topic), "group", j.group,
				"message_id", j.d.MessageId, "attempts", attempts, "cause", cause, "error", err)
			b.later(ctx, live, j, n-1)
		}
		return
	}
	b.ack(j)
	b.log.Error("rabbitdovela: message moved to the dead letters", "topic", j.topic, "dead_letters", b.deadQueue(j.topic), "group", j.group,
		"message_id", j.d.MessageId, "attempts", attempts, "error", cause)
	b.deadLettered(j.topic, j.group, attempts)
	b.trim(ctx, j.topic)
}
