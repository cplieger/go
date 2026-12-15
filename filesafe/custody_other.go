//go:build !linux

package filesafe

// CheckCustody returns ErrCustodyUnsupported: package syscall reads no
// access-control list here, so custody cannot be established. On Linux it
// judges dir and every directory on the way to it.
func (Trust) CheckCustody(string, bool) error { return ErrCustodyUnsupported }

// CheckCustodyEntry returns ErrCustodyUnsupported, as CheckCustody does.
func (Trust) CheckCustodyEntry(string) error { return ErrCustodyUnsupported }
