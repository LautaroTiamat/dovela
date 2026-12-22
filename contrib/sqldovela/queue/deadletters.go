package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela/internal/dialect"
	"github.com/LautaroTiamat/dovela/messaging"
)

// AddHooks implements messaging.HookedBroker.
func (q *Queue) AddHooks(h messaging.BrokerHooks) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.hooks = append(slices.Clip(q.hooks), h)
}

func (q *Queue) hooked() []messaging.BrokerHooks {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.hooks
}

// removed tells the hooks of n dead letters that are no longer there.
func (q *Queue) removed(topic, reason string, n int) {
	if n == 0 {
		return
	}
	for _, h := range q.hooked() {
		if h.DeadLettersRemoved != nil {
			h.DeadLettersRemoved(topic, reason, int64(n))
		}
	}
}

// isDead is the condition of a dead letter, in the terms of the index, and dead
// the one of those of a topic.
var (
	isDead = `available_ms = ` + strconv.FormatInt(never, 10) + ` AND failed_ms IS NOT NULL`
	dead   = `topic = ? AND ` + isDead
)

// DeadLetters implements messaging.DeadLetterQueue, in the order in which the
// jobs were published.
func (q *Queue) DeadLetters(ctx context.Context, topic, after string, count int) ([]messaging.DeadLetter, error) {
	from := int64(0)
	if after != "" {
		var err error
		if from, err = strconv.ParseInt(after, 10, 64); err != nil {
			return nil, fmt.Errorf("queue: %q is not the ID of a dead letter", after)
		}
	}
	if count <= 0 {
		return nil, nil
	}
	rows, err := q.conn(ctx).QueryContext(ctx, q.q(q.limited(`seq, id, msg_key, payload, headers, created_ms, attempts, last_error, failed_by FROM `+q.table+` WHERE `+dead+` AND seq > ? ORDER BY seq`, count)), topic, from)
	if err != nil {
		return nil, fmt.Errorf("queue: dead letters: %w", err)
	}
	defer rows.Close()
	var out []messaging.DeadLetter
	for rows.Next() {
		var seq, created int64
		var headers string
		var cause, by sql.NullString
		l := messaging.DeadLetter{Message: messaging.Message{Topic: topic}}
		if err := rows.Scan(&seq, &l.Message.ID, &l.Message.Key, &l.Message.Payload, &headers, &created, &l.Attempts, &cause, &by); err != nil {
			return nil, fmt.Errorf("queue: dead letters: %w", err)
		}
		l.ID, l.Error, l.Group = strconv.FormatInt(seq, 10), cause.String, by.String
		l.Message.Time = time.UnixMilli(created).UTC()
		if headers != "{}" {
			_ = json.Unmarshal([]byte(headers), &l.Message.Headers) // if they are unreadable, its error says so
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("queue: dead letters: %w", err)
	}
	return out, nil
}

// each calls fn with the seqs that ids name, in batches, and adds up what it
// returns.
func each(ids []string, fn func(seqs []any) (int, error)) (int, error) {
	seqs := make([]any, 0, len(ids))
	for _, id := range ids {
		if n, err := strconv.ParseInt(id, 10, 64); err == nil {
			seqs = append(seqs, n)
		}
	}
	total := 0
	for batch := range slices.Chunk(seqs, maxKeys) {
		n, err := fn(batch)
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// Requeue implements messaging.DeadLetterQueue: the jobs run again as soon as
// possible, with all their attempts.
func (q *Queue) Requeue(ctx context.Context, topic string, ids ...string) (int, error) {
	n, err := each(ids, func(seqs []any) (int, error) {
		return q.update(ctx, seqs, `available_ms = ?, attempts = 0, failed_ms = NULL, failed_by = NULL`, []any{time.Now().UnixMilli()}, dead, topic)
	})
	q.removed(topic, messaging.RemovedRequeued, n)
	if n > 0 {
		q.wake([]messaging.Message{{Topic: topic}})
	}
	if err != nil {
		return n, fmt.Errorf("queue: requeue: %w", err)
	}
	return n, nil
}

// Discard implements messaging.DeadLetterQueue.
func (q *Queue) Discard(ctx context.Context, topic string, ids ...string) (int, error) {
	n, err := each(ids, func(seqs []any) (int, error) { return q.remove(ctx, seqs, dead, topic) })
	q.removed(topic, messaging.RemovedDiscarded, n)
	if err != nil {
		return n, fmt.Errorf("queue: discard: %w", err)
	}
	return n, nil
}

// DeadLetterStats implements messaging.DeadLetterQueue. The queue has no
// limit of dead letters.
func (q *Queue) DeadLetterStats(ctx context.Context, topics ...string) ([]messaging.DeadLetterStats, error) {
	out := make([]messaging.DeadLetterStats, len(topics))
	for i, t := range topics {
		out[i].Topic = t
	}
	for batch := range slices.Chunk(out, maxKeys) {
		if err := q.stats(ctx, batch); err != nil {
			return nil, fmt.Errorf("queue: dead letters: %w", err)
		}
	}
	return out, nil
}

func (q *Queue) stats(ctx context.Context, sts []messaging.DeadLetterStats) error {
	topics := make([]any, len(sts))
	for i, s := range sts {
		topics[i] = s.Topic
	}
	rows, err := q.conn(ctx).QueryContext(ctx, q.q(`SELECT topic, COUNT(*), MIN(failed_ms) FROM `+q.table+` WHERE topic IN (`+dialect.Marks(len(topics))+`) AND `+isDead+` GROUP BY topic`), topics...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var topic string
		var n, oldest int64
		if err := rows.Scan(&topic, &n, &oldest); err != nil {
			return err
		}
		for i := range sts {
			if sts[i].Topic == topic {
				sts[i].Count, sts[i].Oldest = n, time.UnixMilli(oldest).UTC()
			}
		}
	}
	return rows.Err()
}

// expire deletes the dead letters of topic older than before.
func (q *Queue) expire(ctx context.Context, topic string, before time.Time) (int, error) {
	total := 0
	for {
		seqs, err := q.seqs(ctx, q.q(q.limited(`seq FROM `+q.table+` WHERE `+dead+` AND failed_ms < ?`, maxKeys)), topic, before.UnixMilli())
		if err != nil || len(seqs) == 0 {
			return total, err
		}
		n, err := q.remove(ctx, seqs, dead+` AND failed_ms < ?`, topic, before.UnixMilli())
		total += n
		if err != nil || len(seqs) < maxKeys {
			return total, err
		}
	}
}
