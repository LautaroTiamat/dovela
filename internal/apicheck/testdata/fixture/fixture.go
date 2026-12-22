// Package fixture holds one declaration of every kind apicheck renders.
// TestLineFormat pins how each renders.
package fixture

import "io"

const Limit = 3

// SchemaVersion grows by design: its value is not recorded.
const SchemaVersion = 2

const Name = "fixture"

var Default = &Box[int]{}

type Kind int

const KindA Kind = 1

type Box[T any] struct {
	Value  T
	Items  []string `json:"items"`
	hidden int
}

func (b *Box[T]) Get() T { return b.Value }

type Reader interface {
	io.Reader
	Name() string
}

type Alias = Kind

func Open(name string, opts ...func(*Box[int])) (*Box[int], error) { return nil, nil }

func Map[K comparable, V any](m map[K]V, f func(V) error) {}
