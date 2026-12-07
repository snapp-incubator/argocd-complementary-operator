// Package nameset provides a generic set of comparable values.
package nameset

import "iter"

// Nameset is a set of comparable values. Create one with New; the zero value is not usable.
type Nameset[T comparable] struct {
	data map[T]bool
}

// Add puts i into the set. Adding a value that is already present has no effect.
func (nm Nameset[T]) Add(i T) {
	nm.data[i] = true
}

// Remove deletes i from the set. Removing a missing value has no effect.
func (nm Nameset[T]) Remove(i T) {
	delete(nm.data, i)
}

// Len returns the number of values in the set.
func (nm Nameset[T]) Len() int {
	return len(nm.data)
}

// Contains reports whether i is in the set.
func (nm Nameset[T]) Contains(i T) bool {
	_, ok := nm.data[i]

	return ok
}

// Filter returns an iterator over the values for which filter returns true, in no fixed order.
func (nm Nameset[T]) Filter(filter func(T) bool) iter.Seq[T] {
	return func(yield func(i T) bool) {
		for i := range nm.data {
			if filter(i) && !yield(i) {
				return
			}
		}
	}
}

// All returns an iterator over every value in the set, in no fixed order.
func (nm Nameset[T]) All() iter.Seq[T] {
	return func(yield func(i T) bool) {
		for i := range nm.data {
			if !yield(i) {
				return
			}
		}
	}
}

// New returns an empty set.
func New[T comparable]() Nameset[T] {
	return Nameset[T]{
		data: make(map[T]bool),
	}
}
