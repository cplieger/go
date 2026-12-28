package rar

import (
	"bytes"
	"encoding/binary"
	"io"
)

// source is the RAR as rardecode reads it. rardecode takes an input that ends too early for the end of the archive in
// some places, so its end is an error here. RAR 5 always has a closing block, and rardecode stops at it without asking
// for more. Before RAR 5 an archive may end behind its last file: there the end is an end only between two blocks.
type source struct {
	r      io.Reader
	blocks blocks
}

func (s *source) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	s.blocks.read(p[:n])
	if err == io.EOF && !s.blocks.between() { //nolint:errorlint // os.File answers the sentinel itself
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// The signatures, which may stand behind a program that unpacks the archive.
var (
	sig4 = []byte("Rar!\x1a\x07\x00")
	sig5 = []byte("Rar!\x1a\x07\x01\x00")
)

// blocks follows the blocks of a RAR from before RAR 5 through the bytes read: each names its own length and that of
// the data behind it.
type blocks struct {
	head  []byte // the bytes not judged yet
	skip  int64  // what is left of the current block
	begun bool   // the signature was read
	lost  bool   // RAR 5, or a block that cannot be
}

// Bits of a block's flags, and the lengths of its header's fixed parts.
const (
	hasData   = 0x8000
	largeData = 0x0100 // a file block's sizes have upper halves
	kindFile  = 0x74
	kindOther = 0x7a // a service block, laid out as a file block
	headLen   = 7
	largeLen  = 36
)

func (b *blocks) between() bool { return b.begun && !b.lost && b.skip == 0 && len(b.head) == 0 }

func (b *blocks) read(p []byte) {
	for len(p) > 0 && !b.lost {
		if b.skip > 0 {
			n := min(b.skip, int64(len(p)))
			b.skip, p = b.skip-n, p[n:]
			continue
		}
		b.head = append(b.head, p...)
		if !b.begun {
			b.begin()
		}
		p = nil
		if b.begun && !b.lost {
			p = b.next()
		}
	}
}

// begin looks for the signature and keeps what may be its first half.
func (b *blocks) begin() {
	if i := bytes.Index(b.head, sig4); i >= 0 {
		b.begun, b.head = true, b.head[i+len(sig4):]
		return
	}
	if bytes.Contains(b.head, sig5) {
		b.lost = true
		return
	}
	b.head = b.head[max(0, len(b.head)-len(sig5)+1):]
}

// next judges the block that head begins with and returns what follows its header's bytes in head; nil asks for more.
func (b *blocks) next() []byte {
	if len(b.head) < headLen {
		return nil
	}
	flags, size := binary.LittleEndian.Uint16(b.head[3:]), int64(binary.LittleEndian.Uint16(b.head[5:]))
	need, large := headLen, false
	if flags&hasData != 0 {
		need = headLen + 4
		if kind := b.head[2]; flags&largeData != 0 && (kind == kindFile || kind == kindOther) {
			need, large = largeLen, true
		}
	}
	if size < int64(need) {
		b.lost = true
		return nil
	}
	if len(b.head) < need {
		return nil
	}
	if flags&hasData != 0 {
		size += int64(binary.LittleEndian.Uint32(b.head[headLen:]))
	}
	if large {
		size += int64(binary.LittleEndian.Uint32(b.head[largeLen-4:])) << 32
	}
	rest := b.head
	b.head, b.skip = nil, size
	b.lost = size < 0
	return rest
}
