package whatsapp_core

import "context"

type referenceKey struct{}

// WithReference gives the messages of a send call the caller's reference. Pass
// the context to any send function. EventTap gets the reference in SendStarted.
// The reference is kept after the send, so it must not point into the memory
// of a request.
func WithReference(ctx context.Context, reference string) context.Context {
	if reference == "" {
		return ctx
	}
	return context.WithValue(ctx, referenceKey{}, reference)
}

// ReferenceFrom returns the reference of a send context, or "".
func ReferenceFrom(ctx context.Context) string {
	reference, _ := ctx.Value(referenceKey{}).(string)
	return reference
}
