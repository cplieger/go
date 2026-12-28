package unpack

import (
	"errors"

	"github.com/cplieger/go/unpack/internal/seal"
)

// Option brings a format to a call that this package does not read by itself: xz.Decoder() and rar.Reader() of the
// packages beside this one, or [Command] for the system's own program. Only this module makes one.
type Option = seal.Option

// decoders are the formats a call was given.
type decoders map[seal.Kind]seal.Decode

func apply(opts []Option) (decoders, error) {
	ds := decoders{}
	for _, o := range opts {
		kind, decode, err := seal.Open(o)
		switch {
		case err != nil:
			return nil, err
		case decode == nil:
			return nil, errors.New("unpack: an Option is empty")
		}
		ds[kind] = decode
	}
	return ds, nil
}

// of returns the decoder for f, Rar or one of the xz or zstd forms.
func (ds decoders) of(f Format) (seal.Decode, error) {
	var kind seal.Kind
	var missing error
	switch f {
	case Rar:
		kind, missing = seal.Rar, errors.New("unpack: no rar reader; pass rar.Reader()")
	case Zstd, TarZstd:
		kind, missing = seal.Zstd, errors.New("unpack: no zstd decoder; pass Command(Zstd, ...)")
	default:
		kind, missing = seal.Xz, errors.New("unpack: no xz decoder; pass xz.Decoder() or Command(Xz, ...)")
	}
	if d := ds[kind]; d != nil {
		return d, nil
	}
	return nil, missing
}
