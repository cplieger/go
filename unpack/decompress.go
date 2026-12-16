package unpack

import (
	"bufio"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"math"

	"github.com/cplieger/go/unpack/internal/ingress"
)

// Decompress returns the content of src, a single-file stream in format f (Raw, Gz, Bz2, Xz or Zstd), read up to
// maxOut bytes. A read past maxOut fails with a [*LimitError] whose Limit is [MaxBytes], never a short stream; a
// corrupt stream fails with an error that is not one. The stream is whole, its checks included, only once a Read has
// returned io.EOF, and the first Read result that is not data, io.EOF included, is every later result. Gz reads every
// member, as gzip -d does, and ignores trailing zero padding. Xz and Zstd need a [Decoder] from [WithDecoder], which
// is given ctx and maxOut as its maxDict, raised to 4096, the smallest dictionary an LZMA2 decoder holds, and capped
// at [math.MaxUint32] and at [math.MaxInt]. Reads fail once ctx is done. The caller must call Close, which closes the
// decoder; a Read during or after Close fails as closed, unless the stream had already ended.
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
	s := &stream{ctxErr: ctx.Err, f: f, maxOut: maxOut, room: maxOut, maxDict: uint32(min(max(maxOut, minDict), math.MaxUint32, math.MaxInt))}
	s.in = ingress.New(src, s.halted, corrupt(f))
	if err := s.open(ctx, s.in, o); err != nil {
		s.state.Store(stopped) // a Decoder that started reading before it failed reads no more
		return nil, err
	}
	return s, nil
}

// minDict is the maxDict floor Decompress gives a Decoder, so a small maxOut does not refuse every xz block.
const minDict = 4096

// open sets s to decode in, the caller's source behind its boundary, in s's format; ctx goes to a Decoder.
func (s *stream) open(ctx context.Context, in io.Reader, o *options) error {
	switch s.f {
	case Raw:
		s.src = in
	case Gz:
		r, err := gunzip(in)
		if err != nil {
			return s.refusal(err)
		}
		s.src = r
	case Bz2:
		s.src = bzip2.NewReader(in)
	default:
		d, err := o.decoder(s.f)
		if err != nil {
			return err
		}
		rc, err := d(ctx, in, s.maxDict)
		if err != nil {
			return s.refusal(err)
		}
		if rc == nil {
			return errors.New("unpack: the Decoder returned no stream and no error")
		}
		s.src, s.dec = rc, rc
	}
	return nil
}

// flagReserved holds the FLG bits RFC 1952 section 2.3.1.2 reserves and tells a reader to refuse; compress/gzip
// ignores them.
const flagReserved = 0xE0

func gunzip(src io.Reader) (io.Reader, error) {
	b := bufio.NewReader(src)
	if err := reserved(b); err != nil {
		return nil, err
	}
	z, err := gzip.NewReader(b)
	if err != nil {
		return nil, err
	}
	z.Multistream(false)
	return &gzipMembers{z: z, src: b}, nil
}

// reserved refuses the member header that starts b when its FLG byte sets a reserved bit. A header too short to hold
// FLG is left to compress/gzip, which refuses it.
func reserved(b *bufio.Reader) error {
	if h, err := b.Peek(4); err == nil && h[3]&flagReserved != 0 {
		return errors.New("gzip: a reserved header flag is set")
	}
	return nil
}

// gzipMembers reads every gzip member in src, as gzip -d does, and ends the stream at zero bytes running to the end,
// the padding gzip -d ignores. Any other byte after padding is refused. What follows a member is inspected only by the
// next Read, so a member's last bytes reach the caller while src has sent nothing more.
type gzipMembers struct {
	z     *gzip.Reader
	src   *bufio.Reader
	ended bool // the current member ended with its CRC and length checked
}

func (g *gzipMembers) Read(p []byte) (int, error) {
	for {
		if g.ended {
			more, err := g.next()
			if err != nil {
				return 0, err
			}
			if !more {
				return 0, io.EOF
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
		if err := reserved(g.src); err != nil {
			return false, err
		}
		if err := g.z.Reset(g.src); err != nil {
			return false, err
		}
		g.z.Multistream(false)
		return true, nil
	}
}
