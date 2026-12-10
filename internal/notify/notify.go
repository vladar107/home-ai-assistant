// Package notify carries how a message nobody asked for should reach its owner: routine ones
// arrive without sound, time-critical ones with it. A send made under a context without an urgency
// is a reply to the user and keeps its sound.
package notify

import "context"

// Urgency is how a message nobody asked for notifies its owner.
type Urgency int

const (
	// Routine messages, such as reports and digests, arrive without sound.
	Routine Urgency = iota + 1
	// Urgent messages are time-critical, such as a reminder at its time, and make a sound.
	Urgent
)

type contextKey struct{}

// With returns a context whose sends have the urgency.
func With(ctx context.Context, urgency Urgency) context.Context {
	return context.WithValue(ctx, contextKey{}, urgency)
}

// From returns the urgency of the context, zero when it has none.
func From(ctx context.Context) Urgency {
	urgency, _ := ctx.Value(contextKey{}).(Urgency)
	return urgency
}

// Quiet reports whether sends under the context go without sound. The Telegram client reads it,
// and an approval offer stores it so a later resend stays silent.
func Quiet(ctx context.Context) bool {
	return From(ctx) == Routine
}
