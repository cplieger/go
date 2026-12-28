package unpack

import (
	"archive/zip"
	"bufio"
	"compress/flate"
	"encoding/binary"
	"hash"
	"hash/crc32"
	"io"
	"math"
	"slices"
	"sort"
)

const (
	zipDirRecordLen = 46 // + name, extra and comment
	zipEndLen       = 22 // + comment
	zip64LocatorLen = 20
	zip64EndLen     = 56
	zipEndSearch    = 65 * 1024
	zipDirRecordSig = 0x02014b50
	zip64EndSig     = 0x06064b50
	zip64LocatorSig = 0x07064b50
	// maxZipRecord bounds one central-directory record: its fixed part plus a name, extra field and comment of
	// maxName bytes together.
	maxZipRecord = zipDirRecordLen + maxName
	// maxZipDirectory bounds the central-directory records archive/zip holds in memory, the records of both walked
	// starts together: 268 bytes a record at 250,000 entries.
	maxZipDirectory  = 64 << 20
	zipDescriptorSig = 0x08074b50
	zipDescriptorLen = 16 // the signature, the CRC-32 and two 32-bit sizes
)

// errNoContainer is walkZipDirectory finding no end record, which Pick turns into ErrNotArchive where nothing else
// says that the input is a zip.
var errNoContainer = refuse(0, "the zip has no end of central directory record")

// errUnread is a read, while archive/zip parses, of zip metadata the walk did not read: a source that changed, or a
// directory that points into itself. Either way the zip is corrupt.
var errUnread = corrupt(Zip)

var errCountMismatch = refuse(0, "the zip central directory holds a different number of records than its end record declares")

// openZip opens a zip of size bytes from src, a sourceAt, under b, and returns it with the view member reads. The
// directory walk reads src through a pinned view that keeps every byte it read, then archive/zip parses that view:
// it reads exactly the end records and directory the walk checked, however src changes. Members are read only
// through member.
func openZip(b *budget, src io.ReaderAt, size int64) (*zip.Reader, io.ReaderAt, error) {
	p := &pinned{r: src, ctxErr: b.ctxErr, keep: true, limit: math.MaxInt64}
	records, meta, err := walkZipDirectory(b, p, size)
	if err != nil {
		return nil, nil, err
	}
	p.keep, p.limit = false, meta
	zr, err := zip.NewReader(p, size)
	if err != nil {
		return nil, nil, b.project(err)
	}
	p.limit = math.MaxInt64 // the directory is parsed: what is read now is local headers and member data
	if int64(len(zr.File)) != records {
		return nil, nil, errCountMismatch
	}
	return zr, p, nil
}

// member returns f's content, read from ra, the zip's view, under b: its data through b's input, so each read checks
// the call's context, inflated for Deflate, and checked at its end against the central directory's size and CRC-32,
// and the data descriptor's CRC-32 when the entry has one, as archive/zip checks them. method has passed f.
// archive/zip's own decompressors, process-wide ones included, are never reached.
func member(b *budget, ra io.ReaderAt, f *zip.File) (io.Reader, error) {
	off, err := f.DataOffset() // reads the local header
	if err != nil {
		return nil, b.project(err)
	}
	if err := b.ctxErr(); err != nil {
		return nil, err
	}
	n := declaredSize(f.CompressedSize64)
	if n < 0 || n > math.MaxInt64-zipDescriptorLen-off {
		return nil, corrupt(Zip)
	}
	var r io.Reader = b.input(io.NewSectionReader(ra, off, n))
	if f.Method == zip.Deflate {
		r = flate.NewReader(r)
	}
	c := &checked{r: r, b: b, size: f.UncompressedSize64, crc: f.CRC32, h: crc32.NewIEEE()}
	switch {
	case f.Flags&zipDataDescriptor != 0:
		c.desc = b.input(io.NewSectionReader(ra, off+n, zipDescriptorLen))
		c.sum = true
	case f.CRC32 != 0:
		c.sum = true // archive/zip skips a zero CRC with no descriptor: a writer that left it unset
	}
	return c, nil
}

// zipDataDescriptor is the general-purpose flag of an entry whose CRC and sizes follow its data.
const zipDataDescriptor = 0x8

// checked is a member's content, refused unless it holds exactly size bytes and, when sum is set, they hash to crc, the
// CRC-32 desc's data descriptor also holds. A longer one is refused at the first byte too many, so it takes no room from
// another. Refused, it still returns the bytes it read, so the content meter above it sees an overrun first.
type checked struct {
	r    io.Reader
	desc io.Reader // the data descriptor, nil for none
	b    *budget
	h    hash.Hash32
	n    uint64
	size uint64
	crc  uint32
	sum  bool
}

func (c *checked) Read(p []byte) (int, error) {
	if room := c.size - c.n; uint64(len(p)) > room {
		p = p[:room+1]
	}
	n, err := c.r.Read(p)
	if n < 0 || n > len(p) {
		return 0, corrupt(Zip) // a count outside p breaks the io.Reader contract
	}
	c.n += uint64(n)
	c.h.Write(p[:n])
	switch {
	case c.n > c.size:
		return n, corrupt(Zip)
	case err == nil:
		return n, nil
	case !end(err):
		return 0, c.b.project(err)
	case c.n != c.size || c.sum && c.h.Sum32() != c.crc:
		return n, corrupt(Zip)
	case c.desc != nil:
		if derr := descriptor(c.desc, c.crc); derr != nil {
			return n, c.b.project(derr)
		}
	}
	return n, io.EOF
}

// descriptor reads a data descriptor from r, with or without its signature, and refuses one whose CRC-32 is not crc.
// Its sizes are not read: the central directory's, ZIP64 included, are the ones checked.
func descriptor(r io.Reader, crc uint32) error {
	var d [12]byte
	if _, err := io.ReadFull(r, d[:4]); err != nil {
		return err
	}
	at := 4 // no signature: these four bytes are the CRC
	if binary.LittleEndian.Uint32(d[:4]) == zipDescriptorSig {
		at = 0
	}
	if _, err := io.ReadFull(r, d[at:]); err != nil {
		return err
	}
	if binary.LittleEndian.Uint32(d[:4]) != crc {
		return corrupt(Zip)
	}
	return nil
}

// walkZipDirectory counts the central-directory records zip.NewReader would read, from wherever it would start
// reading them, and returns the record count the end records declare and where the lowest start is. It refuses a walked count above MaxEntries,
// a record over maxZipRecord bytes, and a declared count other than the one walked from where archive/zip starts.
// zip.NewReader reads records until one lacks the record signature or is cut short, whatever the end record
// declares, and stops no later than this walk, so it reads no more records than the walk counted.
func walkZipDirectory(b *budget, r io.ReaderAt, size int64) (records, meta int64, err error) {
	maxEntries := b.lim.MaxEntries
	dir, ok, err := readZipEnd(r, size, min(maxEntries, math.MaxInt64-1)+1)
	if err != nil {
		return 0, 0, err
	}
	if !ok {
		return 0, 0, errNoContainer
	}
	starts, err := zipStarts(r, size, dir)
	if err != nil {
		return 0, 0, err
	}
	var dirBytes int64 // both starts' records together, at most maxZipDirectory
	for i, s := range starts {
		n, err := countZipRecords(b, r, size, s, &dirBytes)
		if err != nil {
			return 0, 0, err
		}
		if n > maxEntries {
			return 0, 0, b.limit(MaxEntries, maxEntries)
		}
		// archive/zip reads from the first start when a record sits there; its own count check covers 16 bits only.
		if i == 0 && n != dir.records {
			return 0, 0, errCountMismatch
		}
	}
	return dir.records, starts[0], nil
}

// zipStarts returns where zip.NewReader may start reading records: the end record less the directory's size,
// which absorbs bytes prepended to the archive, and also the declared offset when it is lower and a record
// already sits there. Both are walked, since this walk's record check is looser than the reader's.
func zipStarts(r io.ReaderAt, size int64, dir zipEnd) ([]int64, error) {
	start := dir.endAt - dir.size
	if dir.size < 0 || start < 0 {
		return nil, refuse(0, "the zip central directory does not fit the input")
	}
	if dir.offset >= 0 && dir.offset < start {
		at, err := zipRecordAt(r, size, dir.offset)
		if err != nil {
			return nil, err
		}
		if at {
			return []int64{dir.offset, start}, nil
		}
	}
	return []int64{start}, nil
}

// zipEnd is the end record's fields, each -1 when it overflows what it could describe (records past the record
// limit, a size or offset past the input).
type zipEnd struct {
	endAt   int64 // the end record, or the ZIP64 end record when there is one
	records int64
	size    int64
	offset  int64
}

// readZipEnd reads the end record as archive/zip finds it: the last signature in the final zipEndSearch bytes
// whose comment fits, then the ZIP64 end record its locator names when a classic field is saturated. ok is false
// when there is no end record at all.
func readZipEnd(r io.ReaderAt, size, recordLimit int64) (dir zipEnd, ok bool, err error) {
	tail := min(size, zipEndSearch)
	if tail < zipEndLen {
		return zipEnd{}, false, nil
	}
	buf := make([]byte, tail)
	if rerr := readAt(r, buf, size-tail); rerr != nil {
		return zipEnd{}, false, rerr
	}
	at := -1
	for i := len(buf) - zipEndLen; i >= 0; i-- {
		if string(buf[i:i+4]) == "PK\x05\x06" {
			if int(binary.LittleEndian.Uint16(buf[i+20:]))+zipEndLen+i <= len(buf) {
				at = i
			}
			break
		}
	}
	if at < 0 {
		return zipEnd{}, false, nil
	}
	b := buf[at+8:]
	dir = zipEnd{
		endAt:   size - tail + int64(at),
		records: leWithin(b[2:4], recordLimit),
		size:    leWithin(b[4:8], size),
		offset:  leWithin(b[8:12], size),
	}
	if string(b[2:4]) == "\xff\xff" || string(b[4:8]) == "\xff\xff\xff\xff" || string(b[8:12]) == "\xff\xff\xff\xff" {
		if dir, err = readZip64End(r, size, recordLimit, dir); err != nil {
			return zipEnd{}, true, err
		}
	}
	return dir, true, nil
}

// readZip64End follows a valid ZIP64 locator before the end record, as archive/zip does, keeping the classic fields
// when there is none.
func readZip64End(r io.ReaderAt, size, recordLimit int64, dir zipEnd) (zipEnd, error) {
	loc := dir.endAt - zip64LocatorLen
	if loc < 0 {
		return dir, nil
	}
	var l [zip64LocatorLen]byte
	if err := readAt(r, l[:], loc); err != nil {
		return zipEnd{}, err
	}
	if binary.LittleEndian.Uint32(l[:]) != zip64LocatorSig ||
		binary.LittleEndian.Uint32(l[4:]) != 0 || binary.LittleEndian.Uint32(l[16:]) != 1 {
		return dir, nil
	}
	p := leWithin(l[8:16], size-zip64EndLen)
	if p < 0 {
		return zipEnd{}, refuse(0, "the zip64 end record is outside the input")
	}
	var e [zip64EndLen]byte
	if err := readAt(r, e[:], p); err != nil {
		return zipEnd{}, err
	}
	if binary.LittleEndian.Uint32(e[:]) != zip64EndSig {
		return zipEnd{}, refuse(0, "the zip64 end record has no signature")
	}
	return zipEnd{
		endAt:   p,
		records: leWithin(e[32:40], recordLimit),
		size:    leWithin(e[40:48], size),
		offset:  leWithin(e[48:56], size),
	}, nil
}

// leWithin reads b as a little-endian unsigned integer, -1 when it is above limit.
func leWithin(b []byte, limit int64) int64 {
	var v int64
	for _, c := range slices.Backward(b) {
		if v > limit>>8 {
			return -1
		}
		v = v<<8 | int64(c)
	}
	if v > limit {
		return -1
	}
	return v
}

// countZipRecords counts the whole records from start, stopping one past MaxEntries, and adds each record's bytes
// to dirBytes, refusing a total over maxZipDirectory before it reads on. Each read checks the call's context in r.
func countZipRecords(b *budget, r io.ReaderAt, size, start int64, dirBytes *int64) (int64, error) {
	br := bufio.NewReaderSize(io.NewSectionReader(r, start, size-start), 64<<10)
	var h [zipDirRecordLen]byte
	var n int64
	for ; n <= b.lim.MaxEntries; n++ {
		if _, err := io.ReadFull(br, h[:]); err != nil {
			return n, endOrFailure(err)
		}
		if binary.LittleEndian.Uint32(h[:]) != zipDirRecordSig {
			return n, nil
		}
		l := zipRecordLen(h[:])
		if l > maxZipRecord {
			return n, refuse(0, "a zip central directory record is over 4142 bytes")
		}
		if *dirBytes += int64(l); *dirBytes > maxZipDirectory {
			return n, refuse(0, "the zip central directory is over 64 MiB")
		}
		if _, err := br.Discard(l - zipDirRecordLen); err != nil {
			return n, endOrFailure(err)
		}
	}
	return n, nil
}

// endOrFailure is nil for the end of the input, where a record count stops, and err itself for anything else: the
// context's error or a corrupt zip, since the records are read through the pinned view over a sourceAt.
func endOrFailure(err error) error {
	if end(err) || err == io.ErrUnexpectedEOF { //nolint:errorlint // io.ReadFull's own sentinel, never wrapped
		return nil
	}
	return err
}

func zipRecordAt(r io.ReaderAt, size, p int64) (bool, error) {
	if p < 0 || size-p < zipDirRecordLen {
		return false, nil
	}
	var h [zipDirRecordLen]byte
	if err := readAt(r, h[:], p); err != nil {
		return false, err
	}
	return binary.LittleEndian.Uint32(h[:]) == zipDirRecordSig && int64(zipRecordLen(h[:])) <= size-p, nil
}

func zipRecordLen(h []byte) int {
	return zipDirRecordLen + int(binary.LittleEndian.Uint16(h[28:])) +
		int(binary.LittleEndian.Uint16(h[30:])) + int(binary.LittleEndian.Uint16(h[32:]))
}

// readAt fills p from r, a sourceAt or the pinned view over one, at off. A source shorter than its declared size is a
// corrupt zip; any other error is already the call's own.
func readAt(r io.ReaderAt, p []byte, off int64) error {
	n, err := r.ReadAt(p, off)
	switch {
	case n == len(p):
		return nil
	case err == nil || end(err):
		return corrupt(Zip)
	}
	return err
}

// pinned is a zip source over a sourceAt that keeps every byte the walk reads through it, then serves those bytes
// from memory, so archive/zip parses exactly what the walk checked however the source changes. While archive/zip
// parses, a byte from limit on that the walk did not read is refused; afterwards every other read passes through
// to the source unkept.
type pinned struct {
	r      io.ReaderAt
	ctxErr func() error // checked on every read, those served from memory included
	spans  []span       // sorted by off, disjoint
	limit  int64        // the walked central directory's start while archive/zip parses, else math.MaxInt64
	keep   bool         // the walk: reads are kept
}

type span struct {
	b   []byte
	off int64
}

func (s span) end() int64 { return s.off + int64(len(s.b)) }

func (p *pinned) ReadAt(b []byte, off int64) (int, error) {
	if err := p.ctxErr(); err != nil {
		return 0, err
	}
	n := 0
	for n < len(b) {
		pos := off + int64(n)
		i := sort.Search(len(p.spans), func(i int) bool { return p.spans[i].end() > pos })
		if i < len(p.spans) && p.spans[i].off <= pos {
			n += copy(b[n:], p.spans[i].b[pos-p.spans[i].off:])
			continue
		}
		end := len(b)
		if i < len(p.spans) && p.spans[i].off-pos < int64(end-n) { // in int64: the gap may not fit an int
			end = n + int(p.spans[i].off-pos)
		}
		m, err := p.through(i, b[n:end], pos)
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// through reads b, which no span covers, at pos from r, keeping it as the span before index i until frozen.
func (p *pinned) through(i int, b []byte, pos int64) (int, error) {
	if !p.keep && int64(len(b)) > p.limit-pos {
		return 0, errUnread
	}
	m, err := p.r.ReadAt(b, pos)
	if m > 0 && p.keep {
		p.add(i, pos, b[:m])
	}
	if m == len(b) {
		return m, nil
	}
	return m, err // the sourceAt's: io.EOF itself, the context's error or a failed source
}

// add records a copy of data, read at pos, as the span before index i, merging it with a neighbour it touches.
func (p *pinned) add(i int, pos int64, data []byte) {
	if i > 0 && p.spans[i-1].end() == pos {
		p.spans[i-1].b = append(p.spans[i-1].b, data...)
		i--
	} else {
		p.spans = slices.Insert(p.spans, i, span{off: pos, b: slices.Clone(data)})
	}
	if i+1 < len(p.spans) && p.spans[i].end() == p.spans[i+1].off {
		p.spans[i].b = append(p.spans[i].b, p.spans[i+1].b...)
		p.spans = slices.Delete(p.spans, i+1, i+2)
	}
}
