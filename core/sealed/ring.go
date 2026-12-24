package sealed

import (
	"crypto/rand"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/core/masked"
)

// ring is the keys a Sealer holds: keys[0] is the current key and, when n
// is 2, keys[1] the previous one. A stored ring is never changed: a write
// builds a new one and stores it, so each call reads one consistent ring.
type ring struct {
	keys [2]ringKey
	n    int
}

// ringKey is one key of a ring, masked so no printer shows it, and its id.
type ringKey struct {
	key masked.Secret
	id  string
}

// keySource is the ring a KeyFile and every Sealer it hands out share, so a
// Sealer sees each install at its next call. lease is the KeyFile's, read
// and set under its mu. Held here, it stays reachable while any Sealer is,
// so the lock file's finalizer cannot close it and drop the lease early.
// bound, where bounded, is the longest ttl Seal takes: a KeyFile's source
// alone has one, set before any Sealer reads it. A source with a parent is
// Derive's: its ring is the parent's current key derived for label, and ring
// is unused.
type keySource struct {
	lease   *filesafe.Lease
	parent  *keySource
	ring    atomic.Pointer[ring]
	derived atomic.Pointer[derivedRing]
	label   Label
	bound   time.Duration
	bounded bool
}

// derivedPublishHook, when set by a test, runs in a derived source's load
// just before it caches a new derived key.
var derivedPublishHook func()

// derivedRing caches a derived source's ring r, built from the parent's
// current key whose id is from. Keying on the id, not the parent's ring,
// keeps no reference to the parent's previous key.
type derivedRing struct {
	r    *ring
	from string
}

func newRingKey(key [keyLen]byte) (ringKey, error) {
	id, err := keyID(key[:])
	if err != nil {
		return ringKey{}, err
	}
	return ringKey{key: masked.NewSecret(string(key[:])), id: id}, nil
}

// randomKey returns a new key from crypto/rand.
func randomKey() [keyLen]byte {
	var key [keyLen]byte
	rand.Read(key[:]) // never returns an error (Go 1.24+); it crashes instead
	return key
}

// bytes returns the key in a new slice, which the caller keeps no longer
// than its call.
func (k ringKey) bytes() []byte { return []byte(k.key.Reveal()) }

// load returns s's ring, or nil when s holds no key.
func (s *keySource) load() *ring {
	switch {
	case s == nil:
		return nil
	case s.parent == nil:
		return s.ring.Load()
	}
	pr := s.parent.load()
	if pr == nil {
		s.derived.Store(nil) // drop the derived key once the parent holds none
		return nil
	}
	cur := pr.keys[0]
	if d := s.derived.Load(); d != nil && d.from == cur.id {
		return d.r
	}
	key, err := derivedKey(cur.bytes(), useDerived, string(s.label))
	if err == nil {
		var rk ringKey
		if rk, err = newRingKey(key); err == nil {
			r := &ring{keys: [2]ringKey{rk}, n: 1}
			if derivedPublishHook != nil {
				derivedPublishHook()
			}
			fresh := &derivedRing{from: cur.id, r: r}
			s.derived.Store(fresh)
			// A Close between the parent read and the Store would leave the
			// key cached: undo only this publish, so a newer one survives.
			if s.parent.load() == nil {
				s.derived.CompareAndSwap(fresh, nil)
				return nil
			}
			return r
		}
	}
	// Unreachable, as in newSealer: hkdf.Key fails only for an over-long
	// output or a short key, and a nil ring would hide it behind ErrNoKey.
	panic(fmt.Errorf("sealed: %w", err))
}

// ids returns the ids of r's keys, both empty for a nil r.
func (r *ring) ids() KeyIDs {
	if r == nil {
		return KeyIDs{}
	}
	ids := KeyIDs{Current: r.keys[0].id}
	if r.n == 2 {
		ids.Previous = r.keys[1].id
	}
	return ids
}

// byID returns the key whose id is id, and whether it is the current key.
func (r *ring) byID(id string) (k ringKey, current, ok bool) {
	for i := range r.n {
		if r.keys[i].id == id {
			return r.keys[i], i == 0, true
		}
	}
	return ringKey{}, false, false
}
