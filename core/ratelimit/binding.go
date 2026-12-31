package ratelimit

// Binding is what an admitted Attempt fixed for the later steps of its sign-in: whether it
// counts as one of a known browser, and of which. The zero Binding is for a first step.
type Binding struct {
	browser string
	userID  int64
	state   bindState
}

type bindState uint8

const (
	unbound bindState = iota
	boundNew
	boundKnown
)

// Known reports whether b is of a known browser.
func (b Binding) Known() bool { return b.state == boundKnown }

// Browser is the known browser's ID, "" for a new one's. It is what the first step
// found: a later step looks its browser up again.
func (b Binding) Browser() string { return b.browser }

// admits reports whether an attempt on acct may count as the known browser id's: always for
// a first step, never after a new browser's, and else only with b's own user and browser.
func (b Binding) admits(acct Account, id string) bool {
	switch b.state {
	case unbound:
		return true
	case boundKnown:
		return acct.id == b.userID && id == b.browser
	default:
		return false
	}
}
