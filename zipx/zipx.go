// Package zipx opens a ZIP file from a stranger without letting its list of entries
// fill the memory.
//
// [zip.NewReader] reads the whole list before it returns, and an entry takes 46 bytes
// in the file and several hundred in memory. [NewReader] stops it at the number of
// entries the caller allows, and gives Go's own reader back.
package zipx

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

var (
	// ErrTooMany is the refusal of an archive that lists more entries than allowed, or
	// whose list is longer than that many entries need.
	ErrTooMany = errors.New("zipx: the archive lists more than allowed")
	// ErrDamaged is the refusal of an archive that is cut off, whose list cannot be
	// read, or that holds another number of entries than it says.
	ErrDamaged = errors.New("zipx: the archive is damaged")
)

// The list may hold entryBytes for each entry allowed, for its names and notes as well,
// and listBytes in any case. An entry of an ordinary archive takes 100 to 200.
const (
	entryBytes = 512
	listBytes  = 1 << 20
)

const (
	fileSig  = "PK\x03\x04"
	entrySig = "PK\x01\x02"
	endSig   = "PK\x05\x06"
	end64Sig = "PK\x06\x06"
)

// NewReader is [zip.NewReader] for an archive of size bytes with at most maxEntries
// entries, files and folders together. It answers [zip.ErrFormat] for what is no ZIP
// file at all, and [ErrDamaged] or [ErrTooMany] for one it refuses, neither of which
// is zip.ErrFormat. An error of r comes back as it is. What an entry unpacks to is not
// limited: set a limit where you read it.
func NewReader(r io.ReaderAt, size int64, maxEntries int) (*zip.Reader, error) {
	if maxEntries < 1 {
		return nil, fmt.Errorf("zipx: maxEntries is %d, want 1 or more", maxEntries)
	}
	w := &watched{r: r, size: size, maxEntries: maxEntries, next: -1}
	w.maxListed = listBytes + min(int64(maxEntries), 1<<40)*entryBytes
	zr, err := zip.NewReader(w, size)
	noZIP := zr == nil && w.err == nil && errors.Is(err, zip.ErrFormat) && !w.isZIP()
	switch {
	case w.err != nil:
		return nil, w.err
	case noZIP:
		return nil, zip.ErrFormat
	case zr == nil:
		return nil, fmt.Errorf("%w: %v", ErrDamaged, err) //nolint:errorlint // it must not be zip.ErrFormat
	case len(zr.File) > maxEntries: // of a list so short that it was not followed
		return nil, ErrTooMany
	}
	w.opened = true
	return zr, err
}

// watched is the archive as Go's reader sees it. While that reader reads the list,
// watched follows it entry by entry, from wherever it begins, and ends it in time.
type watched struct {
	r          io.ReaderAt
	err        error // the refusal, or an error of r
	size       int64
	maxEntries int
	maxListed  int64
	hasEnd     bool
	opened     bool

	// One run of reads, each of which begins where the one before ended. It ends with
	// the first thing that is no entry: Go looks at a wrong place first where bytes
	// stand in front of the archive, and can go on right behind it.
	next    int64
	entries int
	listed  int64    // their bytes
	skip    int      // what is left of the last one's name and notes
	head    [46]byte // the beginning of the next one
	have    int      // how much of it
	over    bool     // something else than an entry has come
}

func (w *watched) ReadAt(p []byte, off int64) (int, error) {
	if w.opened {
		return w.r.ReadAt(p, off)
	}
	if w.err != nil {
		return 0, w.err
	}
	if off < 0 || off > w.size-int64(len(p)) {
		return 0, io.ErrUnexpectedEOF // the archive points outside itself
	}
	n, err := w.r.ReadAt(p, off)
	if n < len(p) {
		if w.err = err; err == nil || err == io.EOF { //nolint:errorlint // io.ReaderAt answers the bare value
			w.err = io.ErrUnexpectedEOF // the file is shorter than size
		}
		return n, w.err
	}
	w.look(p, off)
	if w.err != nil {
		return 0, w.err // Go would go on reading what it got beside an error
	}
	return n, nil
}

func (w *watched) look(p []byte, off int64) {
	// Go makes room for as many entries as the 64-bit end record names.
	if len(p) >= 40 && string(p[:4]) == end64Sig && binary.LittleEndian.Uint64(p[32:]) > uint64(w.maxEntries) { //nolint:gosec // it is 1 or more
		w.err = ErrTooMany
		return
	}
	if off+int64(len(p)) == w.size {
		w.hasEnd = w.hasEnd || bytes.Contains(p, []byte(endSig))
		if w.next < 0 || w.next == w.size {
			// Go looks for the end of the archive. What stands there can be entries of an
			// archive inside this one.
			w.next = w.size
			return
		}
	}
	if off != w.next || w.over {
		w.entries, w.listed, w.skip, w.have, w.over = 0, 0, 0, 0, false
	}
	w.next = off + int64(len(p))
	for len(p) > 0 && !w.over && w.err == nil {
		if w.skip > 0 {
			n := min(w.skip, len(p))
			w.skip, p = w.skip-n, p[n:]
			continue
		}
		n := copy(w.head[w.have:], p)
		w.have, p = w.have+n, p[n:]
		if w.have == len(w.head) {
			w.entry()
		}
	}
}

// entry counts the entry that begins with head.
func (w *watched) entry() {
	w.have = 0
	if string(w.head[:4]) != entrySig {
		w.over = true
		return
	}
	for _, at := range []int{28, 30, 32} { // the lengths of its name, extra field and comment
		w.skip += int(binary.LittleEndian.Uint16(w.head[at:]))
	}
	w.entries++
	w.listed += int64(len(w.head) + w.skip)
	if w.entries > w.maxEntries || w.listed > w.maxListed {
		w.err = ErrTooMany
	}
}

// isZIP reports whether the file has the end of a ZIP file, or its beginning.
func (w *watched) isZIP() bool {
	if w.hasEnd {
		return true
	}
	begin := make([]byte, len(fileSig))
	n, err := w.r.ReadAt(begin, 0)
	if err != nil && err != io.EOF { //nolint:errorlint // io.ReaderAt answers the bare value
		w.err = err
	}
	return string(begin[:n]) == fileSig
}
