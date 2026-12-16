package xz

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"hash/crc32"
	"hash/crc64"
	"io"
	"math"
	"slices"

	"github.com/cplieger/go/unpack"
	"github.com/ulikunitz/xz/lzma"
)

// The container (https://tukaani.org/xz/xz-file-format.txt) is parsed here and only LZMA2 is left to
// ulikunitz/xz/lzma: its xz.Reader treats ReaderConfig.DictCap as a floor and allocates whatever each block header
// declares. Its Reader2 (v0.5.18 lzma/reader2.go) stops exactly after the LZMA2 end chunk, reading chunk headers with
// io.ReadFull and bodies through a LimitReader of each chunk's size, so a block's padding and check follow in src.
const (
	headerLen = 12
	lzma2ID   = 0x21
)

var (
	magic     = []byte{0xFD, '7', 'z', 'X', 'Z', 0}
	crc64ECMA = crc64.MakeTable(crc64.ECMA)
)

// Decode returns the content of the xz stream read from r, concatenated streams and stream padding included, as
// xz -d reads them. Every block must hold a lone LZMA2 filter with a check of none, CRC32, CRC64 or SHA-256. A block
// whose dictionary is above maxDict fails with an [*unpack.LimitError] whose Limit is [unpack.MaxDict], before its
// decoder exists. That dictionary is the smaller of the one its header declares and the content size it declares,
// raised to the decoder's 4096-byte floor, so a maxDict below 4096 refuses every block. Any other failure is a
// corrupt stream. Decode reads the first stream header before it returns, and Close returns nil.
func Decode(r io.Reader, maxDict uint32) (io.ReadCloser, error) {
	x := &reader{src: &source{r: bufio.NewReader(&gate{r: r})}, maxDict: maxDict}
	if err := x.streamHeader(); err != nil {
		return nil, err
	}
	return io.NopCloser(x), nil
}

type reader struct {
	err     error // sticky
	index   records
	src     *source
	blk     *block
	check   check
	blocks  int64 // blocks read in the current stream
	maxDict uint32
	flags   [2]byte
}

type block struct {
	lz    *lzma.Reader2
	hash  hash.Hash // nil for no check
	start int64     // source offset of the header's size byte
	hlen  int64
	sizes sizes
	out   int64
}

// sizes are a block header's optional sizes, -1 when absent.
type sizes struct{ compressed, uncompressed int64 }

func (x *reader) Read(p []byte) (int, error) {
	if x.err != nil {
		return 0, again(x.err)
	}
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if x.blk == nil {
			if err := x.advance(); err != nil {
				x.err = again(err)
				return 0, err
			}
			continue
		}
		n, err := x.read(p)
		if err != nil {
			x.err = again(err)
			return n, err
		}
		if n > 0 {
			return n, nil
		}
	}
}

// again is err to keep or return once more: a copy when it is an [*unpack.LimitError], so a caller that changes the
// one it got does not change the verdict.
func again(err error) error {
	if le, ok := err.(*unpack.LimitError); ok && le != nil { //nolint:errorlint // this package's own value, never wrapped
		c := *le
		return &c
	}
	return err
}

// read reads the open block, closing it at the LZMA2 end.
func (x *reader) read(p []byte) (int, error) {
	b := x.blk
	n, err := b.lz.Read(p)
	b.out += int64(n)
	if b.hash != nil {
		b.hash.Write(p[:n])
	}
	if b.sizes.uncompressed >= 0 && b.out > b.sizes.uncompressed {
		return n, &corrupt{what: "a block is larger than its header says"} // with its bytes, so a meter above counts them
	}
	switch {
	case end(err):
		x.blk = nil
		return n, x.finish(b)
	case err != nil:
		return n, &corrupt{what: "LZMA2 data is invalid"} // with its bytes, as above
	}
	return n, nil
}

// advance reads up to the next block's data, through an index and footer, stream padding and the next stream header as
// they come, and returns io.EOF at the end of the input.
func (x *reader) advance() error {
	start := x.src.n
	size, rerr := x.src.ReadByte()
	if rerr != nil {
		return cut(rerr)
	}
	if size != 0 {
		return x.open(start, size)
	}
	if err := x.tail(start); err != nil {
		return err
	}
	more, err := x.padding()
	if err != nil || !more {
		return cmp.Or(err, io.EOF)
	}
	return x.streamHeader()
}

func (x *reader) streamHeader() error {
	var h [headerLen]byte
	if err := x.src.full(h[:]); err != nil {
		return err
	}
	if !bytes.Equal(h[:6], magic) || h[6] != 0 || h[7]&0xF0 != 0 || crc32.ChecksumIEEE(h[6:8]) != binary.LittleEndian.Uint32(h[8:]) {
		return &corrupt{what: "stream header is invalid"}
	}
	c, ok := checks[h[7]]
	if !ok {
		return &corrupt{what: "check type is unsupported"}
	}
	x.check, x.flags, x.index, x.blocks = c, [2]byte(h[6:8]), records{h: sha256.New()}, 0
	return nil
}

// open reads a block header whose size byte, at offset start, is size, and opens its LZMA2 decoder.
func (x *reader) open(start int64, size byte) error {
	h := make([]byte, (int(size)+1)*4)
	h[0] = size
	if err := x.src.full(h[1:]); err != nil {
		return err
	}
	body := len(h) - 4
	if crc32.ChecksumIEEE(h[:body]) != binary.LittleEndian.Uint32(h[body:]) {
		return &corrupt{what: "block header checksum is wrong"}
	}
	sz, declared, err := blockHeader(bytes.NewReader(h[1:body]))
	if err != nil {
		return err
	}
	need := declared
	if sz.uncompressed >= 0 {
		need = min(need, sz.uncompressed)
	}
	dict := max(need, lzma.MinDictCap)          // what the decoder allocates
	limit := min(int64(x.maxDict), math.MaxInt) // the decoder takes an int, so a 32-bit build holds less than maxDict
	if dict > limit {
		return &unpack.LimitError{Limit: unpack.MaxDict, At: limit}
	}
	var in io.Reader = x.src
	if sz.compressed >= 0 {
		in = &span{src: x.src, left: sz.compressed} // the decoder cannot read past the declared size
	}
	lz, err := lzma.Reader2Config{DictCap: int(dict)}.NewReader2(in)
	if err != nil {
		return &corrupt{what: "LZMA2 data is invalid"}
	}
	x.blk = &block{lz: lz, start: start, hlen: int64(len(h)), sizes: sz}
	if x.check.size > 0 {
		x.blk.hash = x.check.newHash()
	}
	return nil
}

// blockHeader reads a block header's fields after its size byte, refusing any filter chain but a lone LZMA2, and
// returns its sizes and the dictionary its LZMA2 property names.
func blockHeader(r *bytes.Reader) (sizes, int64, error) {
	invalid := &corrupt{what: "block header is invalid"}
	flags, err := r.ReadByte()
	if err != nil || flags&0x3C != 0 {
		return sizes{}, 0, invalid
	}
	s, ok := headerSizes(r, flags)
	if !ok {
		return sizes{}, 0, invalid
	}
	if flags&0x03 != 0 {
		return sizes{}, 0, &corrupt{what: "a filter chain is unsupported, only a lone LZMA2"}
	}
	id, err1 := vli(r)
	props, err2 := vli(r)
	d, err3 := r.ReadByte()
	if err1 != nil || err2 != nil || err3 != nil || id != lzma2ID || props != 1 {
		return sizes{}, 0, &corrupt{what: "a filter other than LZMA2 is unsupported"}
	}
	if d > 40 {
		return sizes{}, 0, &corrupt{what: "LZMA2 properties are invalid"}
	}
	for r.Len() > 0 {
		if b, _ := r.ReadByte(); b != 0 {
			return sizes{}, 0, invalid
		}
	}
	return s, lzma2Dict(d), nil
}

// headerSizes reads the sizes a block header's flags say it holds; a declared compressed size is never zero.
func headerSizes(r io.ByteReader, flags byte) (sizes, bool) {
	s := sizes{compressed: -1, uncompressed: -1}
	var err error
	if flags&0x40 != 0 {
		if s.compressed, err = vli(r); err != nil || s.compressed == 0 {
			return sizes{}, false
		}
	}
	if flags&0x80 != 0 {
		if s.uncompressed, err = vli(r); err != nil {
			return sizes{}, false
		}
	}
	return s, true
}

// lzma2Dict is the dictionary an LZMA2 property byte of at most 40 names (xz-file-format 5.3.1).
func lzma2Dict(d byte) int64 {
	if d == 40 {
		return math.MaxUint32
	}
	return int64(2|d&1) << (d/2 + 11)
}

// finish checks a block whose LZMA2 data ended: its sizes, padding and check.
func (x *reader) finish(b *block) error {
	compressed := x.src.n - b.start - b.hlen
	if (b.sizes.compressed >= 0 && b.sizes.compressed != compressed) || (b.sizes.uncompressed >= 0 && b.sizes.uncompressed != b.out) {
		return &corrupt{what: "a block's sizes contradict its header"}
	}
	if err := zeros(x.src, (4-(b.hlen+compressed)%4)%4); err != nil {
		return err
	}
	stored := make([]byte, x.check.size)
	if err := x.src.full(stored); err != nil {
		return err
	}
	if b.hash != nil && !bytes.Equal(x.check.sum(b.hash), stored) {
		return &corrupt{what: "a block's check is wrong"}
	}
	x.index.add(b.hlen+compressed+int64(x.check.size), b.out)
	x.blocks++
	return nil
}

// tail reads the index, whose indicator byte was at offset start, and the stream footer.
func (x *reader) tail(start int64) error {
	crc := crc32.NewIEEE()
	crc.Write([]byte{0})
	r := &hashed{src: x.src, h: crc}
	count, err := vli(r)
	if err != nil {
		return indexErr(err)
	}
	if count != x.blocks {
		return &corrupt{what: "the index does not list the blocks read"}
	}
	got := records{h: sha256.New()}
	for range count {
		unpadded, err := vli(r)
		if err != nil {
			return indexErr(err)
		}
		uncompressed, err := vli(r)
		if err != nil {
			return indexErr(err)
		}
		got.add(unpadded, uncompressed)
	}
	if !bytes.Equal(got.h.Sum(nil), x.index.h.Sum(nil)) {
		return &corrupt{what: "the index does not list the blocks read"}
	}
	if err := zeros(r, (4-(x.src.n-start)%4)%4); err != nil {
		return err
	}
	sum := crc.Sum32()
	var tail [4 + headerLen]byte
	if err := x.src.full(tail[:]); err != nil {
		return err
	}
	f := tail[4:]
	if binary.LittleEndian.Uint32(tail[:4]) != sum {
		return &corrupt{what: "the index checksum is wrong"}
	}
	size := x.src.n - start - headerLen
	if crc32.ChecksumIEEE(f[4:10]) != binary.LittleEndian.Uint32(f) || (int64(binary.LittleEndian.Uint32(f[4:]))+1)*4 != size ||
		[2]byte(f[8:10]) != x.flags || string(f[10:]) != "YZ" {
		return &corrupt{what: "stream footer is invalid"}
	}
	return nil
}

// indexErr classifies a failed read of an index integer.
func indexErr(err error) error {
	if err == errVLI { //nolint:errorlint // this package's own sentinel, never wrapped
		return &corrupt{what: "the index is invalid"}
	}
	return cut(err)
}

// padding skips the zero padding after a stream footer and reports whether another stream follows.
func (x *reader) padding() (bool, error) {
	n := 0
	for {
		b, err := x.src.r.Peek(1)
		if end(err) {
			break
		}
		if err != nil {
			return false, errRead
		}
		if b[0] != 0 {
			if n%4 != 0 {
				return false, &corrupt{what: "stream padding is invalid"}
			}
			return true, nil
		}
		_, _ = x.src.ReadByte()
		n++
	}
	if n%4 != 0 {
		return false, &corrupt{what: "stream padding is invalid"}
	}
	return false, nil
}

// zeros reads n bytes of padding, which must be zero.
func zeros(r io.ByteReader, n int64) error {
	for range n {
		b, err := r.ReadByte()
		if err != nil {
			return cut(err)
		}
		if b != 0 {
			return &corrupt{what: "padding is not zero"}
		}
	}
	return nil
}

// records hashes a stream's (unpadded, uncompressed) block sizes in order, so the index, its record count included, is
// checked against the blocks read without holding a record per block.
type records struct{ h hash.Hash }

func (r *records) add(unpadded, uncompressed int64) {
	r.h.Write(binary.AppendVarint(binary.AppendVarint(nil, unpadded), uncompressed))
}

// check is how a stream's check type is computed and stored: the CRCs little-endian, SHA-256 as is.
type check struct {
	newHash func() hash.Hash
	size    int
	le      bool
}

func (c check) sum(h hash.Hash) []byte {
	b := h.Sum(nil)
	if c.le {
		slices.Reverse(b)
	}
	return b
}

var checks = map[byte]check{
	0x00: {},
	0x01: {newHash: func() hash.Hash { return crc32.NewIEEE() }, size: crc32.Size, le: true},
	0x04: {newHash: func() hash.Hash { return crc64.New(crc64ECMA) }, size: crc64.Size, le: true},
	0x0A: {newHash: sha256.New, size: sha256.Size},
}

// vli reads one of xz's variable-length integers, refusing a non-minimal or over-long encoding.
func vli(r io.ByteReader) (int64, error) {
	var v int64
	for i := range 9 {
		c, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		v |= int64(c&0x7F) << (7 * i)
		if c&0x80 == 0 {
			if i > 0 && c == 0 {
				break
			}
			return v, nil
		}
	}
	return 0, errVLI
}

var errVLI = &corrupt{what: "integer is invalid"}

// gate is the caller's reader beneath the buffer. It returns io.EOF itself and turns every other error into errRead
// with no bytes, so the buffer never holds a byte that came with a failure and no error of the caller's reader is
// inspected or kept past this point. Its first error is its last: the caller's reader is not read again.
type gate struct {
	r   io.Reader
	err error
}

func (g *gate) Read(p []byte) (int, error) {
	if g.err != nil {
		return 0, g.err
	}
	n, err := g.r.Read(p)
	switch {
	case err == nil:
		return n, nil
	case end(err):
		g.err = io.EOF
		return n, io.EOF
	}
	g.err = errRead
	return 0, errRead
}

var errRead = &corrupt{what: "input could not be read"}

// source counts the bytes read from the buffered input, which places block padding and the index size. Its errors
// are the gate's: io.EOF itself or errRead.
type source struct {
	r *bufio.Reader
	n int64
}

func (s *source) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	s.n += int64(n)
	return n, err
}

func (s *source) ReadByte() (byte, error) {
	b, err := s.r.ReadByte()
	if err == nil {
		s.n++
	}
	return b, err
}

func (s *source) full(p []byte) error {
	_, err := io.ReadFull(s, p)
	return cut(err)
}

// span reads at most left bytes of src, a block's declared compressed size.
type span struct {
	src  *source
	left int64
}

func (s *span) Read(p []byte) (int, error) {
	if s.left <= 0 {
		return 0, io.EOF
	}
	n, err := s.src.Read(p[:min(int64(len(p)), s.left)])
	s.left -= int64(n)
	return n, err
}

func (s *span) ReadByte() (byte, error) {
	if s.left <= 0 {
		return 0, io.EOF
	}
	b, err := s.src.ReadByte()
	if err == nil {
		s.left--
	}
	return b, err
}

// hashed feeds each byte read from src to h.
type hashed struct {
	src *source
	h   hash.Hash
}

func (r *hashed) ReadByte() (byte, error) {
	b, err := r.src.ReadByte()
	if err == nil {
		r.h.Write([]byte{b})
	}
	return b, err
}

// cut classifies a failed read of the input: an early end is a cut-short stream.
func cut(err error) error {
	switch {
	case err == nil:
		return nil
	case end(err), err == io.ErrUnexpectedEOF: //nolint:errorlint // io.ReadFull's own sentinel, never wrapped
		return &corrupt{what: "stream is cut short"}
	}
	return errRead // the gate has already reduced every other error to it
}

// corrupt is every failure but a dictionary refusal: fixed text and no cause, since an input's read error or the
// LZMA2 decoder's own could carry a path or input values.
type corrupt struct{ what string }

func (e *corrupt) Error() string { return "xz: " + e.what }

// end reports whether err ends the input: only io.EOF itself does, so a read error that wraps it is no clean end.
func end(err error) bool { return err == io.EOF } //nolint:errorlint // the sentinel itself, by design
