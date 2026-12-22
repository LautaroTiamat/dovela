// Package page describes pagination: which page a client asks for, and a page
// of results. It depends only on package fault, so the domain and the use
// cases can use it.
//
// Offset pagination numbers the pages and counts the matches:
//
//	p := page.Request{Number: in.Page, Size: in.Size}.Normalize(20, 100)
//	items, total, err := repo.List(ctx, filter, p)
//	res := page.Result[Book]{Items: items, Total: total, Page: p}
//	res.Pages() // number of pages
//
// Cursor (keyset) pagination continues after the last item seen. Each page
// costs the same however deep it is, so it suits long lists and feeds:
//
//	a := page.After{Cursor: in.After, Size: in.Size}.Normalize(20, 100)
//	w, err := repo.List(ctx, filter, a) // a page.Window[Book]
//	// w.Next is the cursor of the following page, "" on the last one
//
// gormdovela.FindAfter runs it with GORM; EncodeCursor and DecodeCursor build
// it on hand-written SQL.
package page

import "math"

// Request is the page a client asks for. Pages are numbered from 1.
type Request struct {
	Number int // the page, from 1
	Size   int // items per page
}

// Normalize applies the defaults and the limit: a number below 1 becomes 1, a
// size below 1 becomes defaultSize and a size above maxSize becomes maxSize. A
// maximum keeps a client from asking for a whole table.
func (r Request) Normalize(defaultSize, maxSize int) Request {
	if r.Number < 1 {
		r.Number = 1
	}
	if r.Size < 1 {
		r.Size = defaultSize
	}
	if maxSize > 0 && r.Size > maxSize {
		r.Size = maxSize
	}
	if r.Size > 0 && r.Number > math.MaxInt/r.Size {
		// Past any table: keeps Offset from overflowing.
		r.Number = math.MaxInt / r.Size
	}
	return r
}

// Offset is the number of rows before the page. A page too far for an int
// gives math.MaxInt, which is past any table, instead of overflowing.
func (r Request) Offset() int {
	if r.Number < 1 || r.Size < 1 {
		return 0
	}
	if r.Number-1 > math.MaxInt/r.Size {
		return math.MaxInt
	}
	return (r.Number - 1) * r.Size
}

// Result is a page of items and the total number of matches.
type Result[T any] struct {
	Items []T     // the items of the page
	Total int64   // matches in every page
	Page  Request // the page returned
}

// Pages is the number of pages of the size requested.
func (r Result[T]) Pages() int {
	if r.Page.Size < 1 {
		return 0
	}
	return int((r.Total + int64(r.Page.Size) - 1) / int64(r.Page.Size))
}
