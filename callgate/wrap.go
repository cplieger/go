package callgate

import (
	"context"
	"net/http"
)

// Reservation is write-cap units taken by Reserve.
type Reservation struct {
	g *Gate
}

// Wrap returns the per-attempt round tripper over next.
func (g *Gate) Wrap(next http.RoundTripper) http.RoundTripper {
	return next
}

// Reserve checks the write cap for n writes and takes them in one step.
func (g *Gate) Reserve(ctx context.Context, n int) (*Reservation, error) {
	return nil, errNotBuilt
}

// Release drops the units r still holds.
func (r *Reservation) Release() {}

// WithPriority marks a Background call to be served in Person order.
func WithPriority(ctx context.Context) context.Context {
	return ctx
}

// WithReservation carries r for the call's writes to turn over.
func WithReservation(ctx context.Context, r *Reservation) context.Context {
	return ctx
}
