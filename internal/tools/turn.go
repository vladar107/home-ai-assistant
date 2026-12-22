package tools

import "context"

type turnKey struct{}

func WithTurn(ctx context.Context, turn string) context.Context {
	return context.WithValue(ctx, turnKey{}, turn)
}

func TurnFrom(ctx context.Context) string {
	turn, _ := ctx.Value(turnKey{}).(string)
	return turn
}
