// Package feed carries the changes of stock to the clients that watch them.
package feed

import (
	"context"

	"github.com/LautaroTiamat/dovela/examples/bookstore/internal/domain"
	"github.com/LautaroTiamat/dovela/live"
)

// topic is the only one of the bookstore: whoever watches gets every change.
const topic = "stock"

// StockFeed implements ports.StockFeed with a hub. Give the hub a broadcaster
// (contrib/redisdovela/broadcast) when the service has several replicas.
type StockFeed struct {
	hub *live.Hub[domain.StockChange]
}

// NewStockFeed returns a feed over hub.
func NewStockFeed(hub *live.Hub[domain.StockChange]) *StockFeed { return &StockFeed{hub: hub} }

// Publish tells the watchers about a change.
func (f *StockFeed) Publish(ctx context.Context, c domain.StockChange) error {
	return f.hub.Publish(ctx, topic, "stock", c)
}

// Watch follows the changes.
func (f *StockFeed) Watch(ctx context.Context, after string) live.Events[domain.StockChange] {
	return f.hub.Subscribe(ctx, after, topic)
}
