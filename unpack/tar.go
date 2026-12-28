package unpack

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"

	"github.com/cplieger/go/unpack/internal/seal"
)

// tarStream reads a tar entry by entry and says io.EOF only for a whole one.
type tarStream struct {
	tr     *tar.Reader
	stream io.Reader // metered against MaxBytes
	tail   *tail
	d      *decoded
	b      *budget
	left   int64 // the current entry's size, still to be charged when it is stepped over
}

func openTar(ctx context.Context, b *budget, src io.Reader, ds decoders, ask seal.Call) (*tarStream, error) {
	d, err := decode(ctx, b, src, ds, ask)
	if err != nil {
		return nil, err
	}
	s := b.stream(d)
	t := &tail{r: s}
	return &tarStream{tr: tar.NewReader(t), stream: s, tail: t, d: d, b: b}, nil
}

func (t *tarStream) Close() error { return t.d.Close() }

// next returns the next entry, whose content the tar.Reader then reads. archive/tar ends the same way with and without
// the blocks that close an archive, so a tar cut between two entries would pass as whole: the end counts only when
// those blocks were read. For that the entry before is read to its end first, and what next itself takes is the rest of
// its last block, headers, or the closing blocks.
func (t *tarStream) next() (*tar.Header, error) {
	if err := t.step(); err != nil {
		return nil, err
	}
	t.tail.n = 0
	hdr, err := t.tr.Next()
	switch {
	case err == nil:
		// Both can be a few bytes of a string that holds the whole PAX header, up to 1 MiB, and would keep it in memory.
		hdr.Name, hdr.Linkname = strings.Clone(hdr.Name), strings.Clone(hdr.Linkname)
		if t.left = hdr.Size; headerOnly(hdr.Typeflag) {
			t.left = 0 // a size here describes nothing that follows
		}
		return hdr, nil
	case !end(err):
		return nil, t.b.project(err)
	case !t.tail.closing():
		return nil, refuse(0, "the tar ends without its closing blocks")
	}
	// Read on to the end, so a decompressor checks its trailer and a program's exit is seen; the meter counts it.
	if _, err := io.Copy(io.Discard, t.stream); err != nil {
		return nil, err
	}
	return nil, io.EOF
}

// headerOnly reports whether an entry of type flag has no content in the archive, whatever size it names.
func headerOnly(flag byte) bool {
	switch flag {
	case tar.TypeLink, tar.TypeSymlink, tar.TypeChar, tar.TypeBlock, tar.TypeDir, tar.TypeFifo:
		return true
	}
	return false
}

// step reads what is left of the current entry. A sparse file's holes are read as zeros and take time but no input, so
// the declared sizes together are bounded as well, and the context is checked where they come out.
func (t *tarStream) step() error {
	if t.left > t.b.lim.MaxBytes-t.b.stepped {
		return t.b.limit(MaxBytes, t.b.lim.MaxBytes)
	}
	t.b.stepped += t.left
	t.left = 0
	if _, err := io.Copy(dropped{t.b}, t.tr); err != nil {
		return t.b.project(err)
	}
	return nil
}

// dropped takes what nobody reads.
type dropped struct{ b *budget }

func (d dropped) Write(p []byte) (int, error) { return len(p), d.b.ctxErr() }

// tail keeps the last bytes read through it, as many as the two blocks of zeros that close a tar, and counts what is
// read since n was set to 0.
type tail struct {
	r    io.Reader
	n    int64
	last [1024]byte
}

func (t *tail) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	t.n += int64(n)
	if n >= len(t.last) {
		copy(t.last[:], p[n-len(t.last):n])
	} else {
		copy(t.last[:], t.last[n:])
		copy(t.last[len(t.last)-n:], p[:n])
	}
	return n, err
}

// closing reports whether what was read last is the two closing blocks.
func (t *tail) closing() bool { return t.n >= int64(len(t.last)) && t.last == [len(t.last)]byte{} }

// tarBlock reports whether b begins with the header of a tar entry, as archive/tar judges it.
func tarBlock(b []byte) bool {
	if len(b) < 512 {
		return false
	}
	_, err := tar.NewReader(bytes.NewReader(b[:512])).Next()
	return !end(err) && !errors.Is(err, tar.ErrHeader) // zeros end a tar, and a header may ask for more than is here
}
