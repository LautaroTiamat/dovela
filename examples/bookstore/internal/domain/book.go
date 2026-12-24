// Package domain holds the bookstore's entities and business rules. It does
// not know about HTTP, SQL or Dovela's runtime: only about books.
package domain

import (
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
)

// Errors of the bookstore domain. Their codes are part of the API contract.
var (
	// ErrBookNotFound is returned when no book has the requested ID.
	ErrBookNotFound = fault.NotFound("book_not_found", "The book does not exist.")
	// ErrDuplicateISBN is returned when another book already has the ISBN.
	ErrDuplicateISBN = fault.Conflict("duplicate_isbn", "A book with this ISBN already exists.")
	// ErrOutOfStock is returned when a sale asks for more copies than available.
	ErrOutOfStock = fault.Conflict("out_of_stock", "There are not enough copies in stock.")
	// ErrInvalidPrice is returned when a price is not positive.
	ErrInvalidPrice = fault.Unprocessable("invalid_price", "The price must be greater than zero.")
	// ErrBookHasSales is returned when deleting a book that was already sold.
	ErrBookHasSales = fault.Conflict("book_has_sales", "A book with recorded sales cannot be deleted.")
	// ErrInvalidBookList is returned when a list of books to import cannot be
	// read, or one of its books breaks a rule.
	ErrInvalidBookList = fault.Invalid("invalid_book_list", "The file is not a valid list of books.")
)

// Book is a title of the catalog with its stock.
type Book struct {
	ID         int64
	Title      string
	Author     string
	ISBN       string
	PriceCents int64
	Stock      int
	CreatedAt  time.Time
}

// StockChange tells that the stock of a book changed.
type StockChange struct {
	BookID int64
	Stock  int
}

// NewBook creates a book after checking the business rules.
func NewBook(title, author, isbn string, priceCents int64, stock int) (*Book, error) {
	if priceCents <= 0 {
		return nil, ErrInvalidPrice
	}
	return &Book{
		Title:      strings.TrimSpace(title),
		Author:     strings.TrimSpace(author),
		ISBN:       isbn,
		PriceCents: priceCents,
		Stock:      stock,
	}, nil
}

// Sell takes quantity copies out of stock.
func (b *Book) Sell(quantity int) error {
	if quantity > b.Stock {
		return ErrOutOfStock
	}
	b.Stock -= quantity
	return nil
}
