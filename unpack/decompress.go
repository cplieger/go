package unpack

import (
	"context"
	"errors"
	"io"

	"github.com/cplieger/go/unpack/internal/seal"
)

// Decompress returns the content of src, one compressed file in format f (Raw, Gz, Bz2, Xz or Zstd), read up to maxOut
// bytes. A read past maxOut fails with a [*LimitError] whose Limit is [MaxBytes], never with a short stream, and a
// stream whose dictionary is above maxDict with one whose Limit is [MaxDict]; both must be positive. The stream is
// whole, its checks included, only once a Read has returned io.EOF, and the first result that is not data is every
// later one. Gz reads every member, as gzip -d does, and ignores trailing zero padding. Xz and Zstd need an [Option].
//
// One goroutine reads and closes the stream. To stop a Read, end ctx or close src. The caller must call Close.
func Decompress(ctx context.Context, src io.Reader, f Format, maxOut int64, maxDict uint32, opts ...Option) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if maxOut <= 0 || maxDict == 0 {
		return nil, errors.New("unpack: maxOut and maxDict must be positive")
	}
	if !f.single() {
		return nil, errors.New("unpack: Decompress takes Raw, Gz, Bz2, Xz or Zstd; use Extract or Pick for an archive")
	}
	ds, err := apply(opts)
	if err != nil {
		return nil, err
	}
	b := &budget{ctxErr: ctx.Err, lim: Limits{MaxBytes: maxOut, MaxDict: maxDict}, f: f}
	d, err := decode(ctx, b, src, ds, seal.Call{What: seal.All})
	if err != nil {
		return nil, err
	}
	return &decompressed{Reader: b.stream(d), d: d}, nil
}

type decompressed struct {
	io.Reader
	d *decoded
}

func (s *decompressed) Close() error {
	_ = s.d.Close() // stopped on purpose; at the end finish has judged it already
	if s.d.err == nil {
		s.d.err = errClosed
	}
	return nil
}

var errClosed = refuse(0, "the stream is closed")
