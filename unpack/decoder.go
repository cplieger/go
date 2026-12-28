package unpack

import (
	"bufio"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"io"

	"github.com/cplieger/go/unpack/internal/seal"
)

// decoded is one call's decoded stream, before any metering. One goroutine reads and closes it. Its first result that
// is not data is every later one, so neither the decoder nor the source is read again after the end or a failure.
type decoded struct {
	r   io.Reader
	c   io.Closer // the decoder, nil once it is closed and for a format that has none to close
	in  *ingress
	b   *budget
	err error
}

// decode opens src in b's format. Zip is no stream and never comes here, and a Rar comes out as a tar of the entries
// that only asks for: seal.All, seal.List or an index.
func decode(ctx context.Context, b *budget, src io.Reader, ds decoders, only int) (*decoded, error) {
	d := &decoded{in: b.input(src), b: b}
	switch b.f {
	case Raw, Tar:
		d.r = d.in
	case Gz, TarGz:
		r, err := gunzip(d.in)
		if err != nil {
			return nil, b.project(err)
		}
		d.r = r
	case Bz2, TarBz2:
		d.r = bzip2.NewReader(d.in)
	default:
		open, err := ds.of(b.f)
		if err != nil {
			return nil, err
		}
		rc, err := open(ctx, d.in, seal.Call{MaxBytes: b.lim.MaxBytes, MaxDict: b.lim.MaxDict, Only: only})
		if err != nil {
			return nil, b.refusal(err)
		}
		d.r, d.c = rc, rc
	}
	return d, nil
}

func (d *decoded) Read(p []byte) (int, error) {
	if d.err != nil {
		return 0, d.err
	}
	n, err := d.r.Read(p)
	switch {
	case err == nil:
		return n, nil
	case end(err):
		d.err = d.finish()
	default:
		n, d.err = 0, d.b.refusal(err)
	}
	return n, d.err
}

// finish decides whether the end the decoder reported is the end of a whole stream: the decoder closes well, so a
// program that fails after its last byte fails the call, and the source has ended too, so nothing is left behind.
func (d *decoded) finish() error {
	if err := d.Close(); err != nil {
		return d.b.refusal(err)
	}
	if err := d.b.ctxErr(); err != nil {
		return err
	}
	if err := d.in.atEnd(); err != nil {
		return d.b.project(err)
	}
	return io.EOF
}

// Close closes the decoder once. Before the end its error says nothing, since it was stopped on purpose.
func (d *decoded) Close() error {
	c := d.c
	if c == nil {
		return nil
	}
	d.c = nil
	return c.Close()
}

// refusal is err, which a decoder returned, as the call reports it.
func (b *budget) refusal(err error) error {
	if b.ctxErr() != nil || b.in.failed.Load() {
		return b.project(err) // what the decoder says of an input that broke off is not about the input
	}
	if p, ok := err.(seal.ProgramError); ok { //nolint:errorlint // the value itself, by contract
		if p.Ended {
			return &failure{why: "the program was ended from outside", sentinel: ErrProgram}
		}
		return &failure{why: "the program could not be started", errno: p.Errno, sentinel: ErrProgram}
	}
	switch err { //nolint:errorlint // the sentinels themselves, by contract
	case seal.ErrDict:
		return b.limit(MaxDict, int64(b.lim.MaxDict))
	case seal.ErrEncrypted:
		return refuse(0, "the archive is encrypted")
	case seal.ErrVolumes:
		return refuse(0, "the archive goes on in another file")
	case seal.ErrTime:
		return refuse(0, "the archive takes too much time")
	case seal.ErrNoChild:
		return &failure{why: "rar.Child is not called at the start of main", sentinel: ErrProgram}
	}
	return b.project(err)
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
// the padding gzip -d ignores. Any other byte after padding is refused. What follows a member is looked at only by the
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
