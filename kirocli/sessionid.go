package kirocli

import (
	"errors"
	"strings"
)

// SessionIDPrefix starts every session id kiro-cli writes, so a directory name without it is not a session.
const SessionIDPrefix = "sess_"

// maxSessionIDBytes bounds a whole id, prefix included, at NAME_MAX, so an id is always one valid directory entry name
// in the session store. A name built from an id plus a suffix, such as a sidecar file, can pass NAME_MAX for an id
// near the bound.
const maxSessionIDBytes = 255

var errInvalidSessionID = errors.New("kirocli: not a session id")

// SessionID is a session id that passed [ParseSessionID], the only way to build one, so it is always safe as one path
// element. Its zero value is not a session id, and every function that takes one refuses it.
type SessionID struct{ s string }

// ParseSessionID admits s when it is [SessionIDPrefix] followed by one or more of A-Z, a-z, 0-9, '-' and '_', at most
// 255 bytes in all. The error names no part of s.
func ParseSessionID(s string) (SessionID, error) {
	rest, ok := strings.CutPrefix(s, SessionIDPrefix)
	if !ok || rest == "" || len(s) > maxSessionIDBytes {
		return SessionID{}, errInvalidSessionID
	}
	for i := range len(rest) {
		switch c := rest[i]; {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '-', c == '_':
		default:
			return SessionID{}, errInvalidSessionID
		}
	}
	return SessionID{s: s}, nil
}

// String returns the id as kiro-cli wrote it, "" for the zero value.
func (id SessionID) String() string { return id.s }
