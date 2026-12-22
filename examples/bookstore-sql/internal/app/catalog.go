// Package app implements the bookstore's use cases.
package app

import (
	"context"

	"github.com/LautaroTiamat/dovela/examples/bookstoresql/internal/domain"
	"github.com/LautaroTiamat/dovela/examples/bookstoresql/internal/ports"
)

// CatalogService implements the Catalog use cases.
type CatalogService struct {
	books  ports.BookRepository
	uow    ports.UnitOfWork
	events ports.Events
}

// NewCatalogService returns the catalog use cases.
func NewCatalogService(books ports.BookRepository, uow ports.UnitOfWork, events ports.Events) *CatalogService {
	return &CatalogService{books: books, uow: uow, events: events}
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

// Book returns one book.
func (s *CatalogService) Book(ctx context.Context, id int64) (*domain.Book, error) {
	return s.books.FindByID(ctx, id)
}

// Books returns a page of books and the cursor of the next page.
func (s *CatalogService) Books(ctx context.Context, f ports.BookFilter) ([]domain.Book, string, error) {
	return s.books.List(ctx, f)
}

// SellBook sells copies of a book, records the sale and announces it,
// atomically.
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
		if err := s.events.BookSold(ctx, book.ID, quantity); err != nil {
			return err
		}
		sold = book
		return nil
	})
	if err != nil {
		return nil, err
	}
	return sold, nil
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
