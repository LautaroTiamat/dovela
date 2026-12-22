package queue

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela/internal/dialect"
	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/messaging"
)

// interrupted is how many attempts past MaxAttempts a job gets when they end
// without an outcome, because the process died.
const interrupted = 3

// ackBatch is how many finished jobs one statement deletes at most.
const ackBatch = maxKeys

// statementTimeout bounds the statements that take jobs and record what
// happened to them.
const statementTimeout = 10 * time.Second

// wakeWait is the first pause of a consumer that was told of a job: the
// transaction that published it has probably not ended.
const wakeWait = 20 * time.Millisecond

// maxWait bounds the pause of a consumer while the database fails.
const maxWait = 30 * time.Second

// job is a job that this process took.
type job struct {
	seq   int64
	owner string // of the claim that took it: no other has the same
	d     messaging.Delivery
	// unreadable is why its headers cannot be read (a row changed by hand).
	unreadable error

	q      *Queue
	cancel context.CancelCauseFunc
	// held is when its lease was last taken or renewed. The worker's mutex
	// guards it.
	held time.Time
	// settling: Once is deleting its row, which would keep a renewal waiting.
	settling atomic.Bool
	// settled: Once deleted it.
	settled atomic.Bool
}

type jobKey struct{}

var (
	errLost    = errors.New("queue: another consumer took the job over, because its lease had run out")
	errExpired = errors.New("queue: the lease of the job could not be renewed in time")
)

// Once implements messaging.Inbox for the deliveries of this queue: fn and
// taking the job off the queue commit together. The application must not run
// its transactions at an isolation level that fails when a row they change has
// changed since they began (REPEATABLE READ in PostgreSQL, SNAPSHOT in SQL
// Server): the lease of a job that takes long is renewed meanwhile.
func (q *Queue) Once(ctx context.Context, _, _ string, fn func(ctx context.Context) error) error {
	j, _ := ctx.Value(jobKey{}).(*job)
	if j == nil || j.q != q {
		return errors.New("queue: as an inbox, a queue only takes its own deliveries: give it to the consumer that is subscribed to it")
	}
	err := q.tx(ctx, func(ctx context.Context) error {
		if err := fn(ctx); err != nil {
			return err
		}
		j.settling.Store(true)
		n, err := q.remove(ctx, []any{j.seq}, `owner = ?`, j.owner)
		if err != nil {
			return fmt.Errorf("queue: finish a job: %w", err)
		}
		if n == 0 {
			return errLost
		}
		return nil
	})
	if err == nil {
		j.settled.Store(true)
	}
	return err
}

// worker is a Subscribe in progress.
type worker struct {
	q      *Queue
	group  string
	topics []string
	h      messaging.Handler

	// woken and slot tell the claim loop of a job published here and of one
	// that ended.
	woken, slot chan struct{}
	done        chan *job
	running     sync.WaitGroup

	mu sync.Mutex
	// jobs holds the jobs whose rows are this process's: running, or waiting
	// to be deleted. n counts the running ones.
	jobs map[int64]*job
	n    int
}

// signal leaves a signal in c unless there is one.
func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// wake tells the consumers here that there may be jobs like msgs.
func (q *Queue) wake(msgs []messaging.Message) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, w := range q.workers {
		if slices.ContainsFunc(msgs, func(m messaging.Message) bool { return slices.Contains(w.topics, m.Topic) }) {
			signal(w.woken)
		}
	}
}

// join adds w to the consumers of the queue.
func (q *Queue) join(w *worker) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, o := range q.workers {
		for _, t := range w.topics {
			if o.group != w.group && slices.Contains(o.topics, t) {
				return fmt.Errorf("queue: the groups %s and %s consume %s, and each job runs once: publish a job for each, with topics of their own", o.group, w.group, t)
			}
		}
	}
	q.workers = append(q.workers, w)
	return nil
}

func (q *Queue) leave(w *worker) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.workers = slices.DeleteFunc(q.workers, func(o *worker) bool { return o == w })
}

// Subscribe implements messaging.Subscriber. While the database is down, also
// at the start, it keeps trying until ctx ends. The group only names the
// consumer in logs and dead letters: each job runs once, whatever the groups.
func (q *Queue) Subscribe(ctx context.Context, group string, topics []string, h messaging.Handler) error {
	if group == "" || len(topics) == 0 {
		return errors.New("queue: Subscribe needs a group and topics")
	}
	w := &worker{q: q, group: group, topics: slices.Clone(topics), h: h, jobs: map[int64]*job{},
		woken: make(chan struct{}, 1), slot: make(chan struct{}, 1), done: make(chan *job, ackBatch)}
	if err := q.join(w); err != nil {
		return err
	}
	defer q.leave(w)
	q.log.Info("queue: consuming", "group", group, "topics", topics, "table", q.table)

	// The jobs in progress finish after ctx is canceled, with their leases.
	work := context.WithoutCancel(ctx)
	renewing, stop := context.WithCancel(work)
	defer stop()
	var bg, acker sync.WaitGroup
	acker.Go(func() { w.ackLoop(work) })
	bg.Go(func() { w.renewLoop(renewing) })
	if q.s.DeadRetention > 0 {
		bg.Go(func() { w.expireLoop(ctx) })
	}
	w.claimLoop(ctx)
	w.running.Wait()
	close(w.done)
	acker.Wait()
	stop()
	bg.Wait()
	return nil
}

func (w *worker) free() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.q.s.Concurrency - w.n
}

// pause waits for d, or for signal, and reports whether the signal came. With
// d = 0 only for the signal.
func pause(ctx context.Context, d time.Duration, signal <-chan struct{}) bool {
	var end <-chan time.Time
	if d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		end = t.C
	}
	select {
	case <-ctx.Done():
	case <-end:
	case <-signal:
		return true
	}
	return false
}

// claimLoop takes jobs as there is room for them, until ctx ends. While there
// are more it takes, each time, as many as have ended since the last one;
// otherwise it looks again after Interval, or sooner if it is told of one.
func (w *worker) claimLoop(ctx context.Context) {
	s := w.q.s
	fails := 0
	soon := time.Duration(0) // the next pause, when it was woken
	for turn := 0; ctx.Err() == nil; turn++ {
		free := w.free()
		if free == 0 {
			pause(ctx, 0, w.slot)
			continue
		}
		drained, err := w.claim(ctx, turn, free)
		if err != nil {
			fails++
			wait := s.Interval
			for i := 0; i < fails && wait < maxWait; i++ {
				wait *= 2
			}
			wait = min(wait, max(maxWait, s.Interval))
			w.q.log.Warn("queue: taking jobs failed; retrying", "group", w.group, "error", err, "retry_in", wait)
			pause(ctx, wait, nil)
			continue
		}
		fails = 0
		if !drained {
			continue
		}
		wait := s.Interval
		if soon > 0 && soon < wait {
			wait, soon = soon, 2*soon
		} else {
			soon = 0
		}
		if pause(ctx, wait, w.woken) {
			pause(ctx, wakeWait, nil)
			soon = wakeWait
		}
	}
}

// claim takes up to free jobs and starts them, beginning with another topic
// each turn, so none waits for the jobs of the others to end. It reports
// whether it took all there were.
func (w *worker) claim(ctx context.Context, turn, free int) (drained bool, err error) {
	drained = true
	// Not canceled halfway: the jobs would be taken and nobody would know.
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), min(w.q.s.Lease/4, statementTimeout))
	defer cancel()
	for i := range w.topics {
		start := time.Now()
		js, more, err := w.q.claim(c, w.topics[(turn+i)%len(w.topics)], free)
		if err != nil {
			return false, err
		}
		if len(js) > 0 && ctx.Err() != nil {
			// Stopping: another replica can have them now.
			if _, err := w.q.update(c, seqsOf(js), `available_ms = ?, owner = NULL, attempts = attempts - 1`, []any{start.UnixMilli()}, `owner = ?`, js[0].owner); err != nil {
				w.q.log.Warn("queue: returning jobs failed; they will run when their lease ends", "group", w.group, "jobs", len(js), "error", err)
			}
		} else {
			for _, j := range js {
				w.start(ctx, j, start)
			}
		}
		free -= len(js)
		if free <= 0 || ctx.Err() != nil {
			return false, nil
		}
		drained = drained && !more
	}
	return drained, nil
}

func seqsOf(js []*job) []any {
	out := make([]any, len(js))
	for i, j := range js {
		out[i] = j.seq
	}
	return out
}

func ownersOf(js []*job) []any {
	var out []any
	seen := map[string]bool{}
	for _, j := range js {
		if !seen[j.owner] {
			seen[j.owner] = true
			out = append(out, j.owner)
		}
	}
	return out
}

const columns = `seq, id, topic, msg_key, payload, headers, created_ms, attempts`

// claim leases up to limit jobs of topic that are due, the ones that have
// waited longest first, to this process. more reports that there may be others
// due although it took fewer.
func (q *Queue) claim(ctx context.Context, topic string, limit int) (js []*job, more bool, err error) {
	owner := messaging.NewID()
	now := time.Now()
	due, until := now.UnixMilli(), now.Add(q.s.Lease).UnixMilli()
	const which = ` WHERE topic = ? AND available_ms <= ? ORDER BY available_ms, seq`
	switch q.d {
	case Postgres:
		js, err = q.jobs(ctx, owner, `UPDATE `+q.table+` SET owner = ?, available_ms = ?, attempts = attempts + 1 WHERE seq = ANY(ARRAY(`+
			q.limited(`seq FROM `+q.table+which, limit)+` FOR UPDATE SKIP LOCKED)) RETURNING `+columns, owner, until, topic, due)
		return js, false, err
	case SQLServer:
		// The last hint is what it asks for to allow READPAST with row
		// versioning (READ_COMMITTED_SNAPSHOT).
		js, err = q.jobs(ctx, owner, `WITH due AS (`+q.limited(`* FROM `+q.table+` WITH (ROWLOCK, UPDLOCK, READPAST, READCOMMITTEDLOCK)`+which, limit)+
			`) UPDATE due SET owner = ?, available_ms = ?, attempts = attempts + 1 OUTPUT inserted.`+strings.ReplaceAll(columns, ", ", ", inserted."), topic, due, owner, until)
		return js, false, err
	}
	// MySQL's locking reads lock the gaps between the rows too, and consumers
	// and publishers would deadlock; SQLite has one writer, which an idle
	// consumer should not be. So the jobs are read first, and the ones still
	// due are taken by their key. Consumers that read the same ones try
	// different parts of them.
	seqs, err := q.seqs(ctx, q.limited(`seq FROM `+q.table+which, 3*limit), topic, due)
	if err != nil || len(seqs) == 0 {
		return nil, false, err
	}
	if n := len(seqs); n > limit {
		from := rand.IntN(n/limit) * limit
		seqs, more = seqs[from:from+limit], true
	}
	n, err := q.update(ctx, seqs, `owner = ?, available_ms = ?, attempts = attempts + 1`, []any{owner, until}, `available_ms <= ?`, due)
	if err != nil || n == 0 {
		return nil, true, err
	}
	js, err = q.jobs(ctx, owner, `SELECT `+columns+` FROM `+q.table+` WHERE seq IN (`+dialect.Marks(len(seqs))+`) AND owner = ?`, append(slices.Clone(seqs), owner)...)
	return js, more || len(js) < len(seqs), err
}

// jobs runs a statement that returns the columns of the jobs taken by owner.
func (q *Queue) jobs(ctx context.Context, owner, query string, args ...any) ([]*job, error) {
	rows, err := q.conn(ctx).QueryContext(ctx, q.q(query), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*job
	for rows.Next() {
		j := &job{q: q, owner: owner}
		var headers string
		var created int64
		if err := rows.Scan(&j.seq, &j.d.ID, &j.d.Topic, &j.d.Key, &j.d.Payload, &headers, &created, &j.d.Attempt); err != nil {
			return nil, err
		}
		j.d.Time = time.UnixMilli(created).UTC()
		if headers != "{}" {
			if err := json.Unmarshal([]byte(headers), &j.d.Headers); err != nil {
				j.unreadable = messaging.Permanent(fmt.Errorf("queue: the job has invalid headers: %w", err))
			}
		}
		out = append(out, j)
	}
	slices.SortFunc(out, func(a, b *job) int { return cmp.Compare(a.seq, b.seq) })
	return out, rows.Err()
}

// start runs j, whose lease began at held.
func (w *worker) start(ctx context.Context, j *job, held time.Time) {
	work := context.WithoutCancel(ctx)
	ctx, cancel := context.WithCancelCause(work)
	j.cancel, j.held = cancel, held
	w.mu.Lock()
	old := w.jobs[j.seq]
	w.jobs[j.seq] = j
	w.n++
	w.mu.Unlock()
	if old != nil {
		old.cancel(errLost) // its lease ran out while it was running here
	}
	w.running.Go(func() {
		defer func() {
			cancel(nil)
			w.mu.Lock()
			w.n--
			w.mu.Unlock()
			signal(w.slot)
		}()
		err := w.run(ctx, j)
		switch {
		case err != nil:
			w.fail(work, j, err)
			w.forget(j)
		case j.settled.Load():
			w.forget(j)
		default:
			w.done <- j // ackLoop forgets it
		}
	})
}

// forget stops renewing the leases of js.
func (w *worker) forget(js ...*job) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, j := range js {
		if w.jobs[j.seq] == j {
			delete(w.jobs, j.seq)
		}
	}
}

// run calls the handler, turning a panic into an ordinary failure.
func (w *worker) run(ctx context.Context, j *job) (err error) {
	if j.unreadable != nil {
		return j.unreadable
	}
	if n := j.d.Attempt; n > w.q.s.MaxAttempts+interrupted {
		return messaging.Permanent(fmt.Errorf("queue: not run again after %d attempts: the last ones ended without an outcome, because the process died (for this job or another that ran along with it)", n-1))
	}
	defer func() {
		if v := recover(); v != nil {
			w.q.log.Error("queue: the handler of a job panicked", "topic", j.d.Topic, "message_id", j.d.ID, "attempt", j.d.Attempt, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			err = fmt.Errorf("queue: the handler panicked: %v", v)
		}
	}()
	ctx, cancel := context.WithTimeoutCause(context.WithValue(ctx, jobKey{}, j), w.q.s.Timeout, fmt.Errorf("queue: the job took longer than %s (QUEUE_TIMEOUT)", w.q.s.Timeout))
	defer cancel()
	err = w.h(ctx, j.d)
	if cause := context.Cause(ctx); err != nil && cause != nil && !errors.Is(err, cause) {
		err = fmt.Errorf("%w: %w", cause, err)
	}
	return err
}

// persist calls do, which records what happened to js, until it works or the
// leases have run out: after a short outage the jobs that ended during it are
// not run again.
func (w *worker) persist(ctx context.Context, js []*job, do func(ctx context.Context) error) error {
	for {
		c, cancel := context.WithTimeout(ctx, min(w.q.s.Lease/4, statementTimeout))
		err := do(c)
		cancel()
		if err == nil {
			return nil
		}
		w.mu.Lock()
		held := slices.ContainsFunc(js, func(j *job) bool { return time.Since(j.held) < w.q.s.Lease })
		w.mu.Unlock()
		if !held {
			return err
		}
		time.Sleep(min(w.q.s.Lease/20, time.Second))
	}
}

// backoff is the wait after a failure on attempt: RetryDelay, doubled each
// time up to MaxRetryDelay, and up to a quarter more, so jobs that failed
// together do not come back together.
func (q *Queue) backoff(attempt int) time.Duration {
	d := q.s.RetryDelay
	for i := 1; i < attempt && d < q.s.MaxRetryDelay; i++ {
		d *= 2
	}
	d = min(d, q.s.MaxRetryDelay)
	return d + rand.N(d/4+1)
}

// fail records that j failed: it waits for another attempt, at least what the
// error asks for (fault.Error.WithRetryAfter), or goes to the dead letters.
func (w *worker) fail(ctx context.Context, j *job, cause error) {
	q := w.q
	log := q.log.With("topic", j.d.Topic, "message_id", j.d.ID, "group", w.group, "attempt", j.d.Attempt, "error", cause)
	dying := messaging.IsPermanent(cause) || j.d.Attempt >= q.s.MaxAttempts
	wait := q.backoff(j.d.Attempt)
	if e, ok := fault.As(cause); ok {
		wait = max(wait, e.RetryAfter())
	}
	found := 0
	err := w.persist(ctx, []*job{j}, func(ctx context.Context) error {
		now := time.Now()
		set, args := `available_ms = ?, owner = NULL, last_error = ?`, []any{now.Add(wait).UnixMilli(), reason(cause)}
		if dying {
			set, args = set+`, failed_ms = ?, failed_by = ?`, []any{int64(never), reason(cause), now.UnixMilli(), dialect.Truncate(w.group, 200)}
		}
		var err error
		found, err = q.update(ctx, []any{j.seq}, set, args, `owner = ?`, j.owner)
		return err
	})
	switch {
	case err != nil:
		log.Error("queue: recording the failure of a job failed; it will run again when its lease ends", "cause", err)
	case found == 0:
		// Its lease ran out, and the other attempt decides; or the commit of
		// Once, or of an earlier try of this update, went through although
		// the connection said otherwise.
		log.Warn("queue: a job that failed here is no longer this consumer's")
	case dying:
		log.Error("queue: job moved to the dead letters")
		for _, h := range q.hooked() {
			if h.DeadLettered != nil {
				h.DeadLettered(j.d.Topic, w.group, j.d.Attempt)
			}
		}
	}
}

// reason is the error recorded with a job, bounded and in text every database
// stores: PostgreSQL refuses invalid UTF-8 and the NUL byte.
func reason(err error) string {
	return dialect.Truncate(strings.ReplaceAll(strings.ToValidUTF8(err.Error(), string(utf8.RuneError)), "\x00", ""), 500)
}

// ackLoop deletes the jobs that ended well, together those that are waiting:
// none waits for others to arrive.
func (w *worker) ackLoop(ctx context.Context) {
	for j := range w.done {
		js := []*job{j}
	gather:
		for len(js) < ackBatch {
			select {
			case j, ok := <-w.done:
				if !ok {
					break gather
				}
				js = append(js, j)
			default:
				break gather
			}
		}
		n, tries := 0, 0
		owners := ownersOf(js)
		err := w.persist(ctx, js, func(ctx context.Context) error {
			tries++
			var err error
			n, err = w.q.remove(ctx, seqsOf(js), `owner IN (`+dialect.Marks(len(owners))+`)`, owners...)
			return err
		})
		w.forget(js...)
		switch {
		case err != nil:
			w.q.log.Error("queue: recording that jobs ended failed; they will run again", "group", w.group, "jobs", len(js), "error", err)
		case n < len(js) && tries == 1:
			w.q.log.Warn("queue: jobs ended after their lease had run out; they may run twice", "group", w.group, "jobs", len(js)-n)
		}
	}
}

// renewLoop renews the leases of the jobs of this process, and cancels the
// ones it lost, or could not renew in time, before another replica takes them.
func (w *worker) renewLoop(ctx context.Context) {
	lease := w.q.s.Lease
	tick := time.NewTicker(lease / 5)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		w.mu.Lock()
		js := make([]*job, 0, len(w.jobs))
		for _, j := range w.jobs {
			if !j.settling.Load() {
				js = append(js, j)
			}
		}
		w.mu.Unlock()
		for batch := range slices.Chunk(js, maxKeys) {
			w.renew(ctx, batch)
		}
	}
}

func (w *worker) renew(ctx context.Context, js []*job) {
	lease := w.q.s.Lease
	start := time.Now()
	c, cancel := context.WithTimeout(ctx, lease/5)
	defer cancel()
	owners, err := w.q.renew(c, js)
	if ctx.Err() != nil {
		return // every job ended
	}
	if err != nil {
		w.q.log.Warn("queue: renewing the leases of the running jobs failed; retrying", "group", w.group, "jobs", len(js), "error", err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, j := range js {
		switch {
		case err != nil:
			if time.Since(j.held) >= lease*3/4 {
				j.cancel(errExpired)
			}
		case owners[j.seq] == j.owner:
			j.held = start
		case w.jobs[j.seq] == j && !j.settling.Load(): // gone, and not because it ended
			j.cancel(errLost)
		}
	}
}

// renew extends the leases of js and returns the owner of each one's row.
func (q *Queue) renew(ctx context.Context, js []*job) (map[int64]string, error) {
	out := make(map[int64]string, len(js))
	owners := ownersOf(js)
	n, err := q.update(ctx, seqsOf(js), `available_ms = ?`, []any{time.Now().Add(q.s.Lease).UnixMilli()}, `owner IN (`+dialect.Marks(len(owners))+`)`, owners...)
	if err != nil {
		return nil, err
	}
	if n == len(js) {
		for _, j := range js {
			out[j.seq] = j.owner
		}
		return out, nil
	}
	rows, err := q.conn(ctx).QueryContext(ctx, q.q(`SELECT seq, owner FROM `+q.table+` WHERE seq IN (`+dialect.Marks(len(js))+`) AND owner IS NOT NULL`), seqsOf(js)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var seq int64
		var owner sql.NullString
		if err := rows.Scan(&seq, &owner); err != nil {
			return nil, err
		}
		out[seq] = owner.String
	}
	return out, rows.Err()
}

// expireLoop deletes the dead letters older than DeadRetention.
func (w *worker) expireLoop(ctx context.Context) {
	keep := w.q.s.DeadRetention
	tick := time.NewTicker(max(min(keep/10, time.Minute), 10*time.Millisecond))
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		for _, t := range w.topics {
			n, err := w.q.expire(ctx, t, time.Now().Add(-keep))
			w.q.removed(t, messaging.RemovedExpired, n)
			if err != nil && ctx.Err() == nil {
				w.q.log.Warn("queue: deleting old dead letters failed", "topic", t, "error", err)
			}
			if n > 0 {
				w.q.log.Info("queue: deleted old dead letters", "topic", t, "jobs", n)
			}
		}
	}
}
