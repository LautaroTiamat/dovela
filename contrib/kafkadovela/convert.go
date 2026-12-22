package kafkadovela

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/LautaroTiamat/dovela/messaging"
)

// Headers the broker adds to messages. The others are the message's own.
const (
	headerID      = "dovela.id"       // Message.ID
	headerTime    = "dovela.time"     // Message.Time, in Unix milliseconds
	headerAttempt = "dovela.attempt"  // retries: deliveries so far
	headerDue     = "dovela.due"      // retries: when to deliver it, in Unix milliseconds
	headerGroup   = "dovela.group"    // dead letters: the group that gave up
	headerDeaths  = "dovela.attempts" // dead letters: the deliveries it had
	headerError   = "dovela.error"    // dead letters: the last failure
	headerKey     = "dovela.key"      // dead letters: Message.Key, as the record key is their ID
)

func reserved(name string) bool { return strings.HasPrefix(name, "dovela.") }

// record converts m to a record of the Kafka topic name, or reports why Kafka
// could not carry it.
func record(name string, m messaging.Message) (*kgo.Record, error) {
	if m.ID == "" {
		// Consumers deduplicate by ID: every message needs its own.
		m.ID = messaging.NewID()
	}
	t := m.Time
	if t.IsZero() {
		t = time.Now()
	}
	h := make([]kgo.RecordHeader, 0, len(m.Headers)+2)
	h = append(h, header(headerID, m.ID), header(headerTime, strconv.FormatInt(t.UnixMilli(), 10)))
	for k, v := range m.Headers {
		if reserved(k) {
			return nil, fmt.Errorf("the header %q is reserved", clip(k, 100))
		}
		if k == "" {
			return nil, errors.New("a header has no name")
		}
		h = append(h, header(k, v))
	}
	// The time of the record is when Kafka gets it, which is what its
	// retention counts from: a message may wait long in an outbox.
	return &kgo.Record{Topic: name, Key: keyBytes(m.Key), Value: value(m.Payload), Headers: h}, nil
}

func header(k, v string) kgo.RecordHeader { return kgo.RecordHeader{Key: k, Value: []byte(v)} }

// keyBytes leaves out an empty key: Kafka would send every such message to
// the same partition.
func keyBytes(k string) []byte {
	if k == "" {
		return nil
	}
	return []byte(k)
}

// value never returns nil, which deletes a key in a compacted topic.
func value(p []byte) []byte {
	if p == nil {
		return []byte{}
	}
	return p
}

// get returns the last header with the name k.
func get(r *kgo.Record, k string) (string, bool) {
	for i := len(r.Headers) - 1; i >= 0; i-- {
		if r.Headers[i].Key == k {
			return string(r.Headers[i].Value), true
		}
	}
	return "", false
}

func getInt(r *kgo.Record, k string) int64 {
	v, _ := get(r, k)
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// getCount is the header k as a number of deliveries: 0 if it makes no sense.
func getCount(r *kgo.Record, k string) int {
	v, _ := get(r, k)
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0
	}
	return min(n, 1<<30)
}

// messageID is the ID of the message of r. One that another producer wrote
// without any gets its place in Kafka, the same in every delivery.
func messageID(r *kgo.Record) string {
	if id, ok := get(r, headerID); ok && id != "" {
		return id
	}
	return fmt.Sprintf("%s/%d/%d", r.Topic, r.Partition, r.Offset)
}

// message converts a record of topic.
func message(topic string, r *kgo.Record) messaging.Message {
	m := messaging.Message{ID: messageID(r), Topic: topic, Key: string(r.Key), Payload: r.Value}
	if ms := getInt(r, headerTime); ms != 0 {
		m.Time = time.UnixMilli(ms).UTC()
	} else if !r.Timestamp.IsZero() {
		m.Time = r.Timestamp.UTC()
	}
	for _, h := range r.Headers {
		if !reserved(h.Key) {
			if m.Headers == nil {
				m.Headers = make(map[string]string, len(r.Headers))
			}
			m.Headers[h.Key] = string(h.Value)
		}
	}
	return m
}

// again returns the same message as r for the Kafka topic name, without what
// an earlier move noted on it, and with extra headers.
func again(name string, r *kgo.Record, extra ...kgo.RecordHeader) *kgo.Record {
	h := make([]kgo.RecordHeader, 0, len(r.Headers)+len(extra)+1)
	h = append(h, header(headerID, messageID(r)))
	for _, x := range r.Headers {
		if !reserved(x.Key) || x.Key == headerTime {
			h = append(h, x)
		}
	}
	if _, ok := get(r, headerTime); !ok && !r.Timestamp.IsZero() {
		h = append(h, header(headerTime, strconv.FormatInt(r.Timestamp.UnixMilli(), 10)))
	}
	return &kgo.Record{Topic: name, Key: r.Key, Value: value(r.Value), Headers: append(h, extra...)}
}

// idTime is when a UUIDv7 was made; zero if id is not one.
func idTime(id string) time.Time {
	if !validID(id) {
		return time.Time{}
	}
	ms, err := strconv.ParseInt(id[0:8]+id[9:13], 16, 64)
	if err != nil {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// validID reports whether id is a UUIDv7 as messaging.NewID writes it.
func validID(id string) bool {
	if len(id) != 36 || id[14] != '7' {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
		} else if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
