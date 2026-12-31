package ratelimit

import (
	"net/netip"
)

// Reservation is an admitted Attempt. Only the first of Succeed, Fail and
// Cancel acts; every later call does nothing. Use it through the pointer
// Attempt returns: a copy settles apart from the original.
type Reservation struct {
	l         *Limiter
	ip        netip.Addr
	id        uint64
	account   Account
	binding   Binding
	masked    bool // the account's window was full: r keeps no account and counts on the IP alone
	settled   bool
	ipOmitted bool // the Attempt's OmitIP: r added no IP entry
}

// Succeed is for the step that completes a sign-in: it removes this
// reservation's own entries and forgives the settled failures in the
// account's window, unless it is a known browser's. Attempts on that window
// still being checked stay counted, and it never touches other accounts'
// failures in the IP window. A masked reservation proved nothing, so it settles
// as Fail.
func (r *Reservation) Succeed() {
	if r.masked {
		r.Fail()
		return
	}
	r.settle(func() {
		r.removeIP()
		if r.inAccount() {
			r.l.account.forgive(r.account, r.id)
		}
	})
}

// Fail settles the reservation as the failure it already counts.
func (r *Reservation) Fail() {
	r.settle(func() {
		if r.inAccount() {
			r.l.account.fail(r.account, r.id)
		}
	})
}

// Cancel removes this reservation's entries without crediting a success, so
// the attempt neither counts nor forgives and earlier failures stay. It is
// for a refusal on the server's side before any secret was checked, and for
// a correct first factor that did not complete a sign-in, such as one still
// waiting on a second factor. A masked one takes Fail there, since a place that
// is given back tells that the factor was right.
func (r *Reservation) Cancel() {
	r.settle(func() {
		r.removeIP()
		if r.inAccount() {
			r.l.account.remove(r.account, r.id)
		}
	})
}

func (r *Reservation) removeIP() {
	if !r.ipOmitted {
		r.l.ip.remove(r.ip, r.id)
	}
}

// Known reports whether the attempt counts as its Browser's, and so not in the
// account's window.
func (r *Reservation) Known() bool { return r.binding.Known() }

// Binding is what r fixed for the later steps of its sign-in, to pass in their
// Attempt.
func (r *Reservation) Binding() Binding { return r.binding }

// Masked reports whether a MaskAccountLimit attempt found its account's window
// full and was admitted on the IP alone. Nobody signs in on one.
func (r *Reservation) Masked() bool { return r.masked }

func (r *Reservation) inAccount() bool { return !r.Known() && !r.account.isZero() }

// settle runs f under the limiter's lock unless r is already settled.
func (r *Reservation) settle(f func()) {
	r.l.mu.Lock()
	defer r.l.mu.Unlock()
	if r.settled {
		return
	}
	r.settled = true
	f()
}
