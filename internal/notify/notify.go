// A send without an urgency is a reply to the user and keeps its sound.
package notify

import "context"

type Urgency int

const (
	Routine Urgency = iota + 1
	Urgent
)

type contextKey struct{}

func With(ctx context.Context, urgency Urgency) context.Context {
	return context.WithValue(ctx, contextKey{}, urgency)
}

func From(ctx context.Context) Urgency {
	urgency, _ := ctx.Value(contextKey{}).(Urgency)
	return urgency
}

// An approval offer stores this, so a later resend stays silent.
func Quiet(ctx context.Context) bool {
	return From(ctx) == Routine
}
