// Package keyenc puts several values into one key so that no two lists of
// values give the same one: with "a:b" and "c", kind + ":" + name says the
// same as with "a" and "b:c", and Join does not.
//
// Keys are stored and compared by others, so what Join gives for a list never
// changes. The package @cplieger/keyenc gives the same keys in a page's code;
// conformance/keys.json holds both to it.
package keyenc

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"
)

// Max is the most bytes of values Join keeps readable, 8 KiB. Longer ones
// become a digest, so that nobody can make a key without end.
const Max = 8 << 10

const digest = "sha256:"

// ErrSplit is a key Split cannot take apart: a digest, or none of Join's.
var ErrSplit = errors.New("keyenc: the key cannot be taken apart")

var escape = strings.NewReplacer(`\`, `\\`, `:`, `\:`)

// Join gives the key of parts: them with ":" in between, and "\" before each
// ":" and "\" of their own. A part may itself be such a key. More than Max
// bytes, one empty part alone, and what would look like a digest become
// "sha256:" and 64 hex digits.
func Join(parts ...string) string {
	size := 0
	escaped := make([]string, len(parts))
	for i, p := range parts {
		size += len(p)
		if size > Max {
			return hash(parts)
		}
		escaped[i] = escape.Replace(p)
	}
	key := strings.Join(escaped, ":")
	if strings.HasPrefix(key, digest) || key == "" && len(parts) == 1 {
		return hash(parts)
	}
	return key
}

// hash writes the length of each part before it, so that where one ends
// counts.
func hash(parts []string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(p))))
		h.Write([]byte(p))
	}
	return digest + hex.EncodeToString(h.Sum(nil))
}

// Split gives back the parts of a key that Join made, or ErrSplit.
func Split(key string) ([]string, error) {
	if key == "" {
		return nil, nil
	}
	if strings.HasPrefix(key, digest) {
		return nil, ErrSplit
	}
	var parts []string
	var part strings.Builder
	for i := 0; i < len(key); i++ {
		c := key[i]
		switch c {
		case ':':
			parts = append(parts, part.String())
			part.Reset()
			continue
		case '\\':
			i++
			if i == len(key) || key[i] != '\\' && key[i] != ':' {
				return nil, ErrSplit
			}
			c = key[i]
		}
		part.WriteByte(c)
	}
	return append(parts, part.String()), nil
}
