package streams

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/LautaroTiamat/dovela/messaging"
)

// forGroup is the field of an entry that Requeue sends back to one consumer
// group: the other groups of the topic acknowledge it without delivering it.
const forGroup = "for_group"

// requeueBatch is how many dead letters one script call requeues.
const requeueBatch = 100

var (
	_ messaging.DeadLetterQueue = (*Broker)(nil)
	_ messaging.HookedBroker    = (*Broker)(nil)
)

// AddHooks implements messaging.HookedBroker. Add hooks before Subscribe.
func (s *Broker) AddHooks(h messaging.BrokerHooks) {
	s.hooksMu.Lock()
	defer s.hooksMu.Unlock()
	hooks := append(append([]messaging.BrokerHooks(nil), s.loadHooks()...), h)
	s.hooks.Store(&hooks)
}

func (s *Broker) loadHooks() []messaging.BrokerHooks {
	if h := s.hooks.Load(); h != nil {
		return *h
	}
	return nil
}

func (s *Broker) deadLettered(topic, group string, attempts int) {
	for _, h := range s.loadHooks() {
		if h.DeadLettered != nil {
			h.DeadLettered(topic, group, attempts)
		}
	}
}

func (s *Broker) removed(topic, reason string, n int64) {
	if n <= 0 {
		return
	}
	for _, h := range s.loadHooks() {
		if h.DeadLettersRemoved != nil {
			h.DeadLettersRemoved(topic, reason, n)
		}
	}
}

// DeadLetters implements messaging.DeadLetterQueue. It reads with XRANGE,
// which the ACL user of the broker needs on the dead-letter streams (Prefix
// + "dead:*").
func (s *Broker) DeadLetters(ctx context.Context, topic, after string, count int) ([]messaging.DeadLetter, error) {
	if count < 1 {
		return nil, errors.New("redisdovela: DeadLetters needs a count")
	}
	start := "-"
	if after != "" {
		if !entryID(after) {
			if len(after) > 100 {
				after = after[:100] + "…"
			}
			return nil, fmt.Errorf("redisdovela: %q is not a dead letter ID", after)
		}
		start = "(" + after
	}
	entries, err := s.c.XRangeN(ctx, s.dead(topic), start, "+", int64(count)).Result()
	if err != nil {
		return nil, fmt.Errorf("redisdovela: read the dead letters of %s: %w", topic, err)
	}
	out := make([]messaging.DeadLetter, 0, len(entries))
	for _, e := range entries {
		str := func(k string) string { v, _ := e.Values[k].(string); return v }
		d := messaging.DeadLetter{ID: e.ID, Group: str("group"), Error: str("error")}
		d.Attempts, _ = strconv.Atoi(str("attempts"))
		// Headers that cannot be read are what sent some messages here: the
		// rest of the message is still worth showing.
		m, _ := delivery(topic, e, 0)
		d.Message = m.Message
		if str("id") == "" {
			// Published without an ID: the one delivery made up names the
			// original entry.
			d.Message.ID = topic + "/" + str("entry")
		}
		out = append(out, d)
	}
	return out, nil
}

// requeue moves dead letters back to their topic stream, each for its group
// only and in one atomic step: two calls for the same dead letter requeue it
// once. It drops the fields deadLetter added (group, entry, attempts, error)
// and the for_group of an earlier requeue, and gives a message published
// without an ID the one its deliveries had (topic/entry), so an Inbox still
// sees the same message. KEYS: dead-letter stream, topic stream; ARGV:
// MaxLen, topic, then the dead letter IDs. It returns how many it moved.
var requeue = redis.NewScript(`
-- Deletes nothing: without the permission to delete, fail before sending a
-- message that would stay among the dead letters too.
redis.call('XDEL', KEYS[1], '0-0')
local moved = 0
for a = 3, #ARGV do
  local e = redis.call('XRANGE', KEYS[1], ARGV[a], ARGV[a])
  if #e > 0 then
    local f, out, group, entry, id = e[1][2], {}, nil, nil, false
    for i = 1, #f, 2 do
      local k = f[i]
      if k == 'group' then group = f[i + 1]
      elseif k == 'entry' then entry = f[i + 1]
      elseif k ~= 'attempts' and k ~= 'error' and k ~= 'for_group' then
        if k == 'id' and f[i + 1] ~= '' then id = true end
        out[#out + 1] = k
        out[#out + 1] = f[i + 1]
      end
    end
    if not id and entry then
      out[#out + 1] = 'id'
      out[#out + 1] = ARGV[2] .. '/' .. entry
    end
    if group then
      out[#out + 1] = 'for_group'
      out[#out + 1] = group
    end
    redis.call('XADD', KEYS[2], 'MAXLEN', '~', ARGV[1], '*', unpack(out))
    redis.call('XDEL', KEYS[1], ARGV[a])
    moved = moved + 1
  end
end
return moved
`)

// Requeue implements messaging.DeadLetterQueue: each dead letter becomes a
// new entry of the topic stream that only the group that gave up on it
// delivers; the other groups acknowledge it. Fix the cause first: a message
// that fails again comes back to the dead letters, with a new ID.
//
// It runs a script with XRANGE and XDEL on the dead-letter stream and XADD
// on the topic stream, for up to 100 dead letters per round trip.
func (s *Broker) Requeue(ctx context.Context, topic string, ids ...string) (int, error) {
	if err := entryIDs(ids); err != nil {
		return 0, err
	}
	n := 0
	defer func() { s.removed(topic, messaging.RemovedRequeued, int64(n)) }()
	for batch := range slices.Chunk(ids, requeueBatch) {
		args := make([]any, 0, len(batch)+2)
		args = append(args, s.s.MaxLen, topic)
		for _, id := range batch {
			args = append(args, id)
		}
		r, err := requeue.Run(ctx, s.c, []string{s.dead(topic), s.stream(topic)}, args...).Int()
		if err != nil {
			return n, fmt.Errorf("redisdovela: requeue dead letters of %s: %w", topic, err)
		}
		n += r
	}
	return n, nil
}

// Discard implements messaging.DeadLetterQueue. It runs XDEL on the
// dead-letter stream.
func (s *Broker) Discard(ctx context.Context, topic string, ids ...string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	if err := entryIDs(ids); err != nil {
		return 0, err
	}
	n, err := s.c.XDel(ctx, s.dead(topic), ids...).Result()
	if err != nil {
		return 0, fmt.Errorf("redisdovela: discard dead letters of %s: %w", topic, err)
	}
	s.removed(topic, messaging.RemovedDiscarded, n)
	return int(n), nil
}

// DeadLetterStats implements messaging.DeadLetterQueue, in one round trip.
// It runs XLEN and XRANGE (one entry) on the dead-letter streams. Each
// replica sees the same streams: aggregate a metric of several replicas with
// max, not sum.
func (s *Broker) DeadLetterStats(ctx context.Context, topics ...string) ([]messaging.DeadLetterStats, error) {
	if len(topics) == 0 {
		return nil, nil
	}
	lens := make([]*redis.IntCmd, len(topics))
	firsts := make([]*redis.XMessageSliceCmd, len(topics))
	_, err := s.c.Pipelined(ctx, func(p redis.Pipeliner) error {
		for i, t := range topics {
			lens[i] = p.XLen(ctx, s.dead(t))
			firsts[i] = p.XRangeN(ctx, s.dead(t), "-", "+", 1)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("redisdovela: read the dead letter stats: %w", err)
	}
	out := make([]messaging.DeadLetterStats, len(topics))
	for i, t := range topics {
		out[i] = messaging.DeadLetterStats{Topic: t, Count: lens[i].Val(), Limit: s.s.DeadMaxLen}
		if e := firsts[i].Val(); len(e) > 0 {
			out[i].Oldest = entryTime(e[0].ID)
		}
	}
	return out, nil
}

// expireLoop deletes the dead letters of topics older than DeadRetention,
// at once and then every tenth of it (at most every minute), until ctx ends.
func (s *Broker) expireLoop(ctx context.Context, topics []string) {
	every := min(max(s.s.DeadRetention/10, time.Second), time.Minute)
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		for _, t := range topics {
			if err := s.expire(ctx, t); err != nil && ctx.Err() == nil {
				s.log.Warn("redisdovela: deleting expired dead letters failed", "dead_letters", s.dead(t), "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// expire deletes the dead letters of topic older than DeadRetention, with
// XTRIM MINID.
func (s *Broker) expire(ctx context.Context, topic string) error {
	cutoff := time.Now().Add(-s.s.DeadRetention).UnixMilli()
	n, err := s.c.XTrimMinID(ctx, s.dead(topic), strconv.FormatInt(cutoff, 10)).Result()
	if err != nil {
		return err
	}
	if n > 0 {
		s.log.Info("redisdovela: expired dead letters deleted", "dead_letters", s.dead(topic), "deleted", n, "retention", s.s.DeadRetention.String())
		s.removed(topic, messaging.RemovedExpired, n)
	}
	return nil
}

// entryTime is when the entry with the ID id was added: its milliseconds.
func entryTime(id string) time.Time {
	ms, _, _ := strings.Cut(id, "-")
	n, err := strconv.ParseInt(ms, 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.UnixMilli(n).UTC()
}

// entryID reports whether id is a full stream entry ID: milliseconds, a dash
// and a sequence number.
func entryID(id string) bool {
	ms, seq, ok := strings.Cut(id, "-")
	_, err1 := strconv.ParseUint(ms, 10, 64)
	_, err2 := strconv.ParseUint(seq, 10, 64)
	return ok && err1 == nil && err2 == nil
}

func entryIDs(ids []string) error {
	for _, id := range ids {
		if !entryID(id) {
			return fmt.Errorf("redisdovela: %q is not a dead letter ID", id)
		}
	}
	return nil
}
