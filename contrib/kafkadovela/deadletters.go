package kafkadovela

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"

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

// entry is a dead letter, without its content.
type entry struct {
	id     string
	offset int64
}

// deadIndex knows which dead letters a topic has and where they are. Kafka
// only adds records, so it reads the ones added since the last time: a dead
// letter, or its ID without a value, which deletes it.
type deadIndex struct {
	mu   chan struct{} // a mutex that gives up with a context
	id   [16]byte      // of the Kafka topic; zero while it does not exist
	node int32         // the broker that leads it
	next int64         // the first offset not read
	read time.Time     // when it was last up to date, or began to read
	live []entry       // ordered by ID, so by age

	trimming, again atomic.Bool // see trimSoon
}

// forget is how long an index may go without reading. Compaction removes the
// record that deleted a dead letter after a day (delete.retention.ms): an
// index that missed it would keep the dead letter.
const forget = 6 * time.Hour

func (b *Broker) index(topic string) *deadIndex {
	b.deadMu.Lock()
	defer b.deadMu.Unlock()
	x := b.dead[topic]
	if x == nil {
		x = &deadIndex{mu: make(chan struct{}, 1)}
		b.dead[topic] = x
	}
	return x
}

func (x *deadIndex) lock(ctx context.Context) (unlock func(), err error) {
	select {
	case x.mu <- struct{}{}:
		return func() { <-x.mu }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for another operation on the dead letters: %w", ctx.Err())
	}
}

// refresh brings x up to date. With settled, it also waits until no
// transaction on the dead letters is under way. The caller holds x.mu.
func (b *Broker) refresh(ctx context.Context, topic string, x *deadIndex, settled bool) error {
	for wait := 50 * time.Millisecond; ; wait = min(2*wait, time.Second) {
		err := b.refreshOnce(ctx, topic, x, settled)
		if err == nil || !kerr.IsRetriable(err) {
			return err
		}
		select { // a leader that moves, most likely
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
	}
}

func (b *Broker) refreshOnce(ctx context.Context, topic string, x *deadIndex, settled bool) error {
	name := b.deadTopic(topic)
	md, err := b.adm.Metadata(ctx, name)
	if err != nil {
		return err
	}
	t, ok := md.Topics[name]
	if !ok || errors.Is(t.Err, kerr.UnknownTopicOrPartition) {
		x.id, x.next, x.live = [16]byte{}, 0, nil // nothing ever failed
		return nil
	}
	if t.Err != nil {
		return t.Err
	}
	if len(t.Partitions) != 1 {
		return fmt.Errorf("the Kafka topic %s has %d partitions, and the dead letters need exactly one", name, len(t.Partitions))
	}
	if p := t.Partitions[0]; p.Err != nil || p.Leader < 0 {
		return kerr.LeaderNotAvailable
	}
	x.node = t.Partitions[0].Leader
	if x.id != t.ID || time.Since(x.read) > forget {
		// The time now, so that a call without time to read them all leaves
		// the next one closer to the end.
		x.id, x.next, x.live, x.read = t.ID, 0, nil, time.Now()
	}

	gone := map[string]int64{} // the offset that deleted each one
	grown := len(x.live)
	defer func() { // also what was read before a failure
		byID := func(a, b entry) int { return strings.Compare(a.id, b.id) }
		if len(x.live) > grown && !slices.IsSortedFunc(x.live, byID) {
			slices.SortStableFunc(x.live, byID)
		}
		if len(gone) > 0 {
			x.live = slices.DeleteFunc(x.live, func(e entry) bool { at, ok := gone[e.id]; return ok && e.offset < at })
		}
		// One stored again, because the answer to the first time was lost,
		// is there twice: the last one is the one compaction keeps.
		keep := x.live[:0]
		for i, e := range x.live {
			if i+1 == len(x.live) || x.live[i+1].id != e.id {
				keep = append(keep, e)
			}
		}
		clear(x.live[len(keep):])
		x.live = keep
	}()
	for {
		f, err := b.fetch(ctx, name, x, x.next, 8<<20)
		if errors.Is(err, kerr.OffsetOutOfRange) {
			starts, serr := b.adm.ListStartOffsets(ctx, name)
			if serr == nil {
				serr = starts.Error()
			}
			if serr != nil {
				return serr
			}
			o, _ := starts.Lookup(name, 0)
			if o.Offset <= x.next {
				// The log is shorter than it was: it lost records.
				x.next, x.live, gone, grown = 0, nil, map[string]int64{}, 0
				if o.Offset < 0 {
					return kerr.LeaderNotAvailable
				}
			}
			x.next = o.Offset
			x.live = slices.DeleteFunc(x.live, func(e entry) bool { return e.offset < o.Offset })
			grown = min(grown, len(x.live))
			continue
		}
		if err != nil {
			return err
		}
		for _, r := range f.records {
			switch id := string(r.Key); {
			case !validID(id): // put there by something else
			case r.Value == nil:
				gone[id] = r.Offset
			default:
				x.live = append(x.live, entry{id, r.Offset})
			}
		}
		x.next = max(x.next, f.next)
		if x.next >= f.stable && (!settled || f.stable >= f.end) {
			x.read = time.Now()
			return nil
		}
		if len(f.records) == 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
}

// fetched is the answer to a fetch.
type fetched struct {
	records []*kgo.Record
	next    int64 // where the next fetch starts
	stable  int64 // everything before it is committed
	end     int64
}

// fetch reads the dead letters of the Kafka topic name from offset on.
func (b *Broker) fetch(ctx context.Context, name string, x *deadIndex, offset int64, size int32) (fetched, error) {
	req := kmsg.NewPtrFetchRequest()
	req.MaxWaitMillis, req.MinBytes, req.MaxBytes = 0, 0, size
	req.IsolationLevel = 1 // committed
	rt := kmsg.NewFetchRequestTopic()
	rt.Topic, rt.TopicID = name, x.id
	rp := kmsg.NewFetchRequestTopicPartition()
	rp.FetchOffset, rp.PartitionMaxBytes = offset, size
	rt.Partitions = append(rt.Partitions, rp)
	req.Topics = append(req.Topics, rt)
	got, err := b.inner.Broker(int(x.node)).RetriableRequest(ctx, req)
	if err != nil {
		return fetched{}, err
	}
	resp, ok := got.(*kmsg.FetchResponse)
	if !ok {
		return fetched{}, errors.New("unexpected answer to a fetch")
	}
	if err := kerr.ErrorForCode(resp.ErrorCode); err != nil {
		return fetched{}, err
	}
	if len(resp.Topics) != 1 || len(resp.Topics[0].Partitions) != 1 {
		return fetched{}, kerr.UnknownTopicOrPartition
	}
	p := &resp.Topics[0].Partitions[0]
	if err := kerr.ErrorForCode(p.ErrorCode); err != nil {
		return fetched{}, err
	}
	f, next := kgo.ProcessFetchPartition(kgo.ProcessFetchPartitionOpts{Offset: offset, IsolationLevel: kgo.ReadCommitted(), Topic: name}, p, kgo.DefaultDecompressor(), nil)
	if f.Err != nil {
		return fetched{}, f.Err
	}
	return fetched{records: f.Records, next: max(next, offset), stable: p.LastStableOffset, end: p.HighWatermark}, nil
}

// load reads the content of some dead letters, by ID. It stops after the one
// that reaches limit bytes (0 for no limit).
func (b *Broker) load(ctx context.Context, topic string, x *deadIndex, es []entry, limit int) (map[string]*kgo.Record, error) {
	es = slices.Clone(es)
	slices.SortFunc(es, func(a, b entry) int { return int(a.offset - b.offset) })
	out := make(map[string]*kgo.Record, len(es))
	at, size := int64(0), 0
	for i := 0; i < len(es); {
		at = max(at, es[i].offset) // skips what is in between, if much
		f, err := b.fetch(ctx, b.deadTopic(topic), x, at, 1<<20)
		if err != nil {
			return nil, err
		}
		for _, r := range f.records {
			for i < len(es) && es[i].offset < r.Offset {
				i++ // compacted away: someone deleted it since
			}
			if i < len(es) && es[i].offset == r.Offset {
				r.Value = slices.Clone(r.Value) // it shares memory with the whole fetch
				out[es[i].id] = r
				i++
				if size += len(r.Value); limit > 0 && size >= limit {
					return out, nil
				}
			}
		}
		if f.next <= at && len(f.records) == 0 {
			break // the end: nothing left to find
		}
		at = f.next
		for i < len(es) && es[i].offset < at {
			i++
		}
	}
	return out, nil
}

// DeadLetters implements messaging.DeadLetterQueue. Any page takes the same
// time. The first call for a topic reads all of its dead letters, to know
// which ones are still there.
func (b *Broker) DeadLetters(ctx context.Context, topic, after string, count int) ([]messaging.DeadLetter, error) {
	if count < 1 {
		return nil, errors.New("kafkadovela: DeadLetters needs a count")
	}
	if after != "" && !validID(after) {
		return nil, fmt.Errorf("kafkadovela: %q is not a dead letter ID", clip(after, 100))
	}
	if err := b.checkTopic(topic); err != nil {
		return nil, fmt.Errorf("kafkadovela: %w", err)
	}
	failed := func(err error) error {
		return fmt.Errorf("kafkadovela: read the dead letters of %s: %w", topic, err)
	}
	x := b.index(topic)
	unlock, err := x.lock(ctx)
	if err != nil {
		return nil, failed(err)
	}
	defer unlock()
	if err := b.refresh(ctx, topic, x, false); err != nil {
		return nil, failed(err)
	}
	from, found := slices.BinarySearchFunc(x.live, after, func(e entry, id string) int { return strings.Compare(e.id, id) })
	if found {
		from++
	}
	page := x.live[from:min(len(x.live), from+min(count, len(x.live)))]
	recs, err := b.load(ctx, topic, x, page, 0)
	if err != nil {
		return nil, failed(err)
	}
	out := make([]messaging.DeadLetter, 0, len(page))
	for _, e := range page {
		r := recs[e.id]
		if r == nil {
			continue
		}
		l := messaging.DeadLetter{ID: e.id, Attempts: getCount(r, headerDeaths), Message: message(topic, r)}
		l.Message.Key, _ = get(r, headerKey)
		l.Group, _ = get(r, headerGroup)
		l.Error, _ = get(r, headerError)
		out = append(out, l)
	}
	return out, nil
}

// takeBatch is how many dead letters leave in one transaction, and takeBytes
// about how much content, which is in memory meanwhile.
const (
	takeBatch = 500
	takeBytes = 32 << 20
)

// take removes the dead letters of topic that pick chooses, oldest first, and
// with requeue sends each one back to its group, all in one transaction (of
// takeBatch at most). It returns how many.
//
// Every replica uses the same transactional ID for a topic: starting with it
// ends the transaction another replica has under way. So what take sees after
// starting stays true until it commits, or the commit fails and it begins
// again: a dead letter never leaves twice.
func (b *Broker) take(ctx context.Context, topic string, requeue bool, pick func([]entry) []entry) (n int, err error) {
	x := b.index(topic)
	unlock, err := x.lock(ctx)
	if err != nil {
		return 0, err
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for try := 0; ; {
		// Without a transaction if there is nothing to do.
		if err := b.refresh(ctx, topic, x, false); err != nil {
			return n, err
		}
		if len(pick(x.live)) == 0 {
			return n, nil
		}
		k, err := b.takeOnce(ctx, topic, x, requeue, pick)
		n += k
		switch {
		case err == nil:
			try = 0
			continue
		case !interfered(err) || ctx.Err() != nil || try >= 30:
			return n, err
		}
		// Another replica was at it. A random wait, or they would go on
		// interrupting each other.
		try++
		select {
		case <-ctx.Done():
			return n, ctx.Err()
		case <-time.After(rand.N(time.Duration(min(try, 10)) * 40 * time.Millisecond)):
		}
	}
}

func (b *Broker) takeOnce(ctx context.Context, topic string, x *deadIndex, requeue bool, pick func([]entry) []entry) (int, error) {
	name := b.deadTopic(topic)
	cl, err := b.client(kgo.TransactionalID(name), kgo.TransactionTimeout(30*time.Second), kgo.ProducerBatchMaxBytes(innerMaxBytes))
	if err != nil {
		return 0, err
	}
	defer cl.Close()
	if _, _, err := cl.ProducerID(ctx); err != nil {
		return 0, fmt.Errorf("start a transaction: %w", err)
	}
	if err := b.refresh(ctx, topic, x, true); err != nil {
		return 0, err
	}
	chosen := pick(x.live)
	chosen = slices.Clone(chosen[:min(len(chosen), takeBatch)])
	if len(chosen) == 0 {
		return 0, nil
	}
	out := make([]*kgo.Record, 0, 2*len(chosen))
	if requeue {
		recs, err := b.load(ctx, topic, x, chosen, takeBytes)
		if err != nil {
			return 0, err
		}
		if len(recs) == 0 {
			return 0, fmt.Errorf("the dead letter %s is not where it was", chosen[0].id)
		}
		// The others go in the next transaction.
		chosen = slices.DeleteFunc(chosen, func(e entry) bool { return recs[e.id] == nil })
		for _, e := range chosen {
			r := recs[e.id]
			group, _ := get(r, headerGroup)
			to := b.retry(group, topic)
			if !validName(group) || len(to) > maxName {
				return 0, fmt.Errorf("the dead letter %s has no valid group", e.id)
			}
			if _, ok := b.known.Load(to); !ok {
				if ok, err := b.exists(ctx, to); err != nil {
					return 0, err
				} else if !ok {
					return 0, fmt.Errorf("the group %q no longer consumes the topic", clip(group, 100))
				}
			}
			m := again(to, r)
			m.Key = nil
			if k, _ := get(r, headerKey); k != "" {
				m.Key = []byte(k)
			}
			out = append(out, m)
		}
	}
	for _, e := range chosen {
		out = append(out, &kgo.Record{Topic: name, Key: []byte(e.id)}) // no value: deleted
	}
	if err := cl.BeginTransaction(); err != nil {
		return 0, fmt.Errorf("start a transaction: %w", err)
	}
	if err := cl.ProduceSync(ctx, out...).FirstErr(); err != nil {
		// Aborted at once, or by the next one that starts.
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = cl.AbortBufferedRecords(actx)
		_ = cl.EndTransaction(actx, kgo.TryAbort)
		if blame(err) == theTopic {
			for _, r := range out {
				b.known.Delete(r.Topic) // deleted: look again
			}
		}
		return 0, err
	}
	for tries := 1; ; tries++ {
		err := cl.EndTransaction(ctx, kgo.TryCommit)
		switch {
		case err == nil:
			return len(chosen), nil
		case !errors.Is(err, kerr.UnknownServerError) || tries > 10:
			return 0, fmt.Errorf("commit: %w", err)
		}
		// It does not say whether it was committed: asking again does. The
		// server answers this when another replica starts at that moment.
		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("commit: %w", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// interfered reports whether a transaction failed because another replica
// started one.
func interfered(err error) bool {
	for _, e := range []error{kerr.ProducerFenced, kerr.InvalidProducerEpoch, kerr.InvalidTxnState, kerr.ConcurrentTransactions,
		kerr.OperationNotAttempted, kerr.TransactionAbortable, kerr.InvalidProducerIDMapping, kerr.UnknownProducerID} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// takeIDs is take for the dead letters with these IDs.
func (b *Broker) takeIDs(ctx context.Context, topic string, ids []string, requeue bool) (int, error) {
	if err := b.checkTopic(topic); err != nil {
		return 0, err
	}
	for _, id := range ids {
		if !validID(id) {
			return 0, fmt.Errorf("%q is not a dead letter ID", clip(id, 100))
		}
	}
	if len(ids) == 0 {
		return 0, nil
	}
	return b.take(ctx, topic, requeue, func(live []entry) (out []entry) {
		for _, id := range ids {
			if i, ok := slices.BinarySearchFunc(live, id, func(e entry, id string) int { return strings.Compare(e.id, id) }); ok {
				out = append(out, live[i])
			}
		}
		slices.SortFunc(out, func(a, b entry) int { return strings.Compare(a.id, b.id) })
		return slices.Compact(out)
	})
}

// Requeue implements messaging.DeadLetterQueue: each dead letter goes to the
// retries of the group that gave up on it, and no other group sees it. It
// leaves the dead letters in the same transaction. It is delivered behind the
// messages that wait there already, so within Settings.RetryDelay. Fix the
// cause first: a message that fails again comes back to the dead letters,
// with a new ID.
func (b *Broker) Requeue(ctx context.Context, topic string, ids ...string) (int, error) {
	n, err := b.takeIDs(ctx, topic, ids, true)
	b.removed(topic, messaging.RemovedRequeued, n)
	if err != nil {
		return n, fmt.Errorf("kafkadovela: requeue dead letters of %s: %w", clip(topic, 100), err)
	}
	return n, nil
}

// Discard implements messaging.DeadLetterQueue. Kafka deletes the content
// from its disks later, when it compacts the topic (a day or more).
func (b *Broker) Discard(ctx context.Context, topic string, ids ...string) (int, error) {
	n, err := b.takeIDs(ctx, topic, ids, false)
	b.removed(topic, messaging.RemovedDiscarded, n)
	if err != nil {
		return n, fmt.Errorf("kafkadovela: discard dead letters of %s: %w", clip(topic, 100), err)
	}
	return n, nil
}

// DeadLetterStats implements messaging.DeadLetterQueue. Each replica sees the
// same dead letters: aggregate a metric of several replicas with max, not
// sum.
func (b *Broker) DeadLetterStats(ctx context.Context, topics ...string) ([]messaging.DeadLetterStats, error) {
	out := make([]messaging.DeadLetterStats, len(topics))
	for i, t := range topics {
		err := b.checkTopic(t)
		if err == nil {
			out[i], err = b.stats(ctx, t)
		}
		if err != nil {
			return nil, fmt.Errorf("kafkadovela: read the dead letter stats: %w", err)
		}
	}
	return out, nil
}

func (b *Broker) stats(ctx context.Context, topic string) (messaging.DeadLetterStats, error) {
	st := messaging.DeadLetterStats{Topic: topic, Limit: b.s.DeadMaxLen}
	x := b.index(topic)
	unlock, err := x.lock(ctx)
	if err != nil {
		return st, err
	}
	defer unlock()
	if err := b.refresh(ctx, topic, x, false); err != nil {
		return st, err
	}
	st.Count = int64(len(x.live))
	if len(x.live) > 0 {
		st.Oldest = idTime(x.live[0].id)
	}
	return st, nil
}

// trimSoon drops, in the background, the oldest dead letters of topic past
// DeadMaxLen. The calls that come while it works make it look once more.
func (b *Broker) trimSoon(topic string) {
	x := b.index(topic)
	x.again.Store(true)
	if !x.trimming.CompareAndSwap(false, true) {
		return
	}
	b.bg.Go(func() {
		for b.ctx.Err() == nil {
			for x.again.Swap(false) && b.ctx.Err() == nil {
				b.trim(b.ctx, topic)
			}
			x.trimming.Store(false)
			if !x.again.Load() || !x.trimming.CompareAndSwap(false, true) {
				return
			}
		}
	})
}

func (b *Broker) trim(ctx context.Context, topic string) {
	n, err := b.take(ctx, topic, false, func(live []entry) []entry {
		return live[:max(0, int64(len(live))-b.s.DeadMaxLen)]
	})
	if err != nil && ctx.Err() == nil {
		b.log.Warn("kafkadovela: checking the limit of the dead letters failed", "dead_letters", b.deadTopic(topic), "error", err)
	}
	if n > 0 {
		b.log.Error("kafkadovela: the dead letters are full: the oldest were dropped without being processed (KAFKA_DEAD_MAX_LEN)",
			"dead_letters", b.deadTopic(topic), "dropped", n, "limit", b.s.DeadMaxLen)
		b.removed(topic, messaging.RemovedDropped, n)
	}
}

// expireLoop deletes the dead letters of topics older than DeadRetention,
// at once and then every tenth of it (at most every minute), until ctx ends.
func (b *Broker) expireLoop(ctx context.Context, topics []string) {
	tick := time.NewTicker(min(max(b.s.DeadRetention/10, time.Second), time.Minute))
	defer tick.Stop()
	for {
		for _, t := range topics {
			n, err := b.take(ctx, t, false, func(live []entry) []entry {
				cutoff := time.Now().Add(-b.s.DeadRetention)
				i := 0
				for i < len(live) && idTime(live[i].id).Before(cutoff) {
					i++
				}
				return live[:i]
			})
			if err != nil && ctx.Err() == nil {
				b.log.Warn("kafkadovela: deleting expired dead letters failed", "dead_letters", b.deadTopic(t), "error", err)
			}
			if n > 0 {
				b.log.Info("kafkadovela: expired dead letters deleted", "dead_letters", b.deadTopic(t), "deleted", n, "retention", b.s.DeadRetention.String())
				b.removed(t, messaging.RemovedExpired, n)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
