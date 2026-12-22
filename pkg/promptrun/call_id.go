// The ID of the call a whole run's caller answers, which its handlers find in their context: a run
// taken over makes its calls again with the same IDs, so a handler can tell a call it answered.
package promptrun

import "context"

type callIDKey struct{}

// WithCallID is ctx for answering the call id.
func WithCallID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, callIDKey{}, id)
}

// CallID is the ID of the call a handler answers in ctx, empty outside one.
func CallID(ctx context.Context) string {
	id, _ := ctx.Value(callIDKey{}).(string)
	return id
}
