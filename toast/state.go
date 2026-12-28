package toast

import "github.com/cplieger/go/toast/internal/store"

// State is a toast's state.
type State = store.State

// The states.
const (
	Open      = store.Open
	Dismissed = store.Dismissed
	Seen      = store.Seen
	Closed    = store.Closed
	Expired   = store.Expired
)

// PushState is where the delivery loop stands on a toast.
type PushState = store.PushState

// The push states.
const (
	PushNew     = store.PushNew     // written by a raise or a replace; the loop has not decided
	PushNone    = store.PushNone    // no push: shown on a page, a surface off, or no eligible subscription
	PushHeld    = store.PushHeld    // waiting out the kind's Hold
	PushSent    = store.PushSent    // sent, or on its way
	PushCapped  = store.PushCapped  // held for the browser past the hourly cap, until the end-of-hour fold counts it
	PushOffered = store.PushOffered // waiting for an open page to show it
)

// Cursor is an accounts adapter's place in the security log: the highest Seq
// handled and the accounts epoch it was read under.
type Cursor struct {
	Epoch string
	Seq   uint64
}
