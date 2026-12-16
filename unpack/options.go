package unpack

import (
	"context"
	"errors"
	"io"
)

// Decoder decodes one xz or zstd stream read from r, allocating at most maxDict bytes of dictionary or window. It
// refuses a stream whose header asks for more with a [*LimitError] whose Limit is [MaxDict], not wrapped; every other
// error is reported as a corrupt stream, its text and value dropped. Once ctx, the call's context, is done, reads of r
// fail, and a Read or Close that waits on work of the Decoder's own, such as a child process, must return.
//
// Close is called exactly once: by the Read that reaches the end of the stream, or by the caller's Close. The caller's
// Close may run during a Read, which it should make return; once that Read returns it fails as closed, whatever the
// Decoder returned. A Read blocked in the caller's source returns only when the source does. A Close error after the
// stream ended is reported as a corrupt stream, and so is an end the Decoder reports after its source failed.
type Decoder func(ctx context.Context, r io.Reader, maxDict uint32) (io.ReadCloser, error)

// Option configures one [Decompress] call.
type Option func(*options)

type options struct {
	xz, zstd Decoder
	err      error
}

// WithDecoder makes d decode f, which is [Xz] or [Zstd]. Any other format, or a nil d, makes the call refuse. The last
// WithDecoder for a format wins.
func WithDecoder(f Format, d Decoder) Option {
	return func(o *options) {
		switch {
		case d == nil:
			o.err = errors.New("unpack: WithDecoder needs a decoder")
		case f == Xz:
			o.xz = d
		case f == Zstd:
			o.zstd = d
		default:
			o.err = errors.New("unpack: WithDecoder takes Xz or Zstd")
		}
	}
}

func apply(opts []Option) (*options, error) {
	o := &options{}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("unpack: an Option is nil")
		}
		opt(o)
	}
	return o, o.err
}

// decoder returns the Decoder registered for f, Xz or Zstd, or an error naming the missing one.
func (o *options) decoder(f Format) (Decoder, error) {
	if f == Xz {
		if o.xz == nil {
			return nil, errors.New("unpack: no xz decoder; pass WithDecoder(Xz, ...)")
		}
		return o.xz, nil
	}
	if o.zstd == nil {
		return nil, errors.New("unpack: no zstd decoder; pass WithDecoder(Zstd, ...)")
	}
	return o.zstd, nil
}
