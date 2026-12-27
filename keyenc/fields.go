package keyenc

import (
	"crypto/sha256"
	"encoding/binary"
)

// AppendField appends field to dst with its length in front, as a uvarint
// ([binary.AppendUvarint]), so that two different lists of fields never give the same
// bytes. The form does not change: it may be stored and compared later.
func AppendField[T ~string | ~[]byte](dst []byte, field T) []byte {
	return append(binary.AppendUvarint(dst, uint64(len(field))), field...)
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
