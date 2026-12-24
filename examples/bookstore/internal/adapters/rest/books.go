// Package rest exposes the bookstore over HTTP. Dovela generates the routing,
// input binding, validation and documentation from these handlers.
package rest

import (
	"bytes"
	"context"
	"encoding/csv"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/examples/bookstore/internal/domain"
	"github.com/LautaroTiamat/dovela/examples/bookstore/internal/ports"
	"github.com/LautaroTiamat/dovela/live"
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

// ListBooksInput filters and paginates the catalog.
type ListBooksInput struct {
	// Page number, starting at 1.
	Page int `query:"page" default:"1" validate:"min=1"`
	// Size is the number of books per page.
	Size int `query:"size" default:"20" validate:"min=1,max=100"`
	// Author keeps only the books of this author.
	Author string `query:"author" validate:"max=120"`
}

// BookPage is a page of books.
type BookPage struct {
	// Items are the books of the page.
	Items []Book `json:"items"`
	// Total is the number of books that match the filter.
	Total int64 `json:"total" example:"120"`
	// Page is the page number.
	Page int `json:"page" example:"1"`
	// Size is the page size.
	Size int `json:"size" example:"20"`
}

// ListBooks returns a page of the catalog.
//
//dovela:route GET /api/v1/books
//dovela:security none
func (h *BookHandler) ListBooks(ctx context.Context, in ListBooksInput) (BookPage, error) {
	// Normalize keeps the page within bounds: a huge page number cannot overflow the offset.
	p := page.Request{Number: in.Page, Size: in.Size}.Normalize(20, 100)
	books, total, err := h.catalog.Books(ctx, ports.BookFilter{Author: in.Author, Page: p})
	if err != nil {
		return BookPage{}, err
	}
	out := BookPage{Items: make([]Book, 0, len(books)), Total: total, Page: p.Number, Size: p.Size}
	for i := range books {
		out.Items = append(out.Items, toBook(&books[i]))
	}
	return out, nil
}

// ExportBooksInput filters the books of an export.
type ExportBooksInput struct {
	// Author keeps only the books of this author.
	Author string `query:"author" validate:"max=120"`
}

// maxExportRows caps the books of an export: the file is built in memory.
const maxExportRows = 10000

// ExportBooks returns the catalog as a CSV file.
//
// The file, books.csv, holds at most 10,000 books in the order of the
// catalog. It is UTF-8 with a byte order mark, so that spreadsheets read its
// accents.
//
//dovela:route GET /api/v1/books/export
//dovela:file text/csv
func (h *BookHandler) ExportBooks(ctx context.Context, in ExportBooksInput) (dovela.File, error) {
	var buf bytes.Buffer
	buf.WriteString("\ufeff")
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"id", "title", "author", "isbn", "price_cents", "stock"})
	for n, rows := 1, 0; rows < maxExportRows; n++ {
		books, total, err := h.catalog.Books(ctx, ports.BookFilter{Author: in.Author, Page: page.Request{Number: n, Size: 100}})
		if err != nil {
			return dovela.File{}, err
		}
		for _, b := range books {
			_ = w.Write([]string{strconv.FormatInt(b.ID, 10), cell(b.Title), cell(b.Author), b.ISBN,
				strconv.FormatInt(b.PriceCents, 10), strconv.Itoa(b.Stock)})
		}
		rows += len(books)
		if len(books) == 0 || int64(rows) >= total {
			break
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return dovela.File{}, err
	}
	return dovela.File{Name: "books.csv", ContentType: "text/csv; charset=utf-8", Data: buf.Bytes()}, nil
}

// cell keeps a spreadsheet from reading text as a formula: a value that
// starts with =, +, -, @, a tab or a carriage return gets a leading quote.
func cell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// ImportBooksInput is the input of ImportBooks.
type ImportBooksInput struct {
	// File is the CSV file of the books.
	File dovela.Upload `body:""`
}

// ImportResult tells how an import went.
type ImportResult struct {
	// Imported is the number of books added.
	Imported int `json:"imported" example:"25"`
}

// maxImportRows caps the books of an import: the file is read in memory.
const maxImportRows = 1000

// importColumns are the columns of an import, as ExportBooks writes them
// without the id.
var importColumns = []string{"title", "author", "isbn", "price_cents", "stock"}

// ImportBooks adds the books of a CSV file to the catalog.
//
// The first line names the columns: title, author, isbn, price_cents and
// stock, in this order. A first column id, as in the export, is ignored.
// Each other line is a book, with the rules of CreateBook. Either every book
// is added or none is. A file holds at most 1,000 books.
//
//dovela:route POST /api/v1/books/import
//dovela:accepts text/csv
func (h *BookHandler) ImportBooks(ctx context.Context, in ImportBooksInput) (ImportResult, error) {
	cmds, err := readBooks(in.File.Data)
	if err != nil {
		return ImportResult{}, err
	}
	n, err := h.catalog.ImportBooks(ctx, cmds)
	if err != nil {
		return ImportResult{}, err
	}
	return ImportResult{Imported: n}, nil
}

// readBooks reads the books of a CSV file, and checks each one as the body
// of CreateBook is checked.
func readBooks(data []byte) ([]ports.CreateBook, error) {
	r := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(data, []byte("\ufeff"))))
	r.ReuseRecord = true
	head, err := r.Read()
	if err != nil {
		return nil, domain.ErrInvalidBookList.WithDetail("the file has no header line")
	}
	skip := 0
	if len(head) > 0 && head[0] == "id" {
		skip = 1
	}
	if len(head) != skip+len(importColumns) || !slices.Equal(head[skip:], importColumns) {
		return nil, domain.ErrInvalidBookList.WithDetail("the header must be " + strings.Join(importColumns, ","))
	}
	var cmds []ports.CreateBook
	for line := 2; ; line++ {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, domain.ErrInvalidBookList.WithDetail("line " + strconv.Itoa(line) + " is not valid CSV")
		}
		if len(cmds) == maxImportRows {
			return nil, domain.ErrInvalidBookList.WithDetail("the file has more than " + strconv.Itoa(maxImportRows) + " books")
		}
		cmd, why := bookOf(rec[skip:])
		if why != "" {
			return nil, domain.ErrInvalidBookList.WithDetail("line " + strconv.Itoa(line) + ": " + why)
		}
		cmds = append(cmds, cmd)
	}
	if len(cmds) == 0 {
		return nil, domain.ErrInvalidBookList.WithDetail("the file has no books")
	}
	return cmds, nil
}

// isbnRe is the rule of NewBookRequest.ISBN.
var isbnRe = regexp.MustCompile(`^[0-9]{13}$`)

// bookOf reads the columns of one book, or says what is wrong with them.
func bookOf(rec []string) (ports.CreateBook, string) {
	title, author, isbn := strings.TrimSpace(rec[0]), strings.TrimSpace(rec[1]), strings.TrimSpace(rec[2])
	switch {
	case title == "" || utf8.RuneCountInString(title) > 200:
		return ports.CreateBook{}, "the title must have 1 to 200 characters"
	case author == "" || utf8.RuneCountInString(author) > 120:
		return ports.CreateBook{}, "the author must have 1 to 120 characters"
	case !isbnRe.MatchString(isbn):
		return ports.CreateBook{}, "the ISBN must be 13 digits"
	}
	price, err := strconv.ParseInt(strings.TrimSpace(rec[3]), 10, 64)
	if err != nil || price < 1 || price > 10000000 {
		return ports.CreateBook{}, "price_cents must be a whole number from 1 to 10000000"
	}
	stock, err := strconv.Atoi(strings.TrimSpace(rec[4]))
	if err != nil || stock < 0 || stock > 100000 {
		return ports.CreateBook{}, "stock must be a whole number from 0 to 100000"
	}
	return ports.CreateBook{Title: title, Author: author, ISBN: isbn, PriceCents: price, Stock: stock}, ""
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

// StockChange is the new stock of a book.
type StockChange struct {
	// BookID is the book.
	BookID int64 `json:"book_id" example:"42"`
	// Stock is the number of copies left.
	Stock int `json:"stock" example:"10"`
}

// WatchStockInput is the input of WatchStock.
type WatchStockInput struct {
	// LastEventID is the last event received. Browsers send it when they
	// connect again.
	LastEventID string `header:"Last-Event-ID" validate:"max=100"`
}

// WatchStock sends the stock of the books as it changes.
//
// Each event is called "stock". An event "dovela.reset" means that some were
// missed: load the catalog again.
//
//dovela:route GET /api/v1/books/stock/events
//dovela:security none
func (h *BookHandler) WatchStock(ctx context.Context, in WatchStockInput) (live.Events[StockChange], error) {
	return live.Map(h.catalog.WatchStock(ctx, in.LastEventID), toStockChange), nil
}

func toStockChange(c domain.StockChange) StockChange {
	return StockChange{BookID: c.BookID, Stock: c.Stock}
}

// TillInput is the input of Till.
type TillInput struct {
	// After is the ID of the last event received, when connecting again.
	After string `query:"after" validate:"max=100"`
}

// Sale is a message of a till.
type Sale struct {
	// BookID is the book sold.
	BookID int64 `json:"book_id" validate:"min=1" example:"42"`
	// Quantity is the number of copies sold.
	Quantity int `json:"quantity" validate:"required,min=1,max=100" example:"2"`
}

// Till sells books from a till that stays connected.
//
// Each message is a sale. Meanwhile the till receives the same events as
// WatchStock, about the sales of everyone.
//
//dovela:route GET /api/v1/books/till
func (h *BookHandler) Till(ctx context.Context, in TillInput) (live.Socket[Sale, StockChange], error) {
	return live.Socket[Sale, StockChange]{
		Events: live.Map(h.catalog.WatchStock(ctx, in.After), toStockChange),
		Receive: func(ctx context.Context, s Sale) error {
			_, err := h.catalog.SellBook(ctx, s.BookID, s.Quantity)
			return err
		},
	}, nil
}

// DeleteBook removes a book that was never sold.
//
//dovela:route DELETE /api/v1/books/{id}
func (h *BookHandler) DeleteBook(ctx context.Context, in BookIDInput) error {
	return h.catalog.RemoveBook(ctx, in.ID)
}
