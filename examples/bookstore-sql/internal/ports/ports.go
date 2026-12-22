// Package ports declares the boundaries of the bookstore: what the outside
// world can ask of it (inbound ports) and what it needs from infrastructure
// (outbound ports).
package ports

import (
	"context"

	"github.com/LautaroTiamat/dovela/examples/bookstoresql/internal/domain"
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

// BookFilter selects a page of books: the first one, or the one after the
// cursor of the previous page.
type BookFilter struct {
	Author string
	After  page.After
}

// Catalog manages the books for sale.
type Catalog interface {
	// AddBook adds a book to the catalog.
	AddBook(ctx context.Context, cmd CreateBook) (*domain.Book, error)
	// Book returns one book.
	Book(ctx context.Context, id int64) (*domain.Book, error)
	// Books returns a page of books and the cursor of the next page, empty on
	// the last one.
	Books(ctx context.Context, f BookFilter) ([]domain.Book, string, error)
	// SellBook sells copies of a book and records the sale.
	SellBook(ctx context.Context, id int64, quantity int) (*domain.Book, error)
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
	// List returns a page of books and the cursor of the next page, empty on
	// the last one. A cursor it cannot read is page.ErrInvalidCursor.
	List(ctx context.Context, f BookFilter) ([]domain.Book, string, error)
	// UpdateStock persists the stock of a book.
	UpdateStock(ctx context.Context, b *domain.Book) error
	// RecordSale stores a sale of quantity copies.
	RecordSale(ctx context.Context, bookID int64, quantity int) error
	// CountSales returns how many sales a book has.
	CountSales(ctx context.Context, bookID int64) (int64, error)
	// Delete removes a book.
	Delete(ctx context.Context, id int64) error
}

// Events announces what happened in the bookstore to other services.
type Events interface {
	// BookSold announces a sale. Inside a unit of work it is published only
	// if the unit commits.
	BookSold(ctx context.Context, bookID int64, quantity int) error
}

// UnitOfWork runs a function atomically: all of its writes are committed, or
// none.
type UnitOfWork interface {
	// WithinTx runs fn in a transaction.
	WithinTx(ctx context.Context, fn func(ctx context.Context) error) error
}
