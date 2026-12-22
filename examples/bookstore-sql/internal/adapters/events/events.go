// Package events announces what happens in the bookstore through the
// transactional outbox of dovela/messaging: a message is stored in the same
// transaction as the change that caused it, and a relay takes it to the
// broker. A sale that rolls back, or a simulation, publishes nothing.
package events

import (
	"context"
	"database/sql"
	"strconv"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela/outbox"
	"github.com/LautaroTiamat/dovela/messaging"
)

// TopicBookSold is the topic of sales.
const TopicBookSold = "books.sold"

// BookSold is the payload of a sale.
type BookSold struct {
	BookID   int64 `json:"book_id"`
	Quantity int   `json:"quantity"`
}

// Outbox implements ports.Events.
type Outbox struct {
	out *messaging.Outbox
}

// NewOutbox returns the events of the bookstore, stored in db.
func NewOutbox(db *sql.DB) (*Outbox, error) {
	store, err := outbox.New(db, outbox.SQLite)
	if err != nil {
		return nil, err
	}
	return &Outbox{out: messaging.NewOutbox(store)}, nil
}

// BookSold announces a sale.
func (o *Outbox) BookSold(ctx context.Context, bookID int64, quantity int) error {
	m, err := messaging.NewMessage(TopicBookSold, BookSold{BookID: bookID, Quantity: quantity})
	if err != nil {
		return err
	}
	m.Key = strconv.FormatInt(bookID, 10)
	return o.out.Publish(ctx, m)
}
