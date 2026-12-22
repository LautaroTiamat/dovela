package kafkadovela

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"

	"github.com/LautaroTiamat/dovela/messaging"
)

// Subscribe implements messaging.Subscriber. While the cluster is down, also
// at the start, it keeps trying until ctx ends; it fails only when the
// cluster refuses at the start (the credentials, a permission, a topic that
// does not exist with ManualTopics). A group new to a topic starts with the
// oldest message Kafka still has.
func (b *Broker) Subscribe(ctx context.Context, group string, topics []string, h messaging.Handler) error {
	if group == "" || len(topics) == 0 {
		return errors.New("kafkadovela: Subscribe needs a group and topics")
	}
	if !validName(group) || strings.Contains(group, ".") {
		return fmt.Errorf("kafkadovela: the group %q may only have letters, digits, '_' and '-': a dot separates it from the topic in the name of its retries", clip(group, 100))
	}
	topics = slices.Clone(topics)
	slices.Sort(topics)
	topics = slices.Compact(topics)
	for _, t := range topics {
		if err := b.checkTopic(t); err != nil {
			return fmt.Errorf("kafkadovela: %w", err)
		}
		if n := b.retry(group, t); len(n) > maxName {
			return fmt.Errorf("kafkadovela: the name of the Kafka topic %q is too long: %d bytes, and Kafka takes %d", n, len(n), maxName)
		}
	}
	var bg sync.WaitGroup
	defer bg.Wait()
	joined, expiring := false, false
	for wait := time.Second; ; wait = min(2*wait, 30*time.Second) {
		began := time.Now()
		err := b.prepare(ctx, group, topics)
		if err == nil {
			if !expiring && b.s.DeadRetention > 0 {
				bg.Go(func() { b.expireLoop(ctx, topics) })
			}
			expiring = true
			err = b.consume(ctx, group, topics, h)
			joined = joined || !refused(err)
		}
		if ctx.Err() != nil {
			return nil
		}
		if !joined && refused(err) {
			return fmt.Errorf("kafkadovela: %w", err)
		}
		if time.Since(began) > time.Minute {
			wait = time.Second
		}
		b.log.Warn("kafkadovela: not consuming; trying again", "group", group, "error", err, "retry_in", wait)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

// prepare makes sure the Kafka topics a group needs exist.
func (b *Broker) prepare(ctx context.Context, group string, topics []string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for _, t := range topics {
		if err := b.ensure(ctx, b.events(t), kindEvents); err != nil {
			return err
		}
		if err := b.ensure(ctx, b.retry(group, t), kindRetry); err != nil {
			return err
		}
		if err := b.ensure(ctx, b.deadTopic(t), kindDead); err != nil {
			return err
		}
	}
	return nil
}

type place struct {
	topic string // the Kafka topic
	n     int32
}

// item is a message on its way through a replica.
type item struct {
	r    *kgo.Record
	due  time.Time // retries: not before
	lost int       // deliveries that ended without an outcome
	done bool      // handled, or safe in another topic
}

// partition is the state of a partition this replica has.
type partition struct {
	place
	messages string // the topic of its messages
	live     context.Context
	cancel   context.CancelFunc // when it goes to another replica, or the consumer stops
	gone     bool

	queue   []*item // received and not committed, in order
	next    int     // the first of them not started
	running int

	expect int64 // the next offset to receive; -1 while unknown
	offset int64 // to commit: everything before it is done; -1 while unknown
	epoch  int32
	dirty  bool // offset is not committed yet

	// Kafka does not count deliveries. Before handling the first message of
	// a partition, the replica commits the offset it starts at with a mark:
	// how many times someone started there. Progress removes the mark, so
	// one that grows means that replicas die handling the first message, or
	// one near it.
	starts  int
	marking bool
	marked  bool
	ran     bool   // a message started, so the mark says something
	meta    string // to commit with offset
	// Deliveries without an outcome of messages after the one at the
	// committed offset, by offset, read from the commit: a replica gave the
	// partition up while they ran or waited.
	again map[int64]int
	// After a few, messages run one at a time up to this offset, each
	// committed before the next. Then the first one is the one that kills.
	careful int64

	waiting bool // the next message is not due yet
	paused  bool // not fetched meanwhile
	timer   *time.Timer
}

// suspicious is how many starts at the same offset make a replica careful.
const suspicious = 3

// interrupted is how many deliveries past MaxAttempts a message gets when
// they end without an outcome: a process that died while handling it.
const interrupted = 3

// A replica that dies holds back its messages until Kafka misses it: for
// sessionTimeout, or rebalanceTimeout if the group was being shared out again.
const (
	sessionTimeout   = 20 * time.Second
	rebalanceTimeout = 30 * time.Second
)

// consumer is one Subscribe at work.
type consumer struct {
	b      *Broker
	group  string
	h      messaging.Handler
	topics map[string]string // Kafka topics, with the topic of their messages
	cl     *kgo.Client
	work   context.Context // of the handlers: they finish after a stop

	committing sync.Mutex              // one commit at a time, in order
	failing    int                     // commits that failed in a row
	again      time.Time               // when to try after a failure
	lost       context.CancelCauseFunc // ends this session: a Kafka topic was deleted

	mu      sync.Mutex
	parts   map[place]*partition
	order   []*partition
	turn    int // where dispatch starts, so every partition gets its turn
	running int
	pending int // messages in the queues of the partitions that do not wait
	joined  bool
	closing bool
	room    chan struct{} // signals that pending went down
}

// consume takes part in the group until ctx ends. It fails if the cluster
// refuses before that group was ever joined, or if a Kafka topic was deleted.
func (b *Broker) consume(ctx context.Context, group string, topics []string, h messaging.Handler) error {
	c := &consumer{b: b, group: group, h: h, topics: map[string]string{}, work: context.WithoutCancel(ctx),
		parts: map[place]*partition{}, room: make(chan struct{}, 1)}
	var names []string
	for _, t := range topics {
		for _, n := range []string{b.events(t), b.retry(group, t)} {
			c.topics[n] = t
			names = append(names, n)
		}
	}
	var err error
	if c.cl, err = b.client(
		kgo.ConsumerGroup(b.s.Prefix+group),
		kgo.ConsumeTopics(names...),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
		kgo.RebalanceTimeout(rebalanceTimeout),
		kgo.OnPartitionsAssigned(c.assigned),
		kgo.OnOffsetsFetched(c.fetched),
		kgo.OnPartitionsRevoked(func(_ context.Context, _ *kgo.Client, m map[string][]int32) { c.release(m, true) }),
		kgo.OnPartitionsLost(func(_ context.Context, _ *kgo.Client, m map[string][]int32) { c.release(m, false) }),
	); err != nil {
		return err
	}
	session, lost := context.WithCancelCause(ctx)
	defer lost(nil)
	c.lost = lost
	stopCommits := make(chan struct{})
	var commits, watch sync.WaitGroup
	defer watch.Wait()
	defer lost(nil)
	watch.Go(func() { c.watch(session) })
	commits.Go(func() {
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stopCommits:
				return
			case <-tick.C:
				c.commit(nil, false)
			}
		}
	})
	b.log.Info("kafkadovela: consuming", "group", group, "topics", topics)
	if err = c.poll(session); err == nil && ctx.Err() == nil {
		err = context.Cause(session)
	}

	// Nothing else starts; what runs finishes.
	c.mu.Lock()
	c.closing = true
	for _, p := range c.order {
		p.cancel()
	}
	c.mu.Unlock()
	c.idle(nil, 0)
	close(stopCommits)
	commits.Wait()
	c.unmark(nil)
	c.commit(nil, true)
	c.leave()
	return err
}

// leave leaves the group and disconnects, in a few seconds whatever the
// cluster does.
func (c *consumer) leave() {
	left := func(d time.Duration) bool {
		ctx, cancel := context.WithTimeout(context.Background(), d)
		defer cancel()
		return c.cl.LeaveGroupContext(ctx) == nil
	}
	if !left(time.Second) {
		// The client waits for the rebalance under way. Going away without
		// leaving would hold back the rest of the group: Kafka waits for a
		// member that takes part in one.
		if id, _ := c.cl.GroupMetadata(); id != "" {
			req := kmsg.NewPtrLeaveGroupRequest()
			req.Group, req.MemberID = c.b.s.Prefix+c.group, id
			m := kmsg.NewLeaveGroupRequestMember()
			m.MemberID = id
			req.Members = append(req.Members, m)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			if _, err := c.b.inner.Request(ctx, req); err != nil {
				c.b.log.Warn("kafkadovela: leaving the group failed; Kafka will notice on its own in a while", "group", c.group, "error", err)
			}
			cancel()
		}
		left(time.Second)
	}
	closed := make(chan struct{})
	go func() {
		c.cl.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(3 * time.Second): // it ends on its own later
	}
}

// poll receives messages until ctx ends, the cluster refuses this group
// before it ever joined, or a Kafka topic was deleted: the client does not
// take one made again with the same name for the same.
func (c *consumer) poll(ctx context.Context) error {
	var said time.Time
	for ctx.Err() == nil {
		c.mu.Lock()
		n := c.b.s.Prefetch - c.pending
		c.mu.Unlock()
		if n <= 0 {
			select {
			case <-ctx.Done():
			case <-c.room:
			}
			continue
		}
		fs := c.cl.PollRecords(ctx, n)
		c.take(fs)
		c.cl.AllowRebalance()
		for _, e := range fs.Errors() {
			var loss *kgo.ErrDataLoss
			switch {
			case ctx.Err() != nil || errors.Is(e.Err, context.Canceled):
			case errors.As(e.Err, &loss):
				c.b.log.Error("kafkadovela: messages were lost before this group read them: the cluster no longer has them", "group", c.group, "kafka_topic", e.Topic, "partition", e.Partition, "error", e.Err)
			default:
				c.mu.Lock()
				joined := c.joined
				c.mu.Unlock()
				if !joined && refused(e.Err) {
					return e.Err
				}
				if c.deleted(e.Err) {
					return nil
				}
				if time.Since(said) > 10*time.Second {
					said = time.Now()
					c.b.log.Warn("kafkadovela: receiving failed; trying again", "group", c.group, "kafka_topic", e.Topic, "partition", e.Partition, "error", e.Err)
				}
				select {
				case <-ctx.Done():
				case <-time.After(100 * time.Millisecond):
				}
			}
		}
	}
	return nil
}

// deleted ends this session if err says that a Kafka topic was deleted, and
// reports whether it did.
func (c *consumer) deleted(err error) bool {
	if !errors.Is(err, kerr.UnknownTopicOrPartition) && !errors.Is(err, kerr.UnknownTopicID) {
		return false
	}
	for n := range c.topics {
		c.b.known.Delete(n)
	}
	c.lost(fmt.Errorf("a Kafka topic was deleted: %w", err))
	return true
}

// watch looks now and then whether a Kafka topic was deleted, or made again:
// the client goes quiet then.
func (c *consumer) watch(ctx context.Context) {
	ids := map[string]kadm.TopicID{}
	missing := 0
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		mctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		md, err := c.b.adm.Metadata(mctx, slices.Collect(maps.Keys(c.topics))...)
		cancel()
		if err == nil {
			gone := false
			for n := range c.topics {
				t, ok := md.Topics[n]
				switch {
				case !ok || errors.Is(t.Err, kerr.UnknownTopicOrPartition):
					gone = true
				case t.Err != nil || t.ID == kadm.TopicID{}:
				case ids[n] == kadm.TopicID{}:
					ids[n] = t.ID
				case ids[n] != t.ID:
					c.deleted(kerr.UnknownTopicID)
					return
				}
			}
			if missing++; !gone {
				missing = 0
			}
			if missing > 1 { // not just a server that is catching up
				c.deleted(kerr.UnknownTopicOrPartition)
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (c *consumer) assigned(_ context.Context, _ *kgo.Client, m map[string][]int32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.joined = true
	for t, ns := range m {
		for _, n := range ns {
			p := &partition{place: place{t, n}, messages: c.topics[t], expect: -1, offset: -1, epoch: -1, careful: -1}
			p.live, p.cancel = context.WithCancel(c.work)
			if c.closing {
				p.cancel()
			}
			c.parts[p.place] = p
			c.order = append(c.order, p)
		}
	}
}

// mark is what the metadata of a commit starts with when it counts starts.
// The count is of the message at the committed offset. Counts of later
// messages may follow, as ";offset:count" each. A replica of v1.0.0 reads
// such metadata as no count: only during a rolling upgrade, and only for
// those messages.
const mark = "dovela:starts="

// maxMeta bounds the metadata of a commit, well below the 4096 bytes Kafka
// accepts by default (offset.metadata.max.bytes). Counts that do not fit are
// left out: those messages report an attempt again.
const maxMeta = 1024

// parseMark reads the metadata of a commit: the count of the message at the
// committed offset, and those of later messages. ok is false without a mark.
func parseMark(meta string) (starts int, again map[int64]int, ok bool) {
	s, ok := strings.CutPrefix(meta, mark)
	if !ok {
		return 0, nil, false
	}
	first, rest, _ := strings.Cut(s, ";")
	starts, _ = strconv.Atoi(first)
	for e := range strings.SplitSeq(rest, ";") {
		o, n, _ := strings.Cut(e, ":")
		offset, err1 := strconv.ParseInt(o, 10, 64)
		count, err2 := strconv.Atoi(n)
		if err1 != nil || err2 != nil || offset < 0 || count <= 0 {
			continue
		}
		if again == nil {
			again = map[int64]int{}
		}
		again[offset] = count
	}
	return max(starts, 0), again, true
}

// metadata is what to commit with the offset of p: its meta, and the counts
// of the messages that the next replica would otherwise deliver as the same
// attempt again. Once p is given up, a message that started and has no
// outcome stored ended without one: that delivery counts too. The caller
// holds c.mu.
func (p *partition) metadata() string {
	given := p.live.Err() != nil
	meta, rest := p.meta, ""
	add := func(offset int64, n int) {
		if e := ";" + strconv.FormatInt(offset, 10) + ":" + strconv.Itoa(n); len(mark)+len(meta)+len(rest)+len(e) <= maxMeta {
			rest += e
		}
	}
	last := p.offset - 1
	for i, it := range p.queue {
		last = it.r.Offset
		ended := given && i < p.next && !it.done
		n := it.lost
		if ended {
			n++
		}
		switch {
		case it.done || n == 0:
		case i == 0:
			// The first that is not done is the one at the committed offset:
			// Kafka delivers it first, and the mark counts it. A mark of the
			// start of the partition counts it already, unless it ran.
			if ended || meta == "" {
				meta = mark + strconv.Itoa(n)
			}
		default:
			add(it.r.Offset, n)
		}
	}
	for _, offset := range slices.Sorted(maps.Keys(p.again)) {
		if offset > last {
			add(offset, p.again[offset])
		}
	}
	if rest == "" {
		return meta
	}
	if meta == "" {
		meta = mark + "0"
	}
	return meta + rest
}

// fetched reads the marks of the partitions just assigned.
func (c *consumer) fetched(_ context.Context, _ *kgo.Client, resp *kmsg.OffsetFetchResponse) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	note := func(t string, n int32, offset int64, meta *string) {
		p := c.parts[place{t, n}]
		if p == nil || p.marked || p.marking || offset < 0 {
			return
		}
		p.expect, p.offset = offset, offset
		if meta != nil {
			if starts, again, ok := parseMark(*meta); ok {
				p.starts, p.again = starts, again
			}
		}
	}
	for _, t := range resp.Topics {
		for _, p := range t.Partitions {
			note(t.Topic, p.Partition, p.Offset, p.Metadata)
		}
	}
	for _, g := range resp.Groups {
		for _, t := range g.Topics {
			for _, p := range t.Partitions {
				note(t.Topic, p.Partition, p.Offset, p.Metadata)
			}
		}
	}
	return nil
}

// release gives partitions up: nothing else of them starts, what runs
// finishes, for a while, and its progress is committed. Those lost already
// belong to another replica.
func (c *consumer) release(m map[string][]int32, owned bool) {
	c.mu.Lock()
	var ps []*partition
	for t, ns := range m {
		for _, n := range ns {
			if p := c.parts[place{t, n}]; p != nil {
				p.gone = true
				p.cancel()
				if p.timer != nil {
					p.timer.Stop()
				}
				ps = append(ps, p)
			}
		}
	}
	c.mu.Unlock()
	if len(ps) == 0 {
		return
	}
	if owned {
		// A handler that takes longer goes on, and its message is delivered
		// to another replica too.
		c.idle(ps, rebalanceTimeout-10*time.Second)
		c.mu.Lock()
		for _, p := range ps {
			// Started and not done: still running, or ended without an
			// outcome. Its delivery counts (metadata).
			p.dirty = p.dirty || p.next > 0
		}
		c.mu.Unlock()
		c.unmark(ps)
		c.commit(ps, true)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range ps {
		if !p.waiting {
			c.pending -= len(p.queue)
		}
		p.queue, p.next = nil, 0
		delete(c.parts, p.place)
		if p.paused {
			c.cl.ResumeFetchPartitions(map[string][]int32{p.topic: {p.n}})
		}
	}
	c.order = slices.DeleteFunc(c.order, func(p *partition) bool { return p.gone })
	c.signal()
}

// idle waits until nothing of ps runs (of any partition if nil), for limit at
// most (0 for no limit).
func (c *consumer) idle(ps []*partition, limit time.Duration) {
	for start := time.Now(); limit == 0 || time.Since(start) < limit; time.Sleep(2 * time.Millisecond) {
		c.mu.Lock()
		busy := ps == nil && c.running > 0
		for _, p := range ps {
			busy = busy || p.running > 0
		}
		c.mu.Unlock()
		if !busy {
			return
		}
	}
}

func (c *consumer) signal() {
	select {
	case c.room <- struct{}{}:
	default:
	}
}

// take queues what was received and starts what it can.
func (c *consumer) take(fs kgo.Fetches) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fs.EachPartition(func(f kgo.FetchTopicPartition) {
		p := c.parts[place{f.Topic, f.Partition}]
		if p == nil || p.gone {
			return
		}
		if p.expect >= 0 && f.LogStartOffset > p.expect {
			// In the retries, the marks of the transactions of Requeue take
			// offsets too, and may be all there was.
			level := slog.LevelError
			if p.topic != c.b.events(p.messages) {
				level = slog.LevelWarn
			}
			c.b.log.Log(c.work, level, "kafkadovela: Kafka deleted messages before this group read them (the retention of the topic)", "group", c.group, "kafka_topic", p.topic, "partition", p.n, "up_to", f.LogStartOffset-p.expect)
			p.expect = f.LogStartOffset
		}
		for _, r := range f.Records {
			p.expect = r.Offset + 1
			it := &item{r: r}
			if n, ok := p.again[r.Offset]; ok {
				it.lost = n
				delete(p.again, r.Offset)
			}
			if ms := getInt(r, headerDue); ms != 0 {
				// Never later than the delay from now, whatever the clock of the
				// other replica said.
				it.due = time.UnixMilli(ms)
				if last := time.Now().Add(c.b.s.RetryDelay); it.due.After(last) {
					it.due = last
				}
			}
			p.queue = append(p.queue, it)
		}
		if !p.waiting {
			c.pending += len(f.Records)
		}
	})
	c.dispatch()
}

// dispatch starts messages while there is room. The caller holds c.mu.
func (c *consumer) dispatch() {
	for idle := 0; idle < len(c.order) && c.running < c.b.s.Concurrency && !c.closing; {
		c.turn %= len(c.order)
		p := c.order[c.turn]
		c.turn++
		if c.start(p) {
			idle = 0
		} else {
			idle++
		}
	}
}

// start starts the next message of p, or what has to happen first. It
// reports whether it did. The caller holds c.mu.
func (c *consumer) start(p *partition) bool {
	if p.gone || p.waiting || p.marking || p.next >= len(p.queue) || p.careful >= 0 && p.running > 0 {
		return false
	}
	it := p.queue[p.next]
	if d := time.Until(it.due); d > 0 && !it.due.IsZero() {
		// The ones behind it were left there later, so they wait too.
		c.wait(p, d)
		return false
	}
	c.running++
	p.running++
	if !p.marked {
		p.marking = true
		if p.offset < 0 {
			p.offset = it.r.Offset
		}
		go c.begin(p, it)
		return true
	}
	p.next++
	p.ran = true
	go c.handle(p, it)
	return true
}

// wait leaves p alone for d.
func (c *consumer) wait(p *partition, d time.Duration) {
	p.waiting = true
	c.pending -= len(p.queue)
	c.signal()
	if !p.paused {
		p.paused = true
		c.cl.PauseFetchPartitions(map[string][]int32{p.topic: {p.n}})
	}
	p.timer = time.AfterFunc(d, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if p.gone {
			return
		}
		p.waiting = false
		c.pending += len(p.queue)
		c.dispatch()
	})
}

// begin marks that this replica starts at the first message of p.
func (c *consumer) begin(p *partition, first *item) {
	ok := false
	for wait := 50 * time.Millisecond; !ok; wait = min(2*wait, 5*time.Second) {
		c.mu.Lock()
		offset, starts := p.offset, p.starts
		c.mu.Unlock()
		err := c.store(map[place]commitment{p.place: {offset: offset, epoch: -1, meta: mark + strconv.Itoa(starts+1)}})
		if ok = err == nil; ok {
			break
		}
		c.b.log.Warn("kafkadovela: starting a partition failed; trying again", "group", c.group, "kafka_topic", p.topic, "partition", p.n, "error", err, "retry_in", wait)
		select {
		case <-p.live.Done():
		case <-time.After(wait):
			continue
		}
		break
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running--
	p.running--
	p.marking = false
	if ok {
		p.marked = true
		// A count of the commit may name the first message too: a replica
		// that gave the partition up before it received anything.
		first.lost = max(first.lost, p.starts)
		if p.starts >= suspicious {
			p.careful = first.r.Offset + int64(c.b.s.Prefetch)
			c.b.log.Warn("kafkadovela: replicas stopped again and again while handling the first messages of a partition; handling them one at a time", "group", c.group, "kafka_topic", p.topic, "partition", p.n, "offset", first.r.Offset, "times", p.starts)
		}
	}
	c.dispatch()
}

// unmark takes back the mark of those of ps (of every partition if nil) where
// nothing started: being stopped before is not dying.
func (c *consumer) unmark(ps []*partition) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ps == nil {
		ps = c.order
	}
	for _, p := range ps {
		if p.marked && !p.ran {
			p.marked, p.dirty = false, true
			if p.starts > 0 {
				p.meta = mark + strconv.Itoa(p.starts)
			}
		}
	}
}

// handle processes a message and starts the next ones.
func (c *consumer) handle(p *partition, it *item) {
	done := c.process(p, it)
	c.mu.Lock()
	it.done = done
	if !done {
		// It ran, and the partition was given up before its outcome was
		// stored: Kafka delivers it again. The commit counts this delivery
		// (metadata), so the next one is the next attempt.
		p.dirty = true
	}
	n := 0
	for ; n < len(p.queue) && p.queue[n].done; n++ {
		p.offset, p.epoch, p.meta, p.dirty = p.queue[n].r.Offset+1, p.queue[n].r.LeaderEpoch, "", true
		p.queue[n] = nil
	}
	p.queue = p.queue[n:]
	p.next -= n
	if n > 0 && !p.waiting {
		c.pending -= n
	}
	if careful := p.careful >= 0; careful {
		c.mu.Unlock()
		c.commit([]*partition{p}, true)
		c.mu.Lock()
		if p.offset >= p.careful {
			p.careful = -1
		}
	}
	defer c.mu.Unlock()
	c.running--
	p.running--
	if p.paused && !p.gone && len(p.queue) == 0 {
		p.paused = false
		c.cl.ResumeFetchPartitions(map[string][]int32{p.topic: {p.n}})
	}
	if n > 0 {
		c.signal()
	}
	c.dispatch()
}

type commitment struct {
	offset int64
	epoch  int32
	meta   string
}

// commit stores the progress of ps, or of every partition if nil. What fails
// goes with the next one; after a failure, only the ones that insist (now)
// do not wait a moment.
func (c *consumer) commit(ps []*partition, now bool) {
	c.committing.Lock()
	defer c.committing.Unlock()
	if !now && time.Now().Before(c.again) {
		return
	}
	c.mu.Lock()
	if ps == nil {
		ps = slices.Clone(c.order)
	}
	offsets := map[place]commitment{}
	for _, p := range ps {
		if p.dirty {
			p.dirty = false
			offsets[p.place] = commitment{offset: p.offset, epoch: p.epoch, meta: p.metadata()}
		}
	}
	c.mu.Unlock()
	if len(offsets) == 0 {
		return
	}
	err := c.send(offsets)
	if err == nil {
		c.failing = 0
		return
	}
	wait := min(100*time.Millisecond<<min(c.failing, 10), 10*time.Second)
	c.failing++
	c.again = time.Now().Add(wait)
	if !c.deleted(err) {
		c.b.log.Warn("kafkadovela: committing what was handled failed; trying again", "group", c.group, "error", err, "retry_in", wait)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range ps {
		if _, ok := offsets[p.place]; ok {
			p.dirty = true
		}
	}
}

// store is send for a caller that does not hold c.committing.
func (c *consumer) store(offsets map[place]commitment) error {
	c.committing.Lock()
	defer c.committing.Unlock()
	return c.send(offsets)
}

// send commits offsets.
func (c *consumer) send(offsets map[place]commitment) (err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m := map[string]map[int32]kgo.EpochOffset{}
	for at, x := range offsets {
		if m[at.topic] == nil {
			m[at.topic] = map[int32]kgo.EpochOffset{}
		}
		m[at.topic][at.n] = kgo.EpochOffset{Epoch: x.epoch, Offset: x.offset}
	}
	ctx = kgo.PreCommitFnContext(ctx, func(req *kmsg.OffsetCommitRequest) error {
		for i := range req.Topics {
			t := &req.Topics[i]
			for j := range t.Partitions {
				meta := offsets[place{t.Topic, t.Partitions[j].Partition}].meta
				t.Partitions[j].Metadata = &meta
			}
		}
		return nil
	})
	c.cl.CommitOffsetsSync(ctx, m, func(_ *kgo.Client, _ *kmsg.OffsetCommitRequest, resp *kmsg.OffsetCommitResponse, cerr error) {
		if err = cerr; err != nil || resp == nil {
			return
		}
		for _, t := range resp.Topics {
			for _, p := range t.Partitions {
				err = errors.Join(err, kerr.ErrorForCode(p.ErrorCode))
			}
		}
	})
	return err
}

// process runs the handler on a message and finds it a place: done,
// waiting for another attempt, or among the dead letters. It reports false if
// the partition was given up before that.
func (c *consumer) process(p *partition, it *item) bool {
	n := getCount(it.r, headerAttempt) + it.lost + 1
	if n > c.b.s.MaxAttempts+interrupted {
		return c.bury(p, it, n-1, fmt.Errorf("kafkadovela: not handled again after %d deliveries: the last ones ended without an outcome, because the process died (for this message or another handled along with it); the logs tell which", n-1))
	}
	err := c.run(p, it, n)
	switch {
	case err == nil:
		return true
	case messaging.IsPermanent(err) || n >= c.b.s.MaxAttempts:
		return c.bury(p, it, n, err)
	}
	return c.move(p, it, kindRetry, func() *kgo.Record {
		return again(c.b.retry(c.group, p.messages), it.r,
			header(headerAttempt, strconv.Itoa(n)),
			header(headerDue, strconv.FormatInt(time.Now().Add(c.b.s.RetryDelay).UnixMilli(), 10)))
	})
}

// run calls the handler, turning a panic into an ordinary failure: the
// message is retried, and goes to the dead letters like any other.
func (c *consumer) run(p *partition, it *item, n int) (err error) {
	defer func() {
		if v := recover(); v != nil {
			c.b.log.Error("kafkadovela: the handler of a message panicked", "topic", p.messages, "group", c.group, "message_id", messageID(it.r), "attempt", n, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			err = fmt.Errorf("kafkadovela: the handler panicked: %v", v)
		}
	}()
	return c.h(c.work, messaging.Delivery{Message: message(p.messages, it.r), Attempt: n})
}

// moveTimeout bounds one attempt to move a message to another topic.
const moveTimeout = 15 * time.Second

// move stores what record returns, trying until it can: a message counts as
// handled only once it is safe elsewhere. It reports false if the partition
// was given up first, and then Kafka delivers the message again. A crash
// between storing the copy and the commit leaves both: the consumer's inbox
// runs the message once.
func (c *consumer) move(p *partition, it *item, k kind, record func() *kgo.Record) bool {
	for wait := 100 * time.Millisecond; ; wait = min(2*wait, 10*time.Second) {
		ctx, cancel := context.WithTimeout(c.work, moveTimeout)
		r := record()
		err := c.b.send(ctx, r, k)
		cancel()
		if err == nil {
			return true
		}
		c.b.log.Warn("kafkadovela: moving a failed message failed; trying again", "kafka_topic", r.Topic, "topic", p.messages, "group", c.group, "message_id", messageID(it.r), "error", err, "retry_in", wait)
		select {
		case <-p.live.Done():
			return false
		case <-time.After(wait):
		}
	}
}

// bury moves a message to the dead letters of its topic.
func (c *consumer) bury(p *partition, it *item, attempts int, cause error) bool {
	id := messaging.NewID()
	if !c.move(p, it, kindDead, func() *kgo.Record {
		r := again(c.b.deadTopic(p.messages), it.r,
			header(headerKey, string(it.r.Key)),
			header(headerGroup, c.group),
			header(headerDeaths, strconv.Itoa(attempts)),
			header(headerError, clip(cause.Error(), 1000)))
		r.Key = []byte(id)
		return r
	}) {
		return false
	}
	c.b.log.Error("kafkadovela: message moved to the dead letters", "topic", p.messages, "dead_letters", c.b.deadTopic(p.messages), "group", c.group,
		"message_id", messageID(it.r), "attempts", attempts, "error", cause)
	c.b.deadLettered(p.messages, c.group, attempts)
	c.b.trimSoon(p.messages)
	return true
}
