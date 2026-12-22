package ui

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"
)

// DeadLetters manages the messages consumers gave up on, for the dead-letter
// page. The server adapts dovela.DeadLetterAdmin to it.
type DeadLetters interface {
	Topics(ctx context.Context) ([]DeadTopic, error)
	Page(ctx context.Context, topic, after string, count int) ([]DeadLetter, error)
	Requeue(ctx context.Context, topic string, ids ...string) (int, error)
	Discard(ctx context.Context, topic string, ids ...string) (int, error)
}

// DeadTopic describes the dead letters of a topic.
type DeadTopic struct {
	Topic  string
	Count  int64
	Oldest time.Time
	Limit  int64
}

// DeadLetter is one message a consumer group gave up on.
type DeadLetter struct {
	ID        string
	Group     string
	Attempts  int
	Error     string
	MessageID string
	Key       string
	Time      time.Time
	Headers   map[string]string
	Payload   []byte
}

const (
	// deadPageSize is how many dead letters a page lists.
	deadPageSize = 25
	// deadPayloadShown bounds the payload shown of each dead letter.
	deadPayloadShown = 8 << 10
	// deadTimeout bounds each call to the broker.
	deadTimeout = 5 * time.Second
	// maxDeadID bounds an ID taken from a form or a link.
	maxDeadID = 64
	// maxDeadForm bounds the form of an action: 50 IDs and a topic.
	maxDeadForm = 8 << 10
	// deadFieldShown and deadHeadersShown bound the rest of a dead letter:
	// whoever publishes messages chooses every part of it.
	deadFieldShown   = 1 << 10
	deadHeadersShown = 50
	// maxDeadNesting is the deepest JSON shown indented. The indentation
	// grows with the square of the depth: 8 KiB of "[" take 33 MB.
	maxDeadNesting = 32
)

// deadView is a dead letter as the page shows it.
type deadView struct {
	DeadLetter
	When string
	// Fixed: the ID is too long to act on, so it cannot be selected.
	Fixed     bool
	HeaderKVs [][2]string
	// MoreHeaders counts the headers not shown.
	MoreHeaders int
	Body        string
	Binary      bool
	Truncated   bool
}

// deadTopicView is a topic as the page shows it.
type deadTopicView struct {
	DeadTopic
	Since   string
	Percent int
}

func utc(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02 15:04:05") + " UTC"
}

func newDeadView(dl DeadLetter) deadView {
	v := deadView{DeadLetter: dl, When: utc(dl.Time), Fixed: len(dl.ID) > maxDeadID}
	for _, f := range []*string{&v.ID, &v.Group, &v.Error, &v.MessageID, &v.Key} {
		*f = clip(*f, deadFieldShown)
	}
	keys := make([]string, 0, len(dl.Headers))
	for k := range dl.Headers {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if len(keys) > deadHeadersShown {
		keys, v.MoreHeaders = keys[:deadHeadersShown], len(keys)-deadHeadersShown
	}
	for _, k := range keys {
		v.HeaderKVs = append(v.HeaderKVs, [2]string{clip(k, deadFieldShown), clip(dl.Headers[k], deadFieldShown)})
	}
	body := dl.Payload
	if len(body) > deadPayloadShown {
		body, v.Truncated = cutRune(body[:deadPayloadShown]), true
	}
	switch {
	case !utf8.Valid(body):
		v.Binary = true
	case v.Truncated:
		v.Body = string(body)
	default:
		v.Body = indented(body)
	}
	return v
}

// cutRune drops the character that a cut left in half at the end of b.
func cutRune(b []byte) []byte {
	for range utf8.UTFMax - 1 {
		if r, n := utf8.DecodeLastRune(b); r != utf8.RuneError || n != 1 {
			break
		}
		b = b[:len(b)-1]
	}
	return b
}

// clip shortens s to about n bytes, marking the cut.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return string(cutRune([]byte(s[:n]))) + "…"
}

// indented is b indented if it is JSON, and as it is if it is not, or if it
// nests so deep that the indentation would dwarf it.
func indented(b []byte) string {
	if !json.Valid(b) || nesting(b) > maxDeadNesting {
		return string(b)
	}
	var out bytes.Buffer
	if json.Indent(&out, b, "", "  ") != nil || out.Len() > 4*deadPayloadShown {
		return string(b)
	}
	return out.String()
}

// nesting is how deep the arrays and objects of the JSON b go.
func nesting(b []byte) int {
	depth, deepest := 0, 0
	quoted := false
	for i := 0; i < len(b); i++ {
		switch c := b[i]; {
		case quoted && c == '\\':
			i++
		case c == '"':
			quoted = !quoted
		case quoted:
		case c == '[', c == '{':
			depth++
			deepest = max(deepest, depth)
		case c == ']', c == '}':
			depth--
		}
	}
	return deepest
}

// seal signs the outcome of an action of page in the address it redirects to,
// so that a link cannot show a reader an action that never happened.
func (s *session) seal(page string, outcome ...string) string {
	m := hmac.New(sha256.New, []byte(s.csrf))
	m.Write([]byte("dovela docs " + page))
	for _, v := range outcome {
		m.Write([]byte("\x00" + v))
	}
	return hex.EncodeToString(m.Sum(nil)[:16])
}

// deadAllowed reports whether the reader of s may use the dead-letter page.
func (d *docs) deadAllowed(s *session) bool {
	return d.cfg.DeadLetters != nil && allowed(s, d.cfg.DeadLetterRoles)
}

// deadLettersPage lists the topics with their dead letters and, for the
// topic asked for, a page of them.
func (d *docs) deadLettersPage(w http.ResponseWriter, r *http.Request, s *session) {
	if d.cfg.DeadLetters == nil {
		d.notFound(w, r)
		return
	}
	p := d.page(r, s, "nav.deadLetters", "dead-letters")
	if !d.deadAllowed(s) {
		p.Error = p.T("dl.denied", withRoles(d.cfg.DeadLetterRoles))
		d.render(w, r, http.StatusForbidden, "deadletters", p)
		return
	}
	q := r.URL.Query()
	if done, n := q.Get("done"), q.Get("n"); done != "" && hmac.Equal([]byte(q.Get("s")), []byte(s.seal("dead letters", q.Get("topic"), done, n))) {
		p.DeadDone, p.DeadCount = done, atoiMax(n)
	}
	ctx, cancel := context.WithTimeout(r.Context(), deadTimeout)
	defer cancel()
	topics, err := d.cfg.DeadLetters.Topics(ctx)
	if err != nil {
		d.logger.WarnContext(r.Context(), "dovela: docs: reading the dead letters failed", "error", err)
		p.Error = p.T("dl.unavailable")
		d.render(w, r, http.StatusServiceUnavailable, "deadletters", p)
		return
	}
	for _, t := range topics {
		v := deadTopicView{DeadTopic: t, Since: utc(t.Oldest)}
		if t.Limit > 0 {
			v.Percent = int(min(100, t.Count*100/t.Limit))
		}
		p.DeadTopics = append(p.DeadTopics, v)
	}
	topic := q.Get("topic")
	if topic == "" {
		d.render(w, r, http.StatusOK, "deadletters", p)
		return
	}
	known := slices.IndexFunc(topics, func(t DeadTopic) bool { return t.Topic == topic })
	if known < 0 {
		d.notFound(w, r)
		return
	}
	topic = topics[known].Topic
	p.DeadTopic, p.DeadAfter, p.DeadTotal = topic, q.Get("after"), topics[known].Count
	// The page number rides along in the links: a cursor cannot tell it. A
	// link without one, or one that no longer fits the count, shows none.
	p.DeadPages = max(1, (p.DeadTotal+deadPageSize-1)/deadPageSize)
	if p.DeadAfter == "" {
		p.DeadPage = 1
	} else if n, err := strconv.ParseInt(q.Get("page"), 10, 64); err == nil && n > 1 && n <= p.DeadPages {
		p.DeadPage = n
	}
	if len(p.DeadAfter) > maxDeadID {
		p.Error = p.T("dl.badLink")
		d.render(w, r, http.StatusBadRequest, "deadletters", p)
		return
	}
	page, err := d.cfg.DeadLetters.Page(ctx, topic, p.DeadAfter, deadPageSize+1)
	if err != nil && p.DeadAfter != "" {
		// The brokers refuse an ID they could not have given. If the first
		// page reads, the link is what failed, not the broker: a bad link
		// is no outage worth a warning.
		if _, ferr := d.cfg.DeadLetters.Page(ctx, topic, "", 1); ferr == nil {
			p.Error = p.T("dl.badLink")
			d.render(w, r, http.StatusBadRequest, "deadletters", p)
			return
		}
	}
	if err != nil {
		d.logger.WarnContext(r.Context(), "dovela: docs: reading the dead letters failed", "topic", topic, "error", err)
		p.Error = p.T("dl.unavailable")
		d.render(w, r, http.StatusServiceUnavailable, "deadletters", p)
		return
	}
	if len(page) > deadPageSize {
		page = page[:deadPageSize]
		p.DeadNext = page[len(page)-1].ID
	}
	for _, dl := range page {
		p.DeadLetters = append(p.DeadLetters, newDeadView(dl))
	}
	d.render(w, r, http.StatusOK, "deadletters", p)
}

// deadLettersAct requeues or discards the selected dead letters of a topic,
// then goes back to the page it came from (post, redirect, get).
func (d *docs) deadLettersAct(w http.ResponseWriter, r *http.Request, s *session) {
	if d.cfg.DeadLetters == nil {
		d.notFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxDeadForm)
	if err := r.ParseForm(); err != nil {
		d.jsonError(w, r, http.StatusBadRequest, "invalid_input", "api.deadInvalid")
		return
	}
	action := r.PostFormValue("action")
	kind := map[string]string{"requeue": ActionDeadRequeue, "discard": ActionDeadDiscard}[action]
	topic, ids := r.PostFormValue("topic"), r.PostForm["id"]
	// Every attempt is recorded, whatever became of it.
	a := Action{Kind: kind, Method: s.method(), Subject: s.subject(), Topic: clip(topic, 256), IDs: recordedIDs(ids)}
	refuse := func(status int, code, key string) {
		a.Status = status
		if kind != "" {
			d.record(r, a)
		}
		d.jsonError(w, r, status, code, key)
	}
	if !d.deadAllowed(s) {
		refuse(http.StatusForbidden, "forbidden", "api.deadForbidden")
		return
	}
	if kind == "" || len(ids) > 2*deadPageSize || slices.ContainsFunc(ids, func(id string) bool { return id == "" || len(id) > maxDeadID }) {
		refuse(http.StatusBadRequest, "invalid_input", "api.deadInvalid")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), deadTimeout)
	defer cancel()
	topics, err := d.cfg.DeadLetters.Topics(ctx)
	if err != nil {
		d.logger.WarnContext(r.Context(), "dovela: docs: reading the dead letters failed", "error", err)
		refuse(http.StatusServiceUnavailable, "unavailable", "api.deadUnavailable")
		return
	}
	known := slices.IndexFunc(topics, func(t DeadTopic) bool { return t.Topic == topic })
	if known < 0 {
		a.Status = http.StatusNotFound
		d.record(r, a)
		d.notFound(w, r)
		return
	}
	topic = topics[known].Topic
	done, n := "none", 0
	if len(ids) > 0 {
		if action == "requeue" {
			n, err = d.cfg.DeadLetters.Requeue(ctx, topic, ids...)
			done = "requeued"
		} else {
			n, err = d.cfg.DeadLetters.Discard(ctx, topic, ids...)
			done = "discarded"
		}
		if err != nil {
			d.logger.WarnContext(r.Context(), "dovela: docs: managing the dead letters failed", "topic", topic, "action", kind, "handled", n, "error", err)
			done = "error"
			if n > 0 {
				done = "partial"
			}
		} else if n == 0 {
			done = "gone"
		}
		a.Count, a.Status = n, http.StatusSeeOther
		if err != nil {
			a.Status = http.StatusServiceUnavailable
		}
		d.record(r, a)
	}
	back := url.Values{"topic": {topic}, "done": {done}, "n": {strconv.Itoa(n)}, "s": {s.seal("dead letters", topic, done, strconv.Itoa(n))}}
	if after := r.PostFormValue("after"); after != "" && len(after) <= maxDeadID {
		back.Set("after", after)
		if page, err := strconv.Atoi(r.PostFormValue("page")); err == nil && page > 1 {
			back.Set("page", strconv.Itoa(page))
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, d.cfg.Prefix+"/dead-letters?"+back.Encode(), http.StatusSeeOther)
}

// recordedIDs are the IDs of an action for its record, bounded: an action
// refused for having too many, or too long ones, is recorded too.
func recordedIDs(ids []string) []string {
	out := make([]string, 0, min(len(ids), 2*deadPageSize))
	for _, id := range ids[:cap(out)] {
		out = append(out, clip(id, maxDeadID))
	}
	return out
}

// atoiMax reads a small count from a link; anything else is 0.
func atoiMax(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > 1000 {
		return 0
	}
	return n
}

// DeadURL is the link to a page of the dead letters of topic.
func (p *page) DeadURL(topic, after string) string {
	q := url.Values{"topic": {topic}}
	if after != "" {
		q.Set("after", after)
	}
	return p.Prefix + "/dead-letters?" + q.Encode()
}

// DeadNextURL is the link to the page after the one read, numbered when the
// one read is.
func (p *page) DeadNextURL() string {
	q := url.Values{"topic": {p.DeadTopic}, "after": {p.DeadNext}}
	if p.DeadPage > 0 {
		q.Set("page", strconv.FormatInt(p.DeadPage+1, 10))
	}
	return p.Prefix + "/dead-letters?" + q.Encode()
}
