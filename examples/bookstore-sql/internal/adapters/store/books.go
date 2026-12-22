// Package store persists the bookstore with database/sql and hand-written
// SQL. Every statement runs through sqldovela.Conn, so it joins the request's
// unit of work and the docs UI's rolled-back simulations.
package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/examples/bookstoresql/internal/domain"
	"github.com/LautaroTiamat/dovela/examples/bookstoresql/internal/ports"
	"github.com/LautaroTiamat/dovela/page"
)

// schema creates the tables (SQLite).
const schema = `
CREATE TABLE IF NOT EXISTS books (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	title       TEXT    NOT NULL,
	author      TEXT    NOT NULL,
	isbn        TEXT    NOT NULL UNIQUE,
	price_cents INTEGER NOT NULL,
	stock       INTEGER NOT NULL DEFAULT 0,
	created_at  DATETIME NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_books_author ON books (author);
CREATE TABLE IF NOT EXISTS sales (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	book_id  INTEGER NOT NULL REFERENCES books (id),
	quantity INTEGER NOT NULL,
	sold_at  DATETIME NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sales_book_id ON sales (book_id);`

// Migrate creates the tables if they do not exist.
func Migrate(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, schema)
	return err
}

const (
	insertBook = `INSERT INTO books (title, author, isbn, price_cents, stock, created_at) VALUES (?, ?, ?, ?, ?, ?)`
	selectBook = `SELECT id, title, author, isbn, price_cents, stock, created_at FROM books WHERE id = ?`
	isbnExists = `SELECT EXISTS (SELECT 1 FROM books WHERE isbn = ?)`
	// Cursor pagination: the first page, and the page after the id of the
	// last book seen. Both read one row more than the page holds, to know
	// whether another page follows.
	firstBooks = `SELECT id, title, author, isbn, price_cents, stock, created_at FROM books WHERE (? = '' OR author = ?) ORDER BY id LIMIT ?`
	nextBooks  = `SELECT id, title, author, isbn, price_cents, stock, created_at FROM books WHERE (? = '' OR author = ?) AND id > ? ORDER BY id LIMIT ?`
	// booksOrder names the sort of the cursor: a cursor made for another sort is refused.
	booksOrder  = "id"
	updateStock = `UPDATE books SET stock = ? WHERE id = ?`
	insertSale  = `INSERT INTO sales (book_id, quantity, sold_at) VALUES (?, ?, ?)`
	countSales  = `SELECT count(*) FROM sales WHERE book_id = ?`
	deleteBook  = `DELETE FROM books WHERE id = ?`
)

// BookStore implements ports.BookRepository with database/sql.
type BookStore struct {
	db *sql.DB
}

// NewBookStore returns a book repository backed by db.
func NewBookStore(db *sql.DB) *BookStore { return &BookStore{db: db} }

// scanner is a *sql.Row or *sql.Rows.
type scanner interface{ Scan(dest ...any) error }

func scanBook(s scanner) (*domain.Book, error) {
	var b domain.Book
	if err := s.Scan(&b.ID, &b.Title, &b.Author, &b.ISBN, &b.PriceCents, &b.Stock, &b.CreatedAt); err != nil {
		return nil, err
	}
	return &b, nil
}

// Save inserts a new book and sets its ID.
func (s *BookStore) Save(ctx context.Context, b *domain.Book) error {
	now := time.Now().UTC()
	res, err := sqldovela.Conn(ctx, s.db).ExecContext(ctx, insertBook, b.Title, b.Author, b.ISBN, b.PriceCents, b.Stock, now)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	b.ID, b.CreatedAt = id, now
	return nil
}

// FindByID loads a book or fails with ErrBookNotFound.
func (s *BookStore) FindByID(ctx context.Context, id int64) (*domain.Book, error) {
	b, err := scanBook(sqldovela.Conn(ctx, s.db).QueryRowContext(ctx, selectBook, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrBookNotFound
	}
	return b, err
}

// ISBNExists reports whether a book already uses the ISBN.
func (s *BookStore) ISBNExists(ctx context.Context, isbn string) (bool, error) {
	var exists bool
	err := sqldovela.Conn(ctx, s.db).QueryRowContext(ctx, isbnExists, isbn).Scan(&exists)
	return exists, err
}

// List returns a page of books and the cursor of the next page. It costs the
// same on every page: the index of id finds where the page starts, instead of
// reading and skipping the books before it, and nothing is counted.
func (s *BookStore) List(ctx context.Context, f ports.BookFilter) ([]domain.Book, string, error) {
	q := sqldovela.Conn(ctx, s.db)
	var rows *sql.Rows
	var err error
	if f.After.Cursor == "" {
		rows, err = q.QueryContext(ctx, firstBooks, f.Author, f.Author, f.After.Size+1)
	} else {
		var lastID int64
		if err := page.DecodeCursor(f.After.Cursor, booksOrder, &lastID); err != nil {
			return nil, "", err // page.ErrInvalidCursor: 400 invalid_cursor
		}
		rows, err = q.QueryContext(ctx, nextBooks, f.Author, f.Author, lastID, f.After.Size+1)
	}
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []domain.Book{}
	for rows.Next() {
		b, err := scanBook(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, *b)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	var next string
	if len(out) > f.After.Size {
		out = out[:f.After.Size]
		next, err = page.EncodeCursor(booksOrder, out[len(out)-1].ID)
	}
	return out, next, err
}

// UpdateStock persists the stock of a book.
func (s *BookStore) UpdateStock(ctx context.Context, b *domain.Book) error {
	_, err := sqldovela.Conn(ctx, s.db).ExecContext(ctx, updateStock, b.Stock, b.ID)
	return err
}

// RecordSale stores a sale of quantity copies.
func (s *BookStore) RecordSale(ctx context.Context, bookID int64, quantity int) error {
	_, err := sqldovela.Conn(ctx, s.db).ExecContext(ctx, insertSale, bookID, quantity, time.Now().UTC())
	return err
}

// CountSales returns how many sales a book has.
func (s *BookStore) CountSales(ctx context.Context, bookID int64) (int64, error) {
	var n int64
	err := sqldovela.Conn(ctx, s.db).QueryRowContext(ctx, countSales, bookID).Scan(&n)
	return n, err
}

// Delete removes a book.
func (s *BookStore) Delete(ctx context.Context, id int64) error {
	_, err := sqldovela.Conn(ctx, s.db).ExecContext(ctx, deleteBook, id)
	return err
}

// UnitOfWork implements ports.UnitOfWork with database transactions.
type UnitOfWork struct {
	db *sql.DB
}

// NewUnitOfWork returns a unit of work backed by db.
func NewUnitOfWork(db *sql.DB) *UnitOfWork { return &UnitOfWork{db: db} }

// WithinTx runs fn in a transaction.
func (u *UnitOfWork) WithinTx(ctx context.Context, fn func(ctx context.Context) error) error {
	return sqldovela.WithinTx(ctx, u.db, fn)
}
