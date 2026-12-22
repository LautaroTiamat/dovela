package messaging

import (
	"context"
	"testing"
	"time"
)

// memDLQ is a DeadLetterQueue in memory.
type memDLQ struct{ requeued, discarded []string }

func (q *memDLQ) DeadLetters(_ context.Context, topic, after string, count int) ([]DeadLetter, error) {
	return []DeadLetter{{ID: "1-0", Group: "g", Attempts: 3, Error: "e", Message: Message{ID: "m", Topic: topic, Key: "k", Payload: []byte("{}"), Headers: map[string]string{"h": "v"}, Time: time.Unix(1, 0)}}}, nil
}
func (q *memDLQ) Requeue(_ context.Context, _ string, ids ...string) (int, error) {
	q.requeued = append(q.requeued, ids...)
	return len(ids), nil
}
func (q *memDLQ) Discard(_ context.Context, _ string, ids ...string) (int, error) {
	q.discarded = append(q.discarded, ids...)
	return len(ids), nil
}
func (q *memDLQ) DeadLetterStats(_ context.Context, topics ...string) ([]DeadLetterStats, error) {
	out := make([]DeadLetterStats, len(topics))
	for i, t := range topics {
		out[i] = DeadLetterStats{Topic: t, Count: int64(i + 1), Limit: 10}
	}
	return out, nil
}

func TestDeadLetterConsole(t *testing.T) {
	q := &memDLQ{}
	c := DeadLetterConsole(q, "a", "b")
	ctx := t.Context()
	ts, err := c.DeadLetterTopics(ctx)
	if err != nil || len(ts) != 2 || ts[1].Topic != "b" || ts[1].Count != 2 || ts[1].Limit != 10 {
		t.Fatalf("%+v %v", ts, err)
	}
	es, err := c.DeadLetterPage(ctx, "a", "", 10)
	if err != nil || len(es) != 1 || es[0].MessageID != "m" || es[0].Group != "g" || es[0].Headers["h"] != "v" || es[0].Key != "k" || !es[0].Time.Equal(time.Unix(1, 0)) {
		t.Fatalf("%+v %v", es, err)
	}
	// Only the topics given: others are not read nor changed.
	if es, _ := c.DeadLetterPage(ctx, "other", "", 10); es != nil {
		t.Fatal("listed another topic")
	}
	if n, _ := c.RequeueDeadLetters(ctx, "other", "1-0"); n != 0 || q.requeued != nil {
		t.Fatal("requeued another topic")
	}
	if n, _ := c.DiscardDeadLetters(ctx, "other", "1-0"); n != 0 || q.discarded != nil {
		t.Fatal("discarded another topic")
	}
	if n, _ := c.RequeueDeadLetters(ctx, "a", "1-0"); n != 1 {
		t.Fatal("requeue")
	}
	if n, _ := c.DiscardDeadLetters(ctx, "b", "1-1"); n != 1 {
		t.Fatal("discard")
	}
	if ts, err := DeadLetterConsole(q).DeadLetterTopics(ctx); ts != nil || err != nil {
		t.Fatal("no topics")
	}
}
