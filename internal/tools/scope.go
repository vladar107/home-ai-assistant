package tools

import (
	"context"
	"slices"
)

// Writes are the write tools a read-only run is still offered, each a narrow exception its provider
// bounds itself. Bind narrows the calls further, such as to the one mail thread the run may read.
type Scope struct {
	Tools  []string
	Writes []string
	Bind   func(context.Context) context.Context
}

type scopeKey struct{}

func WithScope(ctx context.Context, scope Scope) context.Context {
	return context.WithValue(ctx, scopeKey{}, &scope)
}

func scopeFrom(ctx context.Context) *Scope {
	scope, _ := ctx.Value(scopeKey{}).(*Scope)
	return scope
}

func (s *Scope) offers(name string) bool {
	return s == nil || slices.Contains(s.Tools, name)
}

func (s *Scope) writes(name string) bool {
	return s != nil && slices.Contains(s.Writes, name) && slices.Contains(s.Tools, name)
}

func (s *Scope) bind(ctx context.Context) context.Context {
	if s == nil || s.Bind == nil {
		return ctx
	}
	return s.Bind(ctx)
}
