// Package rest exposes the bookstore over HTTP. Dovela generates the routing,
// input binding, validation and documentation from these handlers.
package rest

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/examples/bookstoresql/internal/domain"
	"github.com/LautaroTiamat/dovela/examples/bookstoresql/internal/ports"
	"github.com/LautaroTiamat/dovela/page"
)

// BookHandler serves the catalog endpoints.
type BookHandler struct {
	catalog ports.Catalog
}

// NewBookHandler returns the catalog endpoints.
func NewBookHandler(catalog ports.Catalog) *BookHandler {
	return &BookHandler{catalog: catalog}
}

// Book is a book as the API returns it.
type Book struct {
	// ID identifies the book.
	ID int64 `json:"id" example:"42"`
	// Title of the book.
	Title string `json:"title" example:"The Left Hand of Darkness"`
	// Author of the book.
	Author string `json:"author" example:"Ursula K. Le Guin"`
	// ISBN is the 13-digit ISBN.
	ISBN string `json:"isbn" example:"9780441478125"`
	// PriceCents is the price in cents.
	PriceCents int64 `json:"price_cents" example:"1599"`
	// Stock is the number of copies available.
	Stock int `json:"stock" example:"12"`
	// CreatedAt is when the book was added.
	CreatedAt time.Time `json:"created_at"`
}

func toBook(b *domain.Book) Book {
	return Book{ID: b.ID, Title: b.Title, Author: b.Author, ISBN: b.ISBN, PriceCents: b.PriceCents, Stock: b.Stock, CreatedAt: b.CreatedAt}
}

// NewBookRequest is the body of a book creation.
type NewBookRequest struct {
	// Title of the book.
	Title string `json:"title" validate:"required,max=200" example:"The Left Hand of Darkness"`
	// Author of the book.
	Author string `json:"author" validate:"required,max=120" example:"Ursula K. Le Guin"`
	// ISBN is the 13-digit ISBN, digits only.
	ISBN string `json:"isbn" validate:"required,pattern=^[0-9]{13}$" example:"9780441478125"`
	// PriceCents is the price in cents.
	PriceCents int64 `json:"price_cents" validate:"min=1,max=10000000" example:"1599"`
	// Stock is the initial number of copies.
	Stock int `json:"stock" validate:"min=0,max=100000" example:"12"`
}

// CreateBookInput is the input of CreateBook.
type CreateBookInput struct {
	Body NewBookRequest `body:""`
}

// CreateBook adds a book to the catalog.
//
// The ISBN must be unique. The response carries a Location header with the
// URL of the new book.
//
//dovela:route POST /api/v1/books
func (h *BookHandler) CreateBook(ctx context.Context, in CreateBookInput) (dovela.Response[Book], error) {
	b, err := h.catalog.AddBook(ctx, ports.CreateBook{
		Title: in.Body.Title, Author: in.Body.Author, ISBN: in.Body.ISBN,
		PriceCents: in.Body.PriceCents, Stock: in.Body.Stock,
	})
	if err != nil {
		return dovela.Response[Book]{}, err
	}
	return dovela.Response[Book]{
		Header: http.Header{"Location": {"/api/v1/books/" + strconv.FormatInt(b.ID, 10)}},
		Body:   toBook(b),
	}, nil
}

// BookIDInput selects one book.
type BookIDInput struct {
	// ID of the book.
	ID int64 `path:"id" validate:"min=1" example:"42"`
}

// GetBook returns one book.
//
//dovela:route GET /api/v1/books/{id}
//dovela:security none
func (h *BookHandler) GetBook(ctx context.Context, in BookIDInput) (Book, error) {
	b, err := h.catalog.Book(ctx, in.ID)
	if err != nil {
		return Book{}, err
	}
	return toBook(b), nil
}

// ListBooksInput filters and paginates the catalog, by cursor: the first
// page without after, then each one with the next of the previous page.
type ListBooksInput struct {
	// After is the next field of the previous page.
	After string `query:"after" validate:"max=1024"`
	// Size is the number of books per page.
	Size int `query:"size" default:"20" validate:"min=1,max=100"`
	// Author keeps only the books of this author.
	Author string `query:"author" validate:"max=120"`
}

// BookPage is a page of books.
type BookPage struct {
	// Items are the books of the page.
	Items []Book `json:"items"`
	// Next is the cursor of the next page, for after. It is missing on the last page.
	Next string `json:"next,omitempty" example:"WyIzYjI0OGU1NSIsNDJd"`
}

// ListBooks returns a page of the catalog.
//
//dovela:route GET /api/v1/books
//dovela:security none
func (h *BookHandler) ListBooks(ctx context.Context, in ListBooksInput) (BookPage, error) {
	a := page.After{Cursor: in.After, Size: in.Size}.Normalize(20, 100)
	books, next, err := h.catalog.Books(ctx, ports.BookFilter{Author: in.Author, After: a})
	if err != nil {
		return BookPage{}, err
	}
	out := BookPage{Items: make([]Book, 0, len(books)), Next: next}
	for i := range books {
		out.Items = append(out.Items, toBook(&books[i]))
	}
	return out, nil
}

// SaleRequest is the body of a sale.
type SaleRequest struct {
	// Quantity is the number of copies sold.
	Quantity int `json:"quantity" validate:"required,min=1,max=100" example:"2"`
}

// SellBookInput is the input of SellBook.
type SellBookInput struct {
	// ID of the book.
	ID   int64       `path:"id" validate:"min=1" example:"42"`
	Body SaleRequest `body:""`
}

// SellBook sells copies of a book.
//
// Stock and the sale record change atomically: either both are stored or
// neither is.
//
//dovela:route POST /api/v1/books/{id}/sales
func (h *BookHandler) SellBook(ctx context.Context, in SellBookInput) (Book, error) {
	b, err := h.catalog.SellBook(ctx, in.ID, in.Body.Quantity)
	if err != nil {
		return Book{}, err
	}
	return toBook(b), nil
}

// DeleteBook removes a book that was never sold.
//
//dovela:route DELETE /api/v1/books/{id}
func (h *BookHandler) DeleteBook(ctx context.Context, in BookIDInput) error {
	return h.catalog.RemoveBook(ctx, in.ID)
}
