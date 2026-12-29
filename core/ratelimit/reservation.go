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
	device    deviceKey // set only when trusted
	trusted   bool
	settled   bool
	ipOmitted bool // the Attempt's OmitIP: r added no IP entry
}

// Succeed is for the step that completes a sign-in: it removes this
// reservation's own entries and forgives the settled failures in the
// succeeding account's bucket (the device bucket for a trusted attempt, else
// the untrusted bucket). Attempts on that bucket still being checked stay
// counted, and it never touches other accounts' failures in the IP window.
func (r *Reservation) Succeed() {
	r.settle(func() {
		r.removeIP()
		switch {
		case r.trusted:
			r.l.device.forgive(r.device, r.id)
		case !r.account.isZero():
			r.l.account.forgive(r.account, r.id)
		}
	})
}

// Fail settles the reservation as the failure it already counts.
func (r *Reservation) Fail() {
	r.settle(func() {
		switch {
		case r.trusted:
			r.l.device.fail(r.device, r.id)
		case !r.account.isZero():
			r.l.account.fail(r.account, r.id)
		}
	})
}

// Cancel removes this reservation's entries without crediting a success, so
// the attempt neither counts nor forgives and earlier failures stay. It is
// for a refusal on the server's side before any secret was checked, and for
// a correct first factor that did not complete a sign-in, such as one still
// waiting on a second factor.
func (r *Reservation) Cancel() {
	r.settle(func() {
		r.removeIP()
		switch {
		case r.trusted:
			r.l.device.remove(r.device, r.id)
		case !r.account.isZero():
			r.l.account.remove(r.account, r.id)
		}
	})
}

func (r *Reservation) removeIP() {
	if !r.ipOmitted {
		r.l.ip.remove(r.ip, r.id)
	}
}

// Trusted reports whether the attempt counts in its device's bucket: it
// named a Device and a UserKey Account.
func (r *Reservation) Trusted() bool { return r.trusted }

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
