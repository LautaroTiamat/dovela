// Package app implements the bookstore's use cases.
package app

import (
	"context"
	"log/slog"

	"github.com/LautaroTiamat/dovela/examples/bookstore/internal/domain"
	"github.com/LautaroTiamat/dovela/examples/bookstore/internal/ports"
	"github.com/LautaroTiamat/dovela/live"
)

// CatalogService implements the Catalog use cases.
type CatalogService struct {
	books ports.BookRepository
	uow   ports.UnitOfWork
	feed  ports.StockFeed
}

// NewCatalogService returns the catalog use cases.
func NewCatalogService(books ports.BookRepository, uow ports.UnitOfWork, feed ports.StockFeed) *CatalogService {
	return &CatalogService{books: books, uow: uow, feed: feed}
}

// AddBook adds a book to the catalog.
func (s *CatalogService) AddBook(ctx context.Context, cmd ports.CreateBook) (*domain.Book, error) {
	exists, err := s.books.ISBNExists(ctx, cmd.ISBN)
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, domain.ErrDuplicateISBN
	}
	book, err := domain.NewBook(cmd.Title, cmd.Author, cmd.ISBN, cmd.PriceCents, cmd.Stock)
	if err != nil {
		return nil, err
	}
	if err := s.books.Save(ctx, book); err != nil {
		return nil, err
	}
	return book, nil
}

// ImportBooks adds several books in one transaction: all of them, or none.
func (s *CatalogService) ImportBooks(ctx context.Context, cmds []ports.CreateBook) (int, error) {
	err := s.uow.WithinTx(ctx, func(ctx context.Context) error {
		for _, cmd := range cmds {
			if _, err := s.AddBook(ctx, cmd); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return len(cmds), nil
}

// Book returns one book.
func (s *CatalogService) Book(ctx context.Context, id int64) (*domain.Book, error) {
	return s.books.FindByID(ctx, id)
}

// Books returns a page of books and the total that match the filter.
func (s *CatalogService) Books(ctx context.Context, f ports.BookFilter) ([]domain.Book, int64, error) {
	return s.books.List(ctx, f)
}

// SellBook sells copies of a book and records the sale atomically.
func (s *CatalogService) SellBook(ctx context.Context, id int64, quantity int) (*domain.Book, error) {
	var sold *domain.Book
	err := s.uow.WithinTx(ctx, func(ctx context.Context) error {
		book, err := s.books.FindByID(ctx, id)
		if err != nil {
			return err
		}
		if err := book.Sell(quantity); err != nil {
			return err
		}
		if err := s.books.UpdateStock(ctx, book); err != nil {
			return err
		}
		if err := s.books.RecordSale(ctx, book.ID, quantity); err != nil {
			return err
		}
		sold = book
		return nil
	})
	if err != nil {
		return nil, err
	}
	// After the commit: whoever hears of the change finds it stored. The sale
	// is done, so a failure here is not one of the request.
	if err := s.feed.Publish(ctx, domain.StockChange{BookID: sold.ID, Stock: sold.Stock}); err != nil {
		slog.WarnContext(ctx, "the change of stock was not announced", "book", sold.ID, "error", err)
	}
	return sold, nil
}

// WatchStock follows the changes of stock.
func (s *CatalogService) WatchStock(ctx context.Context, after string) live.Events[domain.StockChange] {
	return s.feed.Watch(ctx, after)
}

// RemoveBook deletes a book that was never sold.
func (s *CatalogService) RemoveBook(ctx context.Context, id int64) error {
	return s.uow.WithinTx(ctx, func(ctx context.Context) error {
		if _, err := s.books.FindByID(ctx, id); err != nil {
			return err
		}
		sales, err := s.books.CountSales(ctx, id)
		if err != nil {
			return err
		}
		if sales > 0 {
			return domain.ErrBookHasSales
		}
		return s.books.Delete(ctx, id)
	})
}
