// Package jsprovision stands in for the term's helpers: a function and a
// method, each running what it is handed under a term.
package jsprovision

import "context"

func Read[T any](ctx context.Context, one func(context.Context) (T, error), again func(int)) (T, error) {
	return one(ctx)
}

type Timing struct{}

func (t Timing) Ask(ctx context.Context, one func(context.Context) error, again func(int)) error {
	return one(ctx)
}
