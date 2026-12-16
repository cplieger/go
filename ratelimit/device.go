package ratelimit

// Device is a device the caller verified as one that signed in to the
// attempt's user, such as the one a device cookie names. It counts only
// with a UserKey. The zero Device is none.
type Device [16]byte

// deviceKey is the device dimension's key: one device of one user.
type deviceKey struct {
	acct Account
	id   Device
}
