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
	// ErrDamaged is the refusal of an archive whose list cannot be read, or holds
	// another number of entries than the archive says.
	ErrDamaged = errors.New("zipx: the list of the archive is damaged")
)

// The list may hold entryBytes for each entry allowed, for its names and notes as well,
// and listBytes in any case. An entry of an ordinary archive takes 100 to 200.
const (
	entryBytes = 512
	listBytes  = 1 << 20
)

const (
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
	w := &watched{r: r, size: size, maxEntries: maxEntries}
	zr, err := zip.NewReader(w, size)
	switch {
	case w.err != nil:
		return nil, w.err
	case zr == nil && errors.Is(err, zip.ErrFormat) && !w.isZIP:
		return nil, zip.ErrFormat
	case zr == nil:
		return nil, fmt.Errorf("%w: %v", ErrDamaged, err) //nolint:errorlint // it must not be zip.ErrFormat
	case len(zr.File) > maxEntries:
		return nil, ErrTooMany
	}
	w.opened = true
	return zr, err
}

// watched is the archive as Go's reader sees it. While that reader reads the list it
// counts the entries that go by, so it need not know where the list begins.
type watched struct {
	r          io.ReaderAt
	err        error // the refusal, or an error of r
	size       int64
	maxEntries int
	entries    int
	bytes      int64
	next       int64   // where the last read of the list ended
	tail       [3]byte // its last bytes, since an entry can begin across two reads
	isZIP      bool
	opened     bool
}

func (w *watched) ReadAt(p []byte, off int64) (int, error) {
	if w.opened {
		return w.r.ReadAt(p, off)
	}
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.r.ReadAt(p, off)
	if err != nil && err != io.EOF { //nolint:errorlint // io.ReaderAt answers the bare value
		w.err = err
		return n, err
	}
	if w.look(p[:n], off) {
		w.err = ErrTooMany
		return 0, w.err
	}
	return n, err
}

// look reports whether the archive is to be refused for what was read at off.
func (w *watched) look(p []byte, off int64) bool {
	if off+int64(len(p)) == w.size {
		// Go looks for the end record in the last bytes, which can hold entries too: it
		// reads those again from where the list begins.
		w.isZIP = w.isZIP || bytes.Contains(p, []byte(endSig))
		return false
	}
	// Go makes room for as many entries as the 64-bit end record names.
	if len(p) >= 40 && string(p[:4]) == end64Sig && binary.LittleEndian.Uint64(p[32:]) > uint64(w.maxEntries) { //nolint:gosec // it is 1 or more
		return true
	}
	if off == w.next {
		w.entries += bytes.Count(append(w.tail[:], p[:min(len(p), 3)]...), []byte(entrySig))
	}
	w.entries += bytes.Count(p, []byte(entrySig))
	w.bytes += int64(len(p))
	w.next = off + int64(len(p))
	copy(w.tail[:], p[max(0, len(p)-3):])
	// The first entry is read twice where the archive has bytes in front of it.
	return w.entries-1 > w.maxEntries || (w.bytes-listBytes)/entryBytes > int64(w.maxEntries)
}
