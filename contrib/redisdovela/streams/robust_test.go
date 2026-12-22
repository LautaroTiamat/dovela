package streams

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/LautaroTiamat/dovela/messaging"
)

// logBuffer collects the logs of several goroutines.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func bufferLog() (*slog.Logger, *logBuffer) {
	b := &logBuffer{}
	return slog.New(slog.NewTextHandler(b, nil)), b
}

func deadCount(t *testing.T, c *redis.Client, prefix, topic string) int64 {
	t.Helper()
	n, err := c.XLen(t.Context(), prefix+"dead:"+topic).Result()
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A refused message is named even when it is alone in its batch; a failure
// of the server is not the message's.
func TestStreamsPublishRefusedAlone(t *testing.T) {
	c, prefix := streamClient(t)
	s := New(c, Settings{Prefix: prefix}, WithLogger(quietLog()))
	if err := c.Set(t.Context(), prefix+"str", "x", 0).Err(); err != nil {
		t.Fatal(err)
	}
	var pe *messaging.PublishError
	if err := s.Publish(t.Context(), messaging.Message{Topic: "str"}); !errors.As(err, &pe) || len(pe.Failed) != 1 {
		t.Errorf("alone: %v", err)
	}
	if err := s.Publish(t.Context(), messaging.Message{Topic: "str"}, messaging.Message{Topic: "ok"}); !errors.As(err, &pe) || len(pe.Failed) != 1 || pe.Failed[0] == nil {
		t.Errorf("with another: %v", err)
	}
}

type replyError string

func (e replyError) Error() string { return string(e) }
func (e replyError) RedisError()   {}

func TestTransient(t *testing.T) {
	for msg, want := range map[string]bool{
		"OOM command not allowed when used memory > 'maxmemory'.": true,
		"LOADING Redis is loading the dataset in memory":          true,
		"READONLY You can't write against a read only replica.":   true,
		"MISCONF Errors writing to the AOF file":                  true,
		"CLUSTERDOWN The cluster is down":                         true,
		"ERR max number of clients reached":                       true,
		"BUSYGROUP Consumer Group name already exists":            false,
		"WRONGTYPE Operation against a key":                       false,
		"NOPERM this user has no permissions":                     false,
		"NOAUTH Authentication required.":                         false,
		"ERR unknown command":                                     false,
	} {
		if got := transient(fmt.Errorf("wrapped: %w", replyError(msg))); got != want {
			t.Errorf("%s: %v", msg, got)
		}
	}
	for _, err := range []error{&net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}, context.DeadlineExceeded} {
		if !transient(err) {
			t.Errorf("%v: not transient", err)
		}
	}
	for msg, want := range map[string]bool{
		"WRONGTYPE Operation against a key":                              true,
		"ERR string exceeds maximum allowed size":                        true,
		"NOPERM User app has no permissions to run the 'xadd' command":   true,
		"NOPERM No permissions to access a key":                          true,
		"NOPERM User app has no permissions to run the 'select' command": false,
		"WRONGPASS invalid username-password pair or user is disabled.":  false,
		"NOAUTH Authentication required.":                                false,
		"ERR DB index is out of range":                                   false,
		"OOM command not allowed when used memory > 'maxmemory'.":        false,
	} {
		if got := aboutCommand(fmt.Errorf("wrapped: %w", replyError(msg))); got != want {
			t.Errorf("about the command: %s: %v", msg, got)
		}
	}
}

// A certificate that cannot be trusted is no message's fault: the whole call
// fails, so the relay sets nothing aside. Subscribe does not wait for it.
func TestStreamsUntrustedCertificate(t *testing.T) {
	srv := httptest.NewUnstartedServer(nil)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()
	c := redis.NewClient(&redis.Options{Addr: srv.Listener.Addr().String(), MaxRetries: -1, TLSConfig: &tls.Config{ServerName: "example.com"}})
	defer c.Close()
	s := New(c, Settings{}, WithLogger(quietLog()))
	var pe *messaging.PublishError
	if err := s.Publish(t.Context(), messaging.Message{Topic: "a"}, messaging.Message{Topic: "b"}); err == nil || errors.As(err, &pe) {
		t.Errorf("publish: %v", err)
	}
	var cert *tls.CertificateVerificationError
	if err := s.Subscribe(t.Context(), "g", []string{"a"}, func(context.Context, messaging.Delivery) error { return nil }); !errors.As(err, &cert) {
		t.Errorf("subscribe: %v", err)
	}
}

// While one topic has many entries to go through, one with nothing left is
// not read over and over.
func TestStreamsReclaimAllRests(t *testing.T) {
	c, prefix := streamClient(t)
	ctx := t.Context()
	s := New(c, Settings{Prefix: prefix, Batch: 2, RetryDelay: 10 * time.Second}, WithLogger(quietLog()))
	a, b := prefix+"a", prefix+"b"
	if err := s.createGroups(ctx, "g", []string{a, b}); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	c.AddHook(countPending{stream: b, calls: &calls})
	for range 40 {
		if err := s.Publish(ctx, messaging.Message{Topic: "a"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "g", Consumer: "gone", Streams: []string{a, ">"}, Count: 100}).Err(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	s.s.RetryDelay = 100 * time.Millisecond
	jobs := make(chan job, 100)
	s.reclaimAll(ctx, "g", []string{a, b}, map[string]string{a: "a", b: "b"}, jobs)
	if len(jobs) != 40 || calls.Load() > 10 {
		t.Errorf("claimed %d of 40, read the empty stream %d times", len(jobs), calls.Load())
	}
}

// countPending counts the XPENDING calls on a stream.
type countPending struct {
	stream string
	calls  *atomic.Int32
}

func (countPending) DialHook(next redis.DialHook) redis.DialHook { return next }
func (countPending) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h countPending) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if a := cmd.Args(); cmd.Name() == "xpending" && a[1] == h.stream {
			h.calls.Add(1)
		}
		return next(ctx, cmd)
	}
}

// A handler that panics, even with http.ErrAbortHandler, fails its message
// like any other: the process goes on and the message ends in the dead
// letters.
func TestStreamsHandlerPanics(t *testing.T) {
	c, prefix := streamClient(t)
	log, logs := bufferLog()
	s := fast(New(c, Settings{Prefix: prefix, RetryDelay: 50 * time.Millisecond, MaxAttempts: 2}, WithLogger(log)))
	if err := s.Publish(t.Context(), messaging.Message{Topic: "t", ID: "bad"}, messaging.Message{Topic: "t", ID: "good"}); err != nil {
		t.Fatal(err)
	}
	var bad, good atomic.Int32
	subscribe(t, s, "g", []string{"t"}, func(_ context.Context, d messaging.Delivery) error {
		if d.ID == "bad" {
			bad.Add(1)
			panic(http.ErrAbortHandler)
		}
		good.Add(1)
		return nil
	})
	eventually(t, func() bool { return good.Load() == 1 && deadCount(t, c, prefix, "t") == 1 })
	if bad.Load() != 2 {
		t.Errorf("handled %d times", bad.Load())
	}
	ds, err := s.DeadLetters(t.Context(), "t", "", 1)
	if err != nil || len(ds) != 1 || ds[0].Message.ID != "bad" || ds[0].Attempts != 2 || !strings.Contains(ds[0].Error, "panicked") {
		t.Errorf("dead letters %+v %v", ds, err)
	}
	if !strings.Contains(logs.String(), "the handler of a message panicked") {
		t.Error("panic not logged")
	}
}

// A message whose deliveries never end (the process died each time) runs a
// few more times, then goes to the dead letters without running.
func TestStreamsCrashLoopEnds(t *testing.T) {
	for _, tc := range []struct {
		deliveries int
		runs       bool
	}{{3, true}, {5, true}, {6, false}, {20, false}} {
		t.Run(fmt.Sprint(tc.deliveries), func(t *testing.T) {
			c, prefix := streamClient(t)
			ctx := t.Context()
			s := fast(New(c, Settings{Prefix: prefix, RetryDelay: 50 * time.Millisecond, MaxAttempts: 3}, WithLogger(quietLog())))
			if err := s.Publish(ctx, messaging.Message{Topic: "t", ID: "killer"}); err != nil {
				t.Fatal(err)
			}
			if err := s.createGroups(ctx, "g", []string{prefix + "t"}); err != nil {
				t.Fatal(err)
			}
			r, err := c.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "g", Consumer: "crashed-0", Streams: []string{prefix + "t", ">"}, Count: 1}).Result()
			if err != nil {
				t.Fatal(err)
			}
			for i := 1; i < tc.deliveries; i++ {
				if err := c.XClaim(ctx, &redis.XClaimArgs{Stream: prefix + "t", Group: "g", Consumer: fmt.Sprintf("crashed-%d", i), Messages: []string{r[0].Messages[0].ID}}).Err(); err != nil {
					t.Fatal(err)
				}
			}
			var runs atomic.Int32
			subscribe(t, s, "g", []string{"t"}, func(context.Context, messaging.Delivery) error { runs.Add(1); return errors.New("no") })
			eventually(t, func() bool { return deadCount(t, c, prefix, "t") == 1 })
			if (runs.Load() > 0) != tc.runs {
				t.Errorf("handled %d times", runs.Load())
			}
			if ds, _ := s.DeadLetters(ctx, "t", "", 1); !tc.runs && !strings.Contains(ds[0].Error, "not handled again") {
				t.Errorf("dead letter %+v", ds)
			}
		})
	}
}

// A server that lost its data gets its consumer groups back, and no other
// topic stops meanwhile for good.
func TestStreamsGroupLost(t *testing.T) {
	c, prefix := streamClient(t)
	log, logs := bufferLog()
	s := fast(New(c, Settings{Prefix: prefix, RetryDelay: 100 * time.Millisecond}, WithLogger(log)))
	var got received
	subscribe(t, s, "g", []string{"t", "healthy"}, func(_ context.Context, d messaging.Delivery) error { got.add(d); return nil })
	publish := func(id string) {
		t.Helper()
		if err := s.Publish(t.Context(), messaging.Message{Topic: "t", ID: id}, messaging.Message{Topic: "healthy", ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	publish("before")
	eventually(t, func() bool { return len(got.all()) == 2 })
	if err := c.Del(t.Context(), prefix+"t").Err(); err != nil {
		t.Fatal(err)
	}
	publish("after")
	eventually(t, func() bool { return len(got.all()) == 4 })
	if !strings.Contains(logs.String(), "a consumer group is gone") {
		t.Error("not logged")
	}
}

// Subscribe waits for a server that is down, and fails on one that refuses.
func TestStreamsServerDownAtStart(t *testing.T) {
	c := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: time.Second})
	defer c.Close()
	log, logs := bufferLog()
	s := New(c, Settings{}, WithLogger(log))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- s.Subscribe(ctx, "g", []string{"t"}, func(context.Context, messaging.Delivery) error { return nil })
	}()
	eventually(t, func() bool { return strings.Contains(logs.String(), "cannot start consuming") })
	select {
	case err := <-done:
		t.Fatalf("gave up: %v", err)
	default:
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("stopped: %v", err)
	}

	c2, prefix := streamClient(t)
	if err := c2.Set(t.Context(), prefix+"t", "x", 0).Err(); err != nil {
		t.Fatal(err)
	}
	err := New(c2, Settings{Prefix: prefix}, WithLogger(quietLog())).Subscribe(t.Context(), "g", []string{"t"}, func(context.Context, messaging.Delivery) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "WRONGTYPE") {
		t.Errorf("wrong type: %v", err)
	}
}

// A dead letter that cannot be written leaves the message pending.
func TestStreamsDeadLetterFailureKeepsMessage(t *testing.T) {
	c, prefix := streamClient(t)
	ctx := t.Context()
	s := fast(New(c, Settings{Prefix: prefix, RetryDelay: 50 * time.Millisecond}, WithLogger(quietLog())))
	if err := c.Set(ctx, prefix+"dead:t", "x", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.Publish(ctx, messaging.Message{Topic: "t", ID: "m"}); err != nil {
		t.Fatal(err)
	}
	var runs atomic.Int32
	subscribe(t, s, "g", []string{"t"}, func(context.Context, messaging.Delivery) error {
		runs.Add(1)
		return messaging.Permanent(errors.New("no"))
	})
	eventually(t, func() bool { return runs.Load() >= 2 })
	if p, err := c.XPending(ctx, prefix+"t", "g").Result(); err != nil || p.Count != 1 {
		t.Fatalf("pending %+v %v", p, err)
	}
	if err := c.Del(ctx, prefix+"dead:t").Err(); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return deadCount(t, c, prefix, "t") == 1 })
}

// A handler slower than RetryDelay runs its message once in a process that
// is alone, and gives one dead letter.
func TestStreamsSlowHandlerAlone(t *testing.T) {
	c, prefix := streamClient(t)
	ctx := t.Context()
	s := fast(New(c, Settings{Prefix: prefix, RetryDelay: 60 * time.Millisecond}, WithLogger(quietLog())))
	if err := s.Publish(ctx, messaging.Message{Topic: "t", ID: "m"}); err != nil {
		t.Fatal(err)
	}
	var runs atomic.Int32
	subscribe(t, s, "g", []string{"t"}, func(context.Context, messaging.Delivery) error {
		runs.Add(1)
		time.Sleep(400 * time.Millisecond)
		return messaging.Permanent(errors.New("no"))
	})
	eventually(t, func() bool { return deadCount(t, c, prefix, "t") == 1 })
	time.Sleep(300 * time.Millisecond)
	if runs.Load() != 1 || deadCount(t, c, prefix, "t") != 1 {
		t.Errorf("handled %d times, %d dead letters", runs.Load(), deadCount(t, c, prefix, "t"))
	}
}

// When two replicas end up with the same message, only the one holding it
// can move it to the dead letters, and not after it was acknowledged.
func TestStreamsDeadLetterNeedsTheMessage(t *testing.T) {
	c, prefix := streamClient(t)
	ctx := t.Context()
	var h hookLog
	s := New(c, Settings{Prefix: prefix}, WithLogger(quietLog()), WithHooks(h.hooks()))
	if err := s.Publish(ctx, messaging.Message{Topic: "t", ID: "m"}); err != nil {
		t.Fatal(err)
	}
	if err := s.createGroups(ctx, "g", []string{prefix + "t"}); err != nil {
		t.Fatal(err)
	}
	r, err := c.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "g", Consumer: s.name, Streams: []string{prefix + "t", ">"}}).Result()
	if err != nil {
		t.Fatal(err)
	}
	e := r[0].Messages[0]
	j := job{stream: prefix + "t", topic: "t", entry: e, attempt: 1}
	if err := c.XClaim(ctx, &redis.XClaimArgs{Stream: prefix + "t", Group: "g", Consumer: "other", Messages: []string{e.ID}}).Err(); err != nil {
		t.Fatal(err)
	}
	s.deadLetter(ctx, "g", j, errors.New("no"))
	if n := deadCount(t, c, prefix, "t"); n != 0 {
		t.Errorf("held by another replica: %d dead letters", n)
	}
	if err := c.XAck(ctx, prefix+"t", "g", e.ID).Err(); err != nil {
		t.Fatal(err)
	}
	s.deadLetter(ctx, "g", j, errors.New("no"))
	if n := deadCount(t, c, prefix, "t"); n != 0 {
		t.Errorf("already acknowledged: %d dead letters", n)
	}
	if d, _ := h.snapshot(); len(d) != 0 {
		t.Errorf("hooks %v", d)
	}
}

// A topic with many slow failures does not hold back another's retries.
func TestStreamsReclaimIsFair(t *testing.T) {
	c, prefix := streamClient(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := fast(New(c, Settings{Prefix: prefix, RetryDelay: 100 * time.Millisecond, Concurrency: 1, Batch: 4, MaxAttempts: 1000}, WithLogger(quietLog())))
	for i := range 60 {
		if err := s.Publish(ctx, messaging.Message{Topic: "a", ID: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Publish(ctx, messaging.Message{Topic: "b", ID: "b"}); err != nil {
		t.Fatal(err)
	}
	var a atomic.Int32
	var at1 atomic.Int32
	second := make(chan int32, 1)
	subscribe(t, s, "g", []string{"a", "b"}, func(_ context.Context, d messaging.Delivery) error {
		if d.Topic == "a" {
			a.Add(1)
			time.Sleep(10 * time.Millisecond)
			return errors.New("down")
		}
		if d.Attempt == 1 {
			at1.Store(a.Load())
			return errors.New("once")
		}
		second <- a.Load() - at1.Load()
		return nil
	})
	select {
	case n := <-second:
		// New messages of a (60) may still come in between; its retries
		// may not all go first.
		if n > 100 {
			t.Errorf("%d deliveries of the other topic before the retry", n)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("not retried")
	}
}

// Messages trimmed while they waited for another attempt are reported.
func TestStreamsTrimmedPendingIsLogged(t *testing.T) {
	c, prefix := streamClient(t)
	ctx := t.Context()
	log, logs := bufferLog()
	s := fast(New(c, Settings{Prefix: prefix, RetryDelay: 100 * time.Millisecond}, WithLogger(log)))
	for range 5 {
		if err := s.Publish(ctx, messaging.Message{Topic: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	var n atomic.Int32
	subscribe(t, s, "g", []string{"t"}, func(context.Context, messaging.Delivery) error { n.Add(1); return errors.New("down") })
	eventually(t, func() bool { return n.Load() >= 5 })
	if err := c.XTrimMaxLen(ctx, prefix+"t", 0).Err(); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return strings.Contains(logs.String(), "trimmed from the stream and are lost") })
	eventually(t, func() bool { p, err := c.XPending(ctx, prefix+"t", "g").Result(); return err == nil && p.Count == 0 })
}

// Fields of another producer named like the ones of a dead letter do not
// change where a requeue goes.
func TestStreamsForeignFields(t *testing.T) {
	c, prefix := streamClient(t)
	ctx := t.Context()
	s := fast(New(c, Settings{Prefix: prefix, RetryDelay: 50 * time.Millisecond}, WithLogger(quietLog())))
	if err := c.XAdd(ctx, &redis.XAddArgs{Stream: prefix + "t", Values: []any{"id", "m1", "payload", "{}", "group", "vip", "entry", "x", "attempts", "99", "error", "fake"}}).Err(); err != nil {
		t.Fatal(err)
	}
	var ok, handled atomic.Bool
	subscribe(t, s, "billing", []string{"t"}, func(context.Context, messaging.Delivery) error {
		if ok.Load() {
			handled.Store(true)
			return nil
		}
		return messaging.Permanent(errors.New("no"))
	})
	eventually(t, func() bool { return deadCount(t, c, prefix, "t") == 1 })
	ds, err := s.DeadLetters(ctx, "t", "", 1)
	if err != nil || ds[0].Group != "billing" || ds[0].Attempts != 1 || ds[0].Error != "no" {
		t.Fatalf("dead letter %+v %v", ds, err)
	}
	ok.Store(true)
	if n, err := s.Requeue(ctx, "t", ds[0].ID); n != 1 || err != nil {
		t.Fatalf("requeue %d %v", n, err)
	}
	eventually(t, handled.Load)
}

// An entry with more fields than a script takes reaches the dead letters too.
func TestStreamsManyForeignFields(t *testing.T) {
	c, prefix := streamClient(t)
	s := fast(New(c, Settings{Prefix: prefix, RetryDelay: 50 * time.Millisecond}, WithLogger(quietLog())))
	values := []any{"id", "m1", "payload", "{}"}
	for i := range 5000 {
		values = append(values, "f"+strconv.Itoa(i), "x")
	}
	if err := c.XAdd(t.Context(), &redis.XAddArgs{Stream: prefix + "t", Values: values}).Err(); err != nil {
		t.Fatal(err)
	}
	subscribe(t, s, "billing", []string{"t"}, func(context.Context, messaging.Delivery) error { return messaging.Permanent(errors.New("no")) })
	eventually(t, func() bool { return deadCount(t, c, prefix, "t") == 1 })
	ds, err := s.DeadLetters(t.Context(), "t", "", 1)
	if err != nil || ds[0].Message.ID != "m1" || string(ds[0].Message.Payload) != "{}" {
		t.Errorf("dead letter %+v %v", ds, err)
	}
	if n, err := s.Requeue(t.Context(), "t", ds[0].ID); n != 1 || err != nil {
		t.Errorf("requeue %d %v", n, err)
	}
}

// A consumer that stops cleanly leaves the group; one that holds a message
// stays, so the message can be claimed.
func TestStreamsConsumerLeaves(t *testing.T) {
	c, prefix := streamClient(t)
	consumers := func() int {
		cs, err := c.XInfoConsumers(t.Context(), prefix+"t", "g").Result()
		if err != nil {
			t.Fatal(err)
		}
		return len(cs)
	}
	for range 3 {
		s := fast(New(c, Settings{Prefix: prefix}, WithLogger(quietLog())))
		got := make(chan struct{}, 1)
		if err := s.Publish(t.Context(), messaging.Message{Topic: "t"}); err != nil {
			t.Fatal(err)
		}
		stop := subscribe(t, s, "g", []string{"t"}, func(context.Context, messaging.Delivery) error { got <- struct{}{}; return nil })
		<-got
		stop()
	}
	if n := consumers(); n != 0 {
		t.Errorf("%d consumers left", n)
	}
	s := fast(New(c, Settings{Prefix: prefix}, WithLogger(quietLog())))
	got := make(chan struct{}, 1)
	if err := s.Publish(t.Context(), messaging.Message{Topic: "t"}); err != nil {
		t.Fatal(err)
	}
	stop := subscribe(t, s, "g", []string{"t"}, func(context.Context, messaging.Delivery) error { got <- struct{}{}; return errors.New("later") })
	<-got
	stop()
	if n := consumers(); n != 1 {
		t.Errorf("%d consumers with a message pending", n)
	}
	if p, err := c.XPending(t.Context(), prefix+"t", "g").Result(); err != nil || p.Count != 1 {
		t.Errorf("pending %+v %v", p, err)
	}
}

// The permissions of docs/TRANSPORTS.md are enough for everything, and a
// requeue without XDEL sends nothing.
func TestStreamsACL(t *testing.T) {
	if os.Getenv("REDISDOVELA_URL") == "" {
		t.Skip("needs a real server (REDISDOVELA_URL)")
	}
	c, prefix := streamClient(t)
	ctx := t.Context()
	user := "acl-" + messagingID()
	defer c.Do(context.Background(), "ACL", "DELUSER", user)
	set := func(dead string) *redis.Client {
		t.Helper()
		if err := c.Do(ctx, "ACL", "SETUSER", user, "reset", "on", ">pw", "~"+prefix+"*", "-@all", "+@connection",
			"+xadd", "+xgroup|create", "+xgroup|delconsumer", "+xreadgroup", "+xack", "+xpending", "+xclaim", "+eval", "+evalsha",
			"(~"+prefix+"dead:* "+dead+")").Err(); err != nil {
			t.Fatal(err)
		}
		uc := redis.NewClient(&redis.Options{Addr: c.Options().Addr, Username: user, Password: "pw"})
		t.Cleanup(func() { uc.Close() })
		return uc
	}
	log, logs := bufferLog()
	s := fast(New(set("+xrange +xdel +xlen +xtrim"), Settings{Prefix: prefix, RetryDelay: 50 * time.Millisecond, MaxAttempts: 2, DeadRetention: time.Hour}, WithLogger(log)))
	var ok atomic.Bool
	var handled atomic.Int32
	stop := subscribe(t, s, "g", []string{"t"}, func(context.Context, messaging.Delivery) error {
		if !ok.Load() {
			return errors.New("later")
		}
		handled.Add(1)
		return nil
	})
	if err := s.Publish(ctx, messaging.Message{Topic: "t", ID: "m"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return deadCount(t, c, prefix, "t") == 1 })
	if _, err := s.DeadLetterStats(ctx, "t"); err != nil {
		t.Error(err)
	}
	ds, err := s.DeadLetters(ctx, "t", "", 1)
	if err != nil || len(ds) != 1 {
		t.Fatalf("%v %v", ds, err)
	}
	ok.Store(true)
	if n, err := s.Requeue(ctx, "t", ds[0].ID); n != 1 || err != nil {
		t.Errorf("requeue %d %v", n, err)
	}
	eventually(t, func() bool { return handled.Load() == 1 })
	stop()
	if cs, err := c.XInfoConsumers(ctx, prefix+"t", "g").Result(); err != nil || len(cs) != 0 {
		t.Errorf("consumers left: %v %v", cs, err)
	}
	if strings.Contains(logs.String(), "NOPERM") || strings.Contains(logs.String(), "ACL") {
		t.Errorf("refused: %s", logs.String())
	}

	id, err := c.XAdd(ctx, &redis.XAddArgs{Stream: prefix + "dead:u", Values: []any{"group", "g", "id", "x", "entry", "1-1"}}).Result()
	if err != nil {
		t.Fatal(err)
	}
	if n, err := New(set("+xrange +xlen"), Settings{Prefix: prefix}, WithLogger(quietLog())).Requeue(ctx, "u", id); n != 0 || err == nil {
		t.Errorf("requeue without XDEL: %d %v", n, err)
	}
	if n := c.XLen(ctx, prefix+"u").Val(); n != 0 {
		t.Errorf("sent %d messages without XDEL", n)
	}
}
