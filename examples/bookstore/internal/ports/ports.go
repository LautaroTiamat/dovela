// Package ports declares the boundaries of the bookstore: what the outside
// world can ask of it (inbound ports) and what it needs from infrastructure
// (outbound ports).
package ports

import (
	"context"

	"github.com/LautaroTiamat/dovela/examples/bookstore/internal/domain"
	"github.com/LautaroTiamat/dovela/live"
	"github.com/LautaroTiamat/dovela/page"
)

// CreateBook is the data needed to add a book.
type CreateBook struct {
	Title      string
	Author     string
	ISBN       string
	PriceCents int64
	Stock      int
}

// BookFilter selects a page of books.
type BookFilter struct {
	Author string
	Page   page.Request
}

// Catalog manages the books for sale.
type Catalog interface {
	// AddBook adds a book to the catalog.
	AddBook(ctx context.Context, cmd CreateBook) (*domain.Book, error)
	// ImportBooks adds several books atomically: all of them, or none. It
	// returns how many it added.
	ImportBooks(ctx context.Context, cmds []CreateBook) (int, error)
	// Book returns one book.
	Book(ctx context.Context, id int64) (*domain.Book, error)
	// Books returns a page of books and the total that match the filter.
	Books(ctx context.Context, f BookFilter) ([]domain.Book, int64, error)
	// SellBook sells copies of a book and records the sale.
	SellBook(ctx context.Context, id int64, quantity int) (*domain.Book, error)
	// WatchStock follows the changes of stock, from the one after the given
	// event if there is one.
	WatchStock(ctx context.Context, after string) live.Events[domain.StockChange]
	// RemoveBook deletes a book that was never sold.
	RemoveBook(ctx context.Context, id int64) error
}

// BookRepository stores books and their sales.
type BookRepository interface {
	// Save inserts a new book and sets its ID.
	Save(ctx context.Context, b *domain.Book) error
	// FindByID loads a book or fails with ErrBookNotFound.
	FindByID(ctx context.Context, id int64) (*domain.Book, error)
	// ISBNExists reports whether a book already uses the ISBN.
	ISBNExists(ctx context.Context, isbn string) (bool, error)
	// List returns a page of books and the total that match the filter.
	List(ctx context.Context, f BookFilter) ([]domain.Book, int64, error)
	// UpdateStock persists the stock of a book.
	UpdateStock(ctx context.Context, b *domain.Book) error
	// RecordSale stores a sale of quantity copies.
	RecordSale(ctx context.Context, bookID int64, quantity int) error
	// CountSales returns how many sales a book has.
	CountSales(ctx context.Context, bookID int64) (int64, error)
	// Delete removes a book.
	Delete(ctx context.Context, id int64) error
}

// StockFeed carries the changes of stock to whoever watches them.
type StockFeed interface {
	// Publish tells the watchers about a change that is already stored.
	Publish(ctx context.Context, c domain.StockChange) error
	// Watch follows the changes, from the one after the given event if there
	// is one.
	Watch(ctx context.Context, after string) live.Events[domain.StockChange]
}

// UnitOfWork runs a function atomically: all of its writes are committed, or
// none.
type UnitOfWork interface {
	// WithinTx runs fn in a transaction.
	WithinTx(ctx context.Context, fn func(ctx context.Context) error) error
}
