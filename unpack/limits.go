package unpack

import "errors"

// Limits bounds one call. Every field must be positive: a zero field is refused, so no limit is ever off by
// omission.
type Limits struct {
	// MaxBytes caps the decompressed bytes read from the input and, separately, the file content written.
	MaxBytes int64
	// MaxEntries caps the archive's entries plus the parent directories they need and do not declare. It also
	// bounds a zip's central directory, whose records are each at most 4142 bytes.
	MaxEntries int64
	// MaxEntryBytes caps one entry's content, checked against its declared size before it is read.
	MaxEntryBytes int64
	// MaxDict caps the dictionary or window of an xz or zstd stream.
	MaxDict uint32
}

func (l Limits) validate() error {
	switch {
	case l.MaxBytes <= 0:
		return errors.New("unpack: Limits.MaxBytes must be positive")
	case l.MaxEntries <= 0:
		return errors.New("unpack: Limits.MaxEntries must be positive")
	case l.MaxEntryBytes <= 0:
		return errors.New("unpack: Limits.MaxEntryBytes must be positive")
	case l.MaxDict == 0:
		return errors.New("unpack: Limits.MaxDict must be positive")
	}
	return nil
}
