package keyenc

import (
	"crypto/sha256"
	"encoding/binary"
	"slices"
)

// AppendField appends field to dst with its length in front, as a uvarint
// ([binary.AppendUvarint]), so that two different lists of fields never give the same
// bytes. The form does not change: it may be stored and compared later. field may lie
// in dst's own spare room.
func AppendField[T ~string | ~[]byte](dst []byte, field T) []byte {
	length := binary.AppendUvarint(make([]byte, 0, binary.MaxVarintLen64), uint64(len(field)))
	start, body := len(dst), len(dst)+len(length)
	dst = slices.Grow(dst, len(length)+len(field))[:body+len(field)]
	copy(dst[body:], field) // before the length, which can overwrite its first bytes
	copy(dst[start:], length)
	return dst
}

// FieldDigest is the SHA-256 of fields in [AppendField]'s form, one after another. It
// cannot be split again: use [Join] for that.
func FieldDigest[T ~string | ~[]byte](fields ...T) [sha256.Size]byte {
	h := sha256.New()
	var length [binary.MaxVarintLen64]byte
	for _, f := range fields {
		_, _ = h.Write(binary.AppendUvarint(length[:0], uint64(len(f))))
		_, _ = h.Write([]byte(f))
	}
	return [sha256.Size]byte(h.Sum(nil))
}
