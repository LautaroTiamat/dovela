package gormdovela

import (
	"errors"

	"gorm.io/gorm"
)

// The repository helpers remove the error plumbing of outbound adapters:
// FindPage loads a page, Get loads one row and Applied checks a write. Each
// receives the domain errors to return, so they are named in the adapter and
// Dovela documents them on the endpoints that reach it.
//
//	func (r *BookRepository) Book(ctx context.Context, id int64) (domain.Book, error) {
//		row, err := gormdovela.Get[bookRow](gormdovela.Conn(ctx, r.db).Where("id = ?", id), domain.ErrBookNotFound)
//		return row.toDomain(), err
//	}
//
//	func (r *BookRepository) Delete(ctx context.Context, id int64) error {
//		return gormdovela.Applied(gormdovela.Conn(ctx, r.db).Delete(&bookRow{}, id), domain.ErrBookNotFound, nil)
//	}

// Get loads the row that q selects into a new M. When there is none it
// returns notFound, the domain error of a missing row. Any other failure is
// returned as it is.
func Get[M any](q *gorm.DB, notFound error) (M, error) {
	var m M
	err := q.Take(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) && notFound != nil {
		return m, notFound
	}
	return m, err
}

// Applied checks the result of a Create, Update or Delete. It returns
// duplicate when a unique key was violated, notFound when no row was affected
// (a missing row, or a condition such as a version that no longer matches),
// and the statement's error otherwise. A nil notFound or duplicate skips that
// check. Unique-key violations are recognized on databases opened with Open
// or Setup, which translate the driver's errors.
func Applied(res *gorm.DB, notFound, duplicate error) error {
	switch {
	case res.Error == nil && res.RowsAffected == 0 && notFound != nil && !res.DryRun:
		return notFound
	case errors.Is(res.Error, gorm.ErrDuplicatedKey) && duplicate != nil:
		return duplicate
	}
	return res.Error
}
