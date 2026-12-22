package rabbitdovela

import (
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/LautaroTiamat/dovela/messaging"
)

// Headers the broker adds to messages. The others are the message's own.
const (
	headerKey     = "dovela.key"      // Message.Key
	headerTime    = "dovela.time"     // Message.Time, in Unix milliseconds
	headerAttempt = "dovela.attempt"  // deliveries before the message last moved
	headerGroup   = "dovela.group"    // dead letters: the group that gave up
	headerDeaths  = "dovela.attempts" // dead letters: the deliveries it had
	headerError   = "dovela.error"    // dead letters: the last failure
	headerDeadID  = "dovela.dead_id"  // dead letters: their ID, a UUIDv7
)

// reserved reports whether RabbitMQ or this package give the header a
// meaning of their own: CC and BCC send the message to more queues, and the
// x- ones tell what happened to it on the server.
func reserved(name string) bool {
	if name == "CC" || name == "BCC" || strings.HasPrefix(name, "dovela.") {
		return true
	}
	for _, p := range [...]string{"x-death", "x-first-death", "x-last-death", "x-delivery-count", "x-acquired-count", "x-opt-"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// maxHeaders bounds the headers of a message: they travel in one frame, and
// RabbitMQ closes the connection for one above 128 KiB.
const maxHeaders = 64 << 10

// publishing converts m, or reports why RabbitMQ could not carry it.
func publishing(m messaging.Message) (amqp.Publishing, error) {
	if m.ID == "" {
		// Consumers deduplicate by ID: every message needs its own.
		m.ID = messaging.NewID()
	}
	if len(m.ID) > maxName {
		return amqp.Publishing{}, fmt.Errorf("the message ID has %d bytes, and RabbitMQ takes %d", len(m.ID), maxName)
	}
	t := m.Time
	if t.IsZero() {
		t = time.Now()
	}
	h := make(amqp.Table, len(m.Headers)+2)
	size := len(m.Key)
	for k, v := range m.Headers {
		switch {
		case reserved(k):
			return amqp.Publishing{}, fmt.Errorf("the header %q is reserved", clip(k, 100))
		case k == "" || len(k) > maxName:
			return amqp.Publishing{}, fmt.Errorf("a header name must have 1 to %d bytes", maxName)
		}
		h[k] = v
		size += len(k) + len(v) + 6
	}
	if size > maxHeaders {
		return amqp.Publishing{}, errors.New("the headers and the key take more than 64 KiB")
	}
	if m.Key != "" {
		h[headerKey] = m.Key
	}
	h[headerTime] = t.UnixMilli()
	return amqp.Publishing{MessageId: m.ID, ContentType: "application/json", DeliveryMode: amqp.Persistent,
		Timestamp: t, Headers: h, Body: m.Payload}, nil
}

// message converts a delivery of topic. Header values of other types than
// text, which only other producers write, are left out.
func message(topic string, d *amqp.Delivery) messaging.Message {
	m := messaging.Message{ID: d.MessageId, Topic: topic, Payload: d.Body}
	m.Key, _ = d.Headers[headerKey].(string)
	if ms, ok := d.Headers[headerTime].(int64); ok {
		m.Time = time.UnixMilli(ms).UTC()
	} else if !d.Timestamp.IsZero() {
		m.Time = d.Timestamp.UTC()
	}
	for k, v := range d.Headers {
		if s, ok := v.(string); ok && !reserved(k) {
			if m.Headers == nil {
				m.Headers = make(map[string]string, len(d.Headers))
			}
			m.Headers[k] = s
		}
	}
	return m
}

// again returns the publishing that moves d to another queue: the same
// message, without what the server or an earlier move noted on it.
func again(d *amqp.Delivery) amqp.Publishing {
	h := make(amqp.Table, len(d.Headers)+4)
	maps.Copy(h, d.Headers)
	maps.DeleteFunc(h, func(k string, _ any) bool { return reserved(k) && k != headerKey && k != headerTime })
	// Not UserId: RabbitMQ refuses one that is not the user of this
	// connection.
	return amqp.Publishing{Headers: h, ContentType: d.ContentType, ContentEncoding: d.ContentEncoding, DeliveryMode: amqp.Persistent,
		Priority: d.Priority, CorrelationId: d.CorrelationId, ReplyTo: d.ReplyTo, MessageId: d.MessageId, Timestamp: d.Timestamp,
		Type: d.Type, AppId: d.AppId, Body: d.Body}
}

// number reads an integer header, whatever its width.
func number(v any) int {
	switch n := v.(type) {
	case int64:
		return int(n)
	case int32:
		return int(n)
	case int16:
		return int(n)
	case int8:
		return int(n)
	case byte:
		return int(n)
	}
	return 0
}

// attempt is the number of this delivery: those before the message last
// moved, the ones its queue counted since, and this one.
func attempt(d *amqp.Delivery) int {
	n := number(d.Headers["x-delivery-count"])
	if n == 0 && d.Redelivered {
		n = 1
	}
	return number(d.Headers[headerAttempt]) + n + 1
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
