// Package grown holds the interfaces of TestCompare: one that applications
// can implement, one sealed by an unexported method, a generic one and a
// constraint, next to a type whose methods look like interface methods.
package grown

import "io"

type Store interface {
	Get(string) (string, error)
	Put(string, string) error
}

type Sealed interface {
	Name() string
	sealed()
}

type List[T any] interface {
	Len() int
	At(int) T
}

type Number interface {
	~int | ~int64
}

type Source interface {
	io.Reader
	Close() error
}

type Kind int

func (Kind) String() string { return "" }
