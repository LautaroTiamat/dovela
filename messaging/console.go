package messaging

import (
	"context"
	"slices"

	"github.com/LautaroTiamat/dovela"
)

// DeadLetterConsole adapts q to dovela.DeadLetterAdmin, for the dead-letter
// page of the docs UI (dovela.WithDeadLetters), showing the dead letters of
// topics:
//
//	svc.Use(dovela.WithDeadLetters(messaging.DeadLetterConsole(broker, "books.sold")))
//
// Only those topics can be listed, requeued or discarded from the page.
func DeadLetterConsole(q DeadLetterQueue, topics ...string) dovela.DeadLetterAdmin {
	return console{q: q, topics: slices.Clone(topics)}
}

type console struct {
	q      DeadLetterQueue
	topics []string
}

func (c console) DeadLetterTopics(ctx context.Context) ([]dovela.DeadLetterTopic, error) {
	if len(c.topics) == 0 {
		return nil, nil
	}
	stats, err := c.q.DeadLetterStats(ctx, c.topics...)
	if err != nil {
		return nil, err
	}
	out := make([]dovela.DeadLetterTopic, len(stats))
	for i, s := range stats {
		out[i] = dovela.DeadLetterTopic{Topic: s.Topic, Count: s.Count, Oldest: s.Oldest, Limit: s.Limit}
	}
	return out, nil
}

func (c console) DeadLetterPage(ctx context.Context, topic, after string, count int) ([]dovela.DeadLetterEntry, error) {
	if !slices.Contains(c.topics, topic) {
		return nil, nil
	}
	ds, err := c.q.DeadLetters(ctx, topic, after, count)
	if err != nil {
		return nil, err
	}
	out := make([]dovela.DeadLetterEntry, len(ds))
	for i, d := range ds {
		out[i] = dovela.DeadLetterEntry{ID: d.ID, Group: d.Group, Attempts: d.Attempts, Error: d.Error,
			MessageID: d.Message.ID, Key: d.Message.Key, Time: d.Message.Time, Headers: d.Message.Headers, Payload: d.Message.Payload}
	}
	return out, nil
}

func (c console) RequeueDeadLetters(ctx context.Context, topic string, ids ...string) (int, error) {
	if !slices.Contains(c.topics, topic) {
		return 0, nil
	}
	return c.q.Requeue(ctx, topic, ids...)
}

func (c console) DiscardDeadLetters(ctx context.Context, topic string, ids ...string) (int, error) {
	if !slices.Contains(c.topics, topic) {
		return 0, nil
	}
	return c.q.Discard(ctx, topic, ids...)
}
