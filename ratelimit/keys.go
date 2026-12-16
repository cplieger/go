package ratelimit

import (
	"crypto/sha256"
	"encoding/binary"
	"net/netip"
)

// maxRawAccountKey caps the bytes of a raw name that RawAccountKey's digest
// covers.
const maxRawAccountKey = 256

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

// Account is the account dimension's key. Build it with AccountKey,
// RawAccountKey or IdentityKey; the zero value means no account, an IP-only
// Attempt.
type Account struct {
	// digest is the SHA-256 of a flag byte naming the key's kind and the
	// key bytes, so every key has one size whatever the name's length, and
	// keys of two kinds never meet.
	digest [sha256.Size]byte
}

// AccountKey returns the key of canonical, a name the caller has already
// normalized, so that every spelling of one account shares one key. A name
// that fails the caller's normalization keys with RawAccountKey instead.
func AccountKey(canonical string) Account {
	return Account{digest: sha256.Sum256(append([]byte{flagCanonical}, canonical...))}
}

// RawAccountKey returns the key of raw, a name that failed the caller's
// normalization, from its first 256 bytes. No raw key equals an AccountKey or
// an IdentityKey, so a refused name still counts on an account of its own.
func RawAccountKey(raw string) Account {
	raw = raw[:min(len(raw), maxRawAccountKey)]
	return Account{digest: sha256.Sum256(append([]byte{flagRaw}, raw...))}
}

// IdentityKey returns the key of an identity an issuer names by subject, for
// an attempt counted on an OIDC identity rather than on a username. The pair
// is length-prefixed, so no two pairs share a key, and no identity's key
// equals an AccountKey or a RawAccountKey.
func IdentityKey(issuer, subject string) Account {
	key := binary.AppendUvarint([]byte{flagIdentity}, uint64(len(issuer)))
	key = append(append(key, issuer...), subject...)
	return Account{digest: sha256.Sum256(key)}
}

// The flag byte that opens an Account's digest input, so no two kinds of
// key collide.
const (
	flagCanonical byte = iota
	flagRaw
	flagIdentity
)

func (a Account) isZero() bool { return a == Account{} }
