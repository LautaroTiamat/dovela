// Package store persists the bookstore with GORM.
package store

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/examples/bookstore/internal/domain"
	"github.com/LautaroTiamat/dovela/examples/bookstore/internal/ports"
)

// BookRecord is a row of the books table.
type BookRecord struct {
	// ID is the primary key.
	ID int64 `gorm:"primaryKey;autoIncrement"`
	// Title of the book.
	Title string `gorm:"size:200;not null"`
	// Author of the book.
	Author string `gorm:"size:120;not null;index"`
	// ISBN is unique across the catalog.
	ISBN string `gorm:"size:13;not null;uniqueIndex"`
	// PriceCents is the price in cents.
	PriceCents int64 `gorm:"not null"`
	// Stock is the number of copies available.
	Stock int `gorm:"not null;default:0"`
	// CreatedAt is set on insert.
	CreatedAt time.Time
	// Sales of the book.
	Sales []SaleRecord `gorm:"foreignKey:BookID"`
}

// TableName names the table.
func (BookRecord) TableName() string { return "books" }

// SaleRecord is a row of the sales table.
type SaleRecord struct {
	// ID is the primary key.
	ID int64 `gorm:"primaryKey;autoIncrement"`
	// BookID is the book sold.
	BookID int64 `gorm:"not null;index"`
	// Quantity is the number of copies sold.
	Quantity int `gorm:"not null"`
	// SoldAt is when the sale happened.
	SoldAt time.Time `gorm:"not null"`
}

// TableName names the table.
func (SaleRecord) TableName() string { return "sales" }

// Models lists the persistence models, for migrations.
func Models() []any { return []any{&BookRecord{}, &SaleRecord{}} }

// BookStore implements ports.BookRepository with GORM.
type BookStore struct {
	db *gorm.DB
}

// NewBookStore returns a book repository backed by db.
func NewBookStore(db *gorm.DB) *BookStore { return &BookStore{db: db} }

func toDomain(r *BookRecord) *domain.Book {
	return &domain.Book{ID: r.ID, Title: r.Title, Author: r.Author, ISBN: r.ISBN, PriceCents: r.PriceCents, Stock: r.Stock, CreatedAt: r.CreatedAt}
}

// Save inserts a new book and sets its ID.
func (s *BookStore) Save(ctx context.Context, b *domain.Book) error {
	rec := BookRecord{Title: b.Title, Author: b.Author, ISBN: b.ISBN, PriceCents: b.PriceCents, Stock: b.Stock}
	if err := gormdovela.Conn(ctx, s.db).Create(&rec).Error; err != nil {
		return err
	}
	b.ID, b.CreatedAt = rec.ID, rec.CreatedAt
	return nil
}

// FindByID loads a book or fails with ErrBookNotFound.
func (s *BookStore) FindByID(ctx context.Context, id int64) (*domain.Book, error) {
	var rec BookRecord
	err := gormdovela.Conn(ctx, s.db).First(&rec, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, domain.ErrBookNotFound
	}
	if err != nil {
		return nil, err
	}
	return toDomain(&rec), nil
}

// ISBNExists reports whether a book already uses the ISBN.
func (s *BookStore) ISBNExists(ctx context.Context, isbn string) (bool, error) {
	var n int64
	err := gormdovela.Conn(ctx, s.db).Model(&BookRecord{}).Where("isbn = ?", isbn).Count(&n).Error
	return n > 0, err
}

// List returns a page of books and the total that match the filter.
func (s *BookStore) List(ctx context.Context, f ports.BookFilter) ([]domain.Book, int64, error) {
	q := gormdovela.Conn(ctx, s.db).Model(&BookRecord{})
	if f.Author != "" {
		q = q.Where("author = ?", f.Author)
	}
	// FindPage counts the matches, then loads the page in a stable order.
	var recs []BookRecord
	total, err := gormdovela.FindPage(q, f.Page, &recs, func(q *gorm.DB) *gorm.DB { return q.Order("id") })
	if err != nil {
		return nil, 0, err
	}
	out := make([]domain.Book, 0, len(recs))
	for i := range recs {
		out = append(out, *toDomain(&recs[i]))
	}
	return out, total, nil
}

// UpdateStock persists the stock of a book.
func (s *BookStore) UpdateStock(ctx context.Context, b *domain.Book) error {
	return gormdovela.Conn(ctx, s.db).Model(&BookRecord{}).Where("id = ?", b.ID).Update("stock", b.Stock).Error
}

// RecordSale stores a sale of quantity copies.
func (s *BookStore) RecordSale(ctx context.Context, bookID int64, quantity int) error {
	return gormdovela.Conn(ctx, s.db).Create(&SaleRecord{BookID: bookID, Quantity: quantity, SoldAt: time.Now().UTC()}).Error
}

// CountSales returns how many sales a book has.
func (s *BookStore) CountSales(ctx context.Context, bookID int64) (int64, error) {
	var n int64
	err := gormdovela.Conn(ctx, s.db).Model(&SaleRecord{}).Where("book_id = ?", bookID).Count(&n).Error
	return n, err
}

// Delete removes a book.
func (s *BookStore) Delete(ctx context.Context, id int64) error {
	return gormdovela.Conn(ctx, s.db).Delete(&BookRecord{}, id).Error
}

// UnitOfWork implements ports.UnitOfWork with database transactions.
type UnitOfWork struct {
	db *gorm.DB
}

// NewUnitOfWork returns a unit of work backed by db.
func NewUnitOfWork(db *gorm.DB) *UnitOfWork { return &UnitOfWork{db: db} }

// WithinTx runs fn in a transaction.
func (u *UnitOfWork) WithinTx(ctx context.Context, fn func(ctx context.Context) error) error {
	return gormdovela.WithinTx(ctx, u.db, fn)
}
