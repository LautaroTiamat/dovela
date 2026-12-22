package kafkadovela

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/LautaroTiamat/dovela/messaging"
)

// whose says what a failure to store a message is about.
type whose int

const (
	theServer  whose = iota // an outage: nothing to do with the message
	theAccount              // a missing permission
	theTopic                // a topic that does not exist or cannot be made
	theMessage              // no attempt will ever store it
)

func blame(err error) whose {
	is := func(errs ...error) bool {
		for _, e := range errs {
			if errors.Is(err, e) {
				return true
			}
		}
		return false
	}
	switch {
	case is(kerr.MessageTooLarge, kerr.RecordListTooLarge, kerr.InvalidRecord, kerr.InvalidTimestamp, kerr.CorruptMessage):
		return theMessage
	case is(kerr.UnknownTopicOrPartition, kerr.UnknownTopicID, errMissing, kerr.PolicyViolation, kerr.InvalidTopicException,
		kerr.InvalidReplicationFactor, kerr.InvalidPartitions, kerr.InvalidConfig):
		return theTopic
	case is(kerr.TopicAuthorizationFailed, kerr.ClusterAuthorizationFailed):
		return theAccount
	}
	return theServer
}

// spread sends the messages with a key to the partition Kafka's own clients
// choose, and the others to each partition in turn: filling one batch after
// another, as the clients do, would give a few messages all to one replica.
type spread struct{}

func (spread) ForTopic(t string) kgo.TopicPartitioner {
	return &spreadTopic{keys: kgo.StickyKeyPartitioner(nil).ForTopic(t), next: rand.Int()}
}

type spreadTopic struct {
	keys kgo.TopicPartitioner
	next int
}

func (s *spreadTopic) RequiresConsistency(r *kgo.Record) bool { return r.Key != nil }

func (s *spreadTopic) Partition(r *kgo.Record, n int) int {
	if r.Key != nil {
		return s.keys.Partition(r, n)
	}
	s.next = (s.next + 1) % n
	return s.next
}

// Publish implements messaging.Publisher: it returns once every in-sync
// replica of Kafka has every message. A message that cannot travel (without a
// topic, with a reserved header, larger than the cluster takes) is refused
// permanently, and one whose topic does not exist and cannot be created is
// refused for now. The error is then a *messaging.PublishError that names
// them. A failure of the cluster or the connection (unreachable, too few
// replicas, without permission) fails the whole call instead, even if some
// messages went through: the messages are not to blame, and publishing them
// again is safe.
func (b *Broker) Publish(ctx context.Context, msgs ...messaging.Message) error {
	failed := map[int]error{}
	topics := map[string]error{} // what ensure said, by Kafka topic
	index := make(map[*kgo.Record]int, len(msgs))
	recs := make([]*kgo.Record, 0, len(msgs))
	denied := 0
	// fail records why message i was refused, or returns an error that is not
	// about it.
	fail := func(i int, err error) error {
		err = fmt.Errorf("kafkadovela: publish: %w", err)
		switch blame(err) {
		case theServer:
			return err
		case theMessage:
			err = messaging.Permanent(err)
		case theAccount:
			denied++
		}
		failed[i] = err
		return nil
	}
	for i, m := range msgs {
		err := b.checkTopic(m.Topic)
		var r *kgo.Record
		if err == nil {
			r, err = record(b.events(m.Topic), m)
		}
		if err != nil {
			failed[i] = messaging.Permanent(fmt.Errorf("kafkadovela: publish: %w", err))
			continue
		}
		terr, asked := topics[r.Topic]
		if !asked {
			terr = b.ensure(ctx, r.Topic, kindEvents)
			topics[r.Topic] = terr
		}
		if terr != nil {
			if err := fail(i, terr); err != nil {
				return err
			}
			continue
		}
		index[r] = i
		recs = append(recs, r)
	}
	refused, err := produceFitting(ctx, b.pub, recs)
	if err != nil {
		return fmt.Errorf("kafkadovela: publish: %w", err)
	}
	for r, err := range refused {
		if blame(err) == theTopic {
			b.deleted(b.pub, r.Topic)
		}
		if err := fail(index[r], err); err != nil {
			return err
		}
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

// produceFitting is produce for records that Kafka may refuse together: its
// max.message.bytes limits the whole batch, and one record it does not take
// spoils the others. The ones it refuses go again in halves, in order, until
// only those that fail alone are left.
func produceFitting(ctx context.Context, cl *kgo.Client, recs []*kgo.Record) (map[*kgo.Record]error, error) {
	failed, err := produce(ctx, cl, recs)
	if err != nil || len(recs) < 2 {
		return failed, err
	}
	var again []*kgo.Record
	for _, r := range recs {
		if e := failed[r]; e != nil && blame(e) == theMessage {
			again = append(again, r)
			delete(failed, r)
		}
	}
	half := len(again) - len(again)/2
	for _, part := range [][]*kgo.Record{again[:half], again[half:]} {
		if len(part) == 0 {
			continue
		}
		more, err := produceFitting(ctx, cl, part)
		if err != nil {
			return nil, err
		}
		maps.Copy(failed, more)
	}
	return failed, nil
}

// produce stores recs and returns the ones that failed. It fails when ctx
// ends first: the client holds on to a record that is on its way to a server
// that does not answer.
func produce(ctx context.Context, cl *kgo.Client, recs []*kgo.Record) (map[*kgo.Record]error, error) {
	if len(recs) == 0 {
		return nil, nil
	}
	done := make(chan map[*kgo.Record]error, 1)
	go func() {
		failed := map[*kgo.Record]error{}
		for _, res := range cl.ProduceSync(ctx, recs...) {
			if res.Err != nil {
				failed[res.Record] = res.Err
			}
		}
		done <- failed
	}()
	select {
	case failed := <-done:
		return failed, nil
	case <-ctx.Done():
	}
	select { // most often it says which ones got there
	case failed := <-done:
		return failed, nil
	case <-time.After(50 * time.Millisecond):
		return nil, ctx.Err()
	}
}

// deleted makes cl and the next call look for a Kafka topic again: it was
// deleted, and the client does not take one made again with the same name for
// the same.
func (b *Broker) deleted(cl *kgo.Client, name string) {
	b.known.Delete(name)
	cl.PurgeTopicsFromClient(name)
}

// send stores r in a topic of this package, created if it is missing.
func (b *Broker) send(ctx context.Context, r *kgo.Record, k kind) error {
	if err := b.ensure(ctx, r.Topic, k); err != nil {
		return err
	}
	failed, err := produce(ctx, b.inner, []*kgo.Record{r})
	if err == nil {
		err = failed[r]
	}
	if err != nil && blame(err) == theTopic {
		b.deleted(b.inner, r.Topic)
	}
	return err
}
