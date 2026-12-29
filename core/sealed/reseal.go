package sealed

import "context"

// ResealHook is one holder's part of a key rotation: rotate-key calls
// Pending before the rotation and after Reseal, and Reseal once after the
// rotation. Both functions are required, and both see only values the
// holder sealed with SealAtRest. A hook keeps no answer across calls: a
// holder whose store keeps per-open state opens it inside each call and
// closes it before returning, so a hook built before the rotation still
// counts what the rotation made stale. A hook reads and writes only its
// own holder, and never seals an expiring value again.
type ResealHook struct {
	// Pending counts the holder's stored values that need the previous
	// key, and lists those that open under no key. It writes nothing.
	Pending func(ctx context.Context, in ResealInput) (ResealPending, error)
	// Reseal seals again every value Pending would count as Stale, each
	// under its own purpose, and answers how many it sealed; a second call
	// answers 0. A value that opens under no key stays as it is. A holder
	// that stores a MAC tag tags it again here.
	Reseal func(ctx context.Context, in ResealInput) (int, error)
}

// ResealInput is what a hook seals and opens with. Before the rotation
// Sealer holds the old key alone; after it, the new key seals and both
// open. A holder that keeps values on a derived Sealer judges them with
// Before.Derive and Sealer.Derive of its label, since Derive follows the
// current key only.
type ResealInput struct {
	// Sealer is the live key file's Sealer.
	Sealer *Sealer
	// Before is the Sealer of the copy taken before the rotation, opened
	// read-only, in which the old key is current; before the rotation it
	// equals Sealer.
	Before *Sealer
}

// ResealPending is a hook's count, over SealAtRest values only. A holder on
// the key file's own Sealer judges each value with in.Sealer: current true
// is current, current false is Stale, no open is Unopenable. A holder on a
// derived Sealer judges with both Derive views: a value that opens under
// in.Sealer's is current, one that opens only under in.Before's is Stale,
// and one that opens under neither is Unopenable.
type ResealPending struct {
	// Unopenable names each value no key the file holds opens, by a
	// reference the operator can clear (a settings path, a user ID, a
	// record ID): never a value, a URL or stored bytes.
	Unopenable []string
	// Stale is how many values need the previous key, or its derived key.
	Stale int
}
