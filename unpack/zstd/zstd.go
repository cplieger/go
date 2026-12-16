package zstd

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"sync"

	"github.com/cplieger/go/unpack"
	"github.com/cplieger/go/unpack/internal/ingress"
	"github.com/klauspost/compress/zstd"
)

// Frame and block fields of RFC 8878 section 3.1.
const (
	frameMagic     = 0xFD2FB528
	skippableMagic = 0x184D2A50 // the low four bits are free
	singleSegment  = 1 << 5
	checksumFlag   = 1 << 2
	reservedBit    = 1 << 3 // RFC 8878 3.1.1.1.1: must be zero
	rleBlock       = 1
)

// Decode returns the content of the zstd frames read from r, skippable frames included, as zstd -d reads them. A frame
// whose window, or for a single-segment frame the content size it declares, is above maxDict fails with an
// [*unpack.LimitError] whose Limit is [unpack.MaxDict] before the decoder reads the end of the frame's header. The
// decoder holds at least 1 KiB, zstd's smallest window, so a maxDict under that bounds the headers accepted, not the
// window held. Any other failure is a corrupt stream, input holding no frame included. Once ctx is done, r is not read
// again and the stream fails with the context's error. The first error a Read returns is every later result. Close
// releases the decoder; run while a Read is pending, it waits for that Read to return.
func Decode(ctx context.Context, r io.Reader, maxDict uint32) (io.ReadCloser, error) {
	g := &gate{src: bufio.NewReader(ingress.New(r, ctx.Err, errRead)), maxDict: maxDict, part: magicPart, want: 4}
	// v1.21.0 returns ErrWindowSizeExceeded both for a frame window over these bounds and for a block larger than its
	// window (blockdec.go), so the gate decides the limit and these bounds only back it. One decoder keeps it on the
	// calling goroutine, and the gate hides any Len and Bytes methods of r, through which MaxMemory caps the output.
	floor := max(uint64(maxDict), zstd.MinWindowSize)
	d, err := zstd.NewReader(g, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(floor),
		zstd.WithDecoderMaxMemory(floor))
	if err != nil {
		return nil, &corrupt{what: "decoder could not start"}
	}
	return &reader{d: d, g: g, ctxErr: ctx.Err}, nil
}

// reader serializes the decoder's Read and Close, which klauspost/compress does not make safe to run together.
type reader struct {
	err    error // the first failure or the end, sticky
	ctxErr func() error
	d      *zstd.Decoder
	g      *gate
	mu     sync.Mutex
}

// Read returns the bytes the decoder produced together with any failure, so a meter above counts them before it
// looks at the failure. The context's error wins over any other result, then the gate's, which the decoder may have
// translated. The kept limit is handed out as a new copy each time, so a caller that changes the one it got does not
// change the verdict.
func (z *reader) Read(p []byte) (int, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.err != nil {
		return 0, again(z.err)
	}
	if err := z.ctxErr(); err != nil {
		z.err = err
		return 0, err
	}
	n, err := z.d.Read(p)
	switch {
	case z.g.err != nil:
		err = z.g.err
	case err == nil:
		return n, nil
	case end(err):
		err = io.EOF
	default:
		err = &corrupt{what: "frame data is invalid"}
	}
	if cerr := z.ctxErr(); cerr != nil {
		err = cerr
	}
	z.err = err
	return n, again(err)
}

// again is err to hand out: a new copy when it is an [*unpack.LimitError].
func again(err error) error {
	if le, ok := err.(*unpack.LimitError); ok && le != nil { //nolint:errorlint // the gate's own value, never wrapped
		c := *le
		return &c
	}
	return err
}

func (z *reader) Close() error {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.d.Close()
	return nil
}

// part names the structure the gate is collecting.
type part uint8

const (
	magicPart  part = iota // a frame's magic number
	sizePart               // a skippable frame's size
	descPart               // the frame header descriptor
	headerPart             // the rest of the frame header
	blockPart              // a block header
)

// gate reads the frame structure of the bytes it passes to the decoder, refusing a frame whose window is above
// maxDict before the decoder has the frame's whole header.
type gate struct {
	err     error // sticky
	src     *bufio.Reader
	buf     []byte // the part collected so far
	skip    int64  // bytes to pass before the next part
	want    int    // the part's length
	maxDict uint32
	part    part
	desc    byte
	framed  bool // a frame's magic number has been read
}

func (g *gate) Read(p []byte) (int, error) {
	if g.err != nil {
		return 0, g.err
	}
	n, err := g.src.Read(p)
	if err != nil && !end(err) {
		g.err = errRead
		return 0, g.err
	}
	for i := 0; i < n; {
		if g.skip > 0 {
			k := min(g.skip, int64(n-i))
			g.skip -= k
			i += int(k)
			continue
		}
		if perr := g.push(p[i]); perr != nil {
			g.err = perr
			return 0, perr
		}
		i++
	}
	switch {
	case err == nil:
		return n, nil
	case end(err) && g.framed && g.part == magicPart && len(g.buf) == 0 && g.skip == 0:
		return n, io.EOF
	default: // the end, inside a frame or before any
		g.err = &corrupt{what: "stream is cut short"}
	}
	return n, g.err
}

func (g *gate) expect(p part, n int) {
	g.part, g.want = p, n
}

// push adds b to the part being collected and, once the part is whole, reads it.
func (g *gate) push(b byte) error {
	g.buf = append(g.buf, b)
	if len(g.buf) < g.want {
		return nil
	}
	buf := g.buf
	g.buf = g.buf[:0]
	switch g.part {
	case magicPart:
		m := binary.LittleEndian.Uint32(buf)
		switch {
		case m == frameMagic:
			g.expect(descPart, 1)
		case m&^0xF == skippableMagic:
			g.expect(sizePart, 4)
		default:
			return &corrupt{what: "a frame is not zstd"}
		}
		g.framed = true
	case sizePart:
		g.skip = int64(binary.LittleEndian.Uint32(buf))
		g.expect(magicPart, 4)
	case descPart:
		return g.descriptor(buf[0])
	case headerPart:
		if need := g.window(buf); need > uint64(g.maxDict) {
			return &unpack.LimitError{Limit: unpack.MaxDict, At: int64(g.maxDict)}
		}
		g.expect(blockPart, 3)
	case blockPart:
		h := uint32(buf[0]) | uint32(buf[1])<<8 | uint32(buf[2])<<16
		g.skip = int64(h >> 3)
		if (h>>1)&3 == rleBlock {
			g.skip = 1
		}
		if h&1 == 0 {
			g.expect(blockPart, 3)
			break
		}
		if g.desc&checksumFlag != 0 {
			g.skip += 4
		}
		g.expect(magicPart, 4)
	}
	return nil
}

// descriptor reads a frame header descriptor. Its reserved bit is refused here, before the window is read, so a header
// with that bit set is reported as corrupt, never as a limit.
func (g *gate) descriptor(d byte) error {
	if d&reservedBit != 0 {
		return &corrupt{what: "a frame header descriptor is invalid"}
	}
	g.desc = d
	n := [4]int{0, 1, 2, 4}[d&3] + g.fcsLen()
	if d&singleSegment == 0 {
		n++ // the window descriptor
	}
	g.expect(headerPart, n)
	return nil
}

func (g *gate) fcsLen() int {
	if n := [4]int{0, 2, 4, 8}[g.desc>>6]; n > 0 || g.desc&singleSegment == 0 {
		return n
	}
	return 1
}

// window returns the window the frame header h declares, which for a single-segment frame is its content size.
func (g *gate) window(h []byte) uint64 {
	if g.desc&singleSegment == 0 {
		base := uint64(1) << (10 + h[0]>>3)
		return base + base/8*uint64(h[0]&7)
	}
	var v uint64
	for i, b := range h[len(h)-g.fcsLen():] {
		v |= uint64(b) << (8 * i)
	}
	if g.fcsLen() == 2 {
		v += 256
	}
	return v
}

var errRead = &corrupt{what: "input could not be read"}

// corrupt is every failure but a dictionary refusal: fixed text and no cause, since an input's read error or the
// decoder's own could carry a path or input values.
type corrupt struct{ what string }

func (e *corrupt) Error() string { return "zstd: " + e.what }

// end reports whether err ends the input: only io.EOF itself does, so a read error that wraps it is no clean end.
func end(err error) bool { return err == io.EOF } //nolint:errorlint // the sentinel itself, by design
