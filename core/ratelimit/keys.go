package ratelimit

import (
	"crypto/sha256"
	"encoding/binary"
	"net/netip"
)

// maxRawNameKey caps the bytes of a raw name that RawNameKey's digest
// covers.
const maxRawNameKey = 256

// IP is the IP dimension's key. Build it with IPKey; the zero value is the
// shared "unknown" key, the one IPKey returns for the zero netip.Addr.
type IP struct{ addr netip.Addr }

// IPKey returns addr's key. A 4in6 address keys as its IPv4 form, IPv4
// keeps all 32 bits, an IPv6 zone is dropped, and IPv6 is masked to
// Config.IPv6Prefix when the Limiter admits it. The zero Addr maps to one
// shared "unknown" key, so every client whose address the caller could not
// resolve shares one window: the caller, which knows it resolved none, is
// the one to report that.
func IPKey(addr netip.Addr) IP {
	return IP{addr: addr.Unmap().WithZone("")}
}

// bucket returns ip's admission key under an IPv6 prefix of bits.
func (ip IP) bucket(bits int) netip.Addr {
	if !ip.addr.Is6() {
		return ip.addr // IPv4 /32, or the zero "unknown" key
	}
	p, _ := ip.addr.Prefix(bits) // New refuses a bits outside [48, 128], Prefix's only error
	return p.Addr()
}

// Account is the account dimension's key. Build it with UserKey, NameKey,
// RawNameKey or IdentityKey; the zero value means no account, an IP-only
// Attempt.
type Account struct {
	// digest is the SHA-256 of a flag byte naming the key's kind and the
	// key bytes, so every key has one size whatever the name's length.
	digest [sha256.Size]byte
	// id is a UserKey's user, whom its known browsers belong to.
	id int64
	// user marks UserKey's keys, the only ones with known browsers.
	user bool
}

// UserKey returns the key of the user whose ID is id, for every attempt on
// a known user. The caller's user IDs must never change or be reused: then
// a rename keeps the user's failures and known browsers, and a new user
// given a freed name inherits neither.
func UserKey(id int64) Account {
	key := binary.BigEndian.AppendUint64([]byte{flagUser}, uint64(id)) //nolint:gosec // G115: the ID's bits, not its value
	return Account{digest: sha256.Sum256(key), id: id, user: true}
}

// NameKey returns the key of canonical, a name the caller has already
// normalized and that no user holds, so that every spelling of one name
// shares one key. A name that fails the caller's normalization keys with
// RawNameKey instead. No browser is known on a NameKey.
func NameKey(canonical string) Account {
	return Account{digest: sha256.Sum256(append([]byte{flagCanonical}, canonical...))}
}

// RawNameKey returns the key of raw, a name that failed the caller's
// normalization, from its first 256 bytes, so a refused name still counts on
// an account of its own. No browser is known on a RawNameKey.
func RawNameKey(raw string) Account {
	raw = raw[:min(len(raw), maxRawNameKey)]
	return Account{digest: sha256.Sum256(append([]byte{flagRaw}, raw...))}
}

// IdentityKey returns the key of an identity an issuer names by subject, for
// an attempt counted on an OIDC identity rather than on a user. The pair is
// length-prefixed, so no two pairs share a key. No browser is known
// on an IdentityKey.
func IdentityKey(issuer, subject string) Account {
	key := binary.AppendUvarint([]byte{flagIdentity}, uint64(len(issuer)))
	key = append(append(key, issuer...), subject...)
	return Account{digest: sha256.Sum256(key)}
}

// The flag byte that opens an Account's digest input: each kind of key has
// its own, so keys of two kinds never share a digest input.
const (
	flagCanonical byte = iota
	flagRaw
	flagIdentity
	flagUser
)

func (a Account) isZero() bool { return a == Account{} }
