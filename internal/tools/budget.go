package tools

import "context"

type budgetKey struct{}

// Zero refuses every call.
func WithCallBudget(ctx context.Context, calls int) context.Context {
	return context.WithValue(ctx, budgetKey{}, max(calls, 0))
}

func callBudgetFrom(ctx context.Context) int32 {
	if calls, set := ctx.Value(budgetKey{}).(int); set {
		return int32(calls)
	}
	return maximumCallsPerTurn
}
