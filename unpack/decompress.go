package unpack

import (
	"bufio"
	"cmp"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"math"
)

// Decompress returns the content of src, a single-file stream in format f (Raw, Gz, Bz2, Xz or Zstd), read up to
// maxOut bytes. A read past maxOut fails with a [*LimitError] whose Limit is [MaxBytes], never a short stream; a
// corrupt stream fails with an error that is not one. The stream is whole, its checks included, only once a Read has
// returned io.EOF, and once a Read has returned an error every later Read returns that error. Gz reads every member,
// as gzip -d does, and ignores trailing zero padding. Xz and Zstd need a [Decoder] from [WithDecoder], which is given
// maxOut as its maxDict, raised to 4096, the smallest dictionary an LZMA2 decoder holds, and capped at
// [math.MaxUint32] and at [math.MaxInt]. Reads fail once ctx is done. The caller must call Close, which closes the
// decoder.
func Decompress(ctx context.Context, src io.Reader, f Format, maxOut int64, opts ...Option) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if maxOut <= 0 {
		return nil, errors.New("unpack: maxOut must be positive")
	}
	if !f.single() {
		return nil, errors.New("unpack: Decompress takes Raw, Gz, Bz2, Xz or Zstd")
	}
	o, err := apply(opts)
	if err != nil {
		return nil, err
	}
	b := &budget{ctxErr: ctx.Err, maxBytes: maxOut, f: f}
	r, closer, err := decode(ctx, b, b.input(src), uint32(min(max(maxOut, minDict), math.MaxUint32, math.MaxInt)), o)
	if err != nil {
		return nil, err
	}
	return &decompressed{Reader: b.stream(r), close: closer}, nil
}

// minDict is the maxDict floor Decompress gives a Decoder, so a small maxOut does not refuse every xz block.
const minDict = 4096

// decompressed is Decompress's stream. It keeps the first error a Read returned, io.EOF included, so no decoder, the
// standard library's bzip2 among them, and no source is read again after it failed or ended. A limit is kept as a
// copy and handed out as a new one, so a caller that changes the one it got does not change the verdict.
type decompressed struct {
	io.Reader
	close func() error
	err   error
}

func (d *decompressed) Read(p []byte) (int, error) {
	if d.err != nil {
		return 0, again(d.err)
	}
	n, err := d.Reader.Read(p)
	if err != nil {
		d.err = again(err)
	}
	return n, err
}

// again is err to keep or return once more: a copy when it is a *LimitError, else err itself.
func again(err error) error {
	if le, ok := err.(*LimitError); ok && le != nil { //nolint:errorlint // the package's own value, never wrapped
		c := *le
		return &c
	}
	return err
}

func (d *decompressed) Close() error { return d.close() }

// decode returns b's stream, decoded from src (already b's input) by b's format, before any metering, and the
// function that releases it.
func decode(ctx context.Context, b *budget, src io.Reader, maxDict uint32, o *options) (io.Reader, func() error, error) {
	nop := func() error { return nil }
	switch b.f {
	case Raw:
		return src, nop, nil
	case Gz:
		r, err := gunzip(src)
		if err != nil {
			return nil, nil, b.project(err)
		}
		return r, nop, nil
	case Bz2:
		return bzip2.NewReader(src), nop, nil
	}
	d, err := o.decoder(b.f)
	if err != nil {
		return nil, nil, err
	}
	rc, err := d(src, maxDict)
	if err != nil {
		return nil, nil, b.refusal(maxDict, err)
	}
	if rc == nil {
		return nil, nil, errors.New("unpack: the Decoder returned no stream and no error")
	}
	w := watch(ctx, b, maxDict, rc)
	return w, w.Close, nil
}

func gunzip(src io.Reader) (io.Reader, error) {
	b := bufio.NewReader(src)
	z, err := gzip.NewReader(b)
	if err != nil {
		return nil, err
	}
	z.Multistream(false)
	return &gzipMembers{z: z, src: b}, nil
}

// gzipMembers reads every gzip member in src, as gzip -d does, and ends the stream at zero bytes running to the end,
// the padding gzip -d ignores. Any other byte after padding is refused. What follows a member is read only by the
// next Read, so a member's last bytes reach the meter, and the caller, while src has sent nothing more.
type gzipMembers struct {
	z     *gzip.Reader
	src   *bufio.Reader
	end   error // sticky: io.ReadFull drops an error sent with the bytes it wanted
	ended bool  // the current member ended with its CRC and length checked
}

func (g *gzipMembers) Read(p []byte) (int, error) {
	if g.end != nil {
		return 0, g.end
	}
	for {
		if g.ended {
			more, err := g.next()
			if err != nil || !more {
				g.end = cmp.Or(err, io.EOF)
				return 0, g.end
			}
			g.ended = false
		}
		n, err := g.z.Read(p)
		if !end(err) {
			return n, err
		}
		g.ended = true
		if n > 0 {
			return n, nil
		}
	}
}

// next skips zero padding and reports whether another member follows.
func (g *gzipMembers) next() (bool, error) {
	padded := false
	for {
		b, err := g.src.ReadByte()
		switch {
		case end(err):
			return false, nil
		case err != nil:
			return false, err
		case b == 0:
			padded = true
			continue
		case padded:
			return false, errors.New("gzip: data after the trailing padding")
		}
		if err := g.src.UnreadByte(); err != nil {
			return false, err
		}
		if err := g.z.Reset(g.src); err != nil {
			return false, err
		}
		g.z.Multistream(false)
		return true, nil
	}
}
