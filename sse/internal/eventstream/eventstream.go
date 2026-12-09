// Package eventstream is the one WHATWG event-stream parser behind sse.Reader
// and the ssetest readers. It holds at most MaxFrameBytes of one block plus
// its fixed read buffer, refuses a line that is not valid UTF-8, and latches
// its first error.
package eventstream

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"
)

// MaxFrameBytes is the largest block, counted from the previous blank line
// through its own, terminators included.
const MaxFrameBytes = 1 << 20

// readBufferBytes is the fixed read buffer; bytes of a line that outgrow it
// move into the block's own storage, which the block bound caps.
const readBufferBytes = 64 << 10

// maxEmptyReads matches bufio's guard against a reader that answers 0, nil
// forever.
const maxEmptyReads = 100

var (
	// ErrFrameTooLarge is the sentinel sse exports under the same name.
	ErrFrameTooLarge = errors.New("sse: frame exceeds MaxFrameBytes")
	// ErrInvalidUTF8 is the sentinel sse exports under the same name.
	ErrInvalidUTF8 = errors.New("sse: data is not valid UTF-8")
)

var bom = []byte("\uFEFF")

// Block is one block that dispatched something: a data frame, a retry: field,
// or both. ID and Event are the block's own fields ("" when absent), Data its
// data: lines joined by LF, owned by the caller. Retry is a retry: value of
// ASCII digits, "" when the block had none.
type Block struct {
	ID      string
	Event   string
	Retry   string
	Data    []byte
	HasData bool
}

// Parser reads blocks off one stream. Not safe for concurrent use.
type Parser struct {
	r         io.Reader
	err       error // latched answer
	rerr      error // the reader's error, answered once the buffer is spent
	id, event string
	retry     string
	buf       []byte
	// hold is the block's storage: the joined data in hold[:dataLen], then
	// the bytes of a line that spans reads.
	hold       []byte
	start, end int
	dataLen    int
	blockBytes int
	haveData   bool
	started    bool
	// skipLF: a blank line ended on a CR at the end of a read, so an LF
	// opening the next read is that CR's.
	skipLF bool
}

// New returns a Parser over r.
func New(r io.Reader) *Parser {
	return &Parser{r: r, buf: make([]byte, readBufferBytes)}
}

// Next returns the next block that dispatches something. Its errors latch:
// ErrFrameTooLarge, ErrInvalidUTF8, io.ErrUnexpectedEOF for EOF inside a
// block, io.EOF at a block boundary, or r's own error.
func (p *Parser) Next() (Block, error) {
	if p.err != nil {
		return Block{}, p.err
	}
	for {
		line, spanning, err := p.readLine()
		if err == nil {
			var b Block
			var ok bool
			if b, ok, err = p.processLine(line, spanning); ok {
				return b, nil
			}
		}
		if err != nil {
			p.err = err
			p.hold, p.id, p.event, p.retry = nil, "", "", ""
			return Block{}, err
		}
	}
}

// held is the decoded storage the parser holds, for the bound's tests.
func (p *Parser) held() int {
	return cap(p.hold) + len(p.id) + len(p.event) + len(p.retry)
}

// readLine returns the next line without its terminator. spanning reports
// that the line sits in hold after the joined data, not in the read buffer.
func (p *Parser) readLine() (line []byte, spanning bool, err error) {
	lineStart := len(p.hold)
	for {
		p.dropSkippedLF()
		win := p.buf[p.start:p.end]
		if i, term := p.terminator(win, spanning); term > 0 {
			if err := p.count(i + term); err != nil {
				return nil, false, err
			}
			p.start += i + term
			if !spanning {
				return win[:i], false, nil
			}
			p.hold = p.appendHold(p.hold, win[:i])
			return p.hold[lineStart:], true, nil
		}
		if err := p.spill(win); err != nil {
			return nil, false, err
		}
		spanning = len(p.hold) > lineStart
		if p.rerr != nil {
			return nil, false, p.endErr()
		}
		p.fill()
	}
}

// dropSkippedLF drops an LF opening the window that belongs to the CR a blank
// line already dispatched on.
func (p *Parser) dropSkippedLF() {
	if !p.skipLF || p.start == p.end {
		return
	}
	p.skipLF = false
	if p.buf[p.start] == '\n' {
		p.start++
	}
}

// terminator finds the first line terminator in win, or term 0. A CR that
// ends the window waits for the next read, which can hold its LF; once the
// reader has failed it is a terminator alone. A CR ending a blank line
// dispatches at once when its LF would still fit the block, so a live
// stream's block is not held for the next read; that LF is then skipped.
func (p *Parser) terminator(win []byte, spanning bool) (i, term int) {
	i = bytes.IndexAny(win, "\r\n")
	switch {
	case i < 0:
		return 0, 0
	case win[i] == '\n':
		return i, 1
	case i+1 < len(win) && win[i+1] == '\n':
		return i, 2
	case i+1 < len(win) || p.rerr != nil:
		return i, 1
	case i == 0 && !spanning && p.blockBytes+2 <= MaxFrameBytes:
		p.skipLF = true
		return i, 1
	}
	return 0, 0
}

// spill moves an unterminated window into hold, all but a trailing CR, which
// is counted against the bound before its LF arrives.
func (p *Parser) spill(win []byte) error {
	n := len(win)
	if n > 0 && win[n-1] == '\r' {
		n--
		if p.blockBytes+n+1 > MaxFrameBytes {
			return tooLarge()
		}
	}
	if n == 0 {
		return nil
	}
	if err := p.count(n); err != nil {
		return err
	}
	p.hold = p.appendHold(p.hold, win[:n])
	p.start += n
	return nil
}

// endErr is the answer once the reader failed with nothing left to parse.
func (p *Parser) endErr() error {
	if !errors.Is(p.rerr, io.EOF) {
		return p.rerr
	}
	if p.blockBytes > 0 {
		return io.ErrUnexpectedEOF
	}
	return io.EOF
}

// fill moves the unread window to the buffer's front and reads once; a read
// error is kept for when the window is spent.
func (p *Parser) fill() {
	if p.start > 0 {
		p.end = copy(p.buf, p.buf[p.start:p.end])
		p.start = 0
	}
	for range maxEmptyReads {
		n, err := p.r.Read(p.buf[p.end:])
		p.end += n
		if err != nil {
			p.rerr = err
			return
		}
		if n > 0 {
			return
		}
	}
	p.rerr = io.ErrNoProgress
}

func (p *Parser) count(n int) error {
	p.blockBytes += n
	if p.blockBytes > MaxFrameBytes {
		return tooLarge()
	}
	return nil
}

func tooLarge() error {
	return fmt.Errorf("%w: a block passed the %d-byte cap", ErrFrameTooLarge, MaxFrameBytes)
}

// appendHold appends to hold, growing it at most to what the block bound
// leaves beside the block's other fields, so held never passes MaxFrameBytes.
func (p *Parser) appendHold(hold, b []byte) []byte {
	need := len(hold) + len(b)
	if need > cap(hold) {
		limit := MaxFrameBytes - len(p.id) - len(p.event) - len(p.retry)
		grown := make([]byte, len(hold), max(need, min(2*cap(hold), limit)))
		copy(grown, hold)
		hold = grown
	}
	return append(hold, b...)
}

// processLine applies one line; ok reports a dispatched block.
func (p *Parser) processLine(line []byte, spanning bool) (Block, bool, error) {
	if !p.started {
		p.started = true
		line = bytes.TrimPrefix(line, bom)
	}
	if !utf8.Valid(line) {
		return Block{}, false, fmt.Errorf("%w: a line of the stream", ErrInvalidUTF8)
	}
	if len(line) == 0 {
		b, ok := p.dispatch()
		return b, ok, nil
	}
	defer p.dropLine()
	if line[0] == ':' {
		return Block{}, false, nil
	}
	field, value := line, []byte(nil)
	if i := bytes.IndexByte(line, ':'); i >= 0 {
		field, value = line[:i], line[i+1:]
		value = bytes.TrimPrefix(value, []byte(" "))
	}
	switch string(field) {
	case "data":
		p.appendData(value, spanning)
	case "event":
		p.event = string(value)
	case "id":
		if bytes.IndexByte(value, 0) < 0 {
			p.id = string(value)
		}
	case "retry":
		if len(value) > 0 && allDigits(value) {
			p.retry = string(value)
		}
	}
	return Block{}, false, nil
}

// dropLine drops the line from hold and gives back capacity a later id,
// event or retry field took from the bound. It shrinks to halfway between the
// data and the bound, so a run of ever longer fields copies the data a
// logarithmic number of times, not once per line.
func (p *Parser) dropLine() {
	p.hold = p.hold[:p.dataLen]
	if limit := MaxFrameBytes - len(p.id) - len(p.event) - len(p.retry); cap(p.hold) > limit {
		p.hold = append(make([]byte, 0, p.dataLen+(limit-p.dataLen)/2), p.hold...)
	}
}

// appendData joins value onto the block's data with LF. A spanning value
// already sits in hold past dataLen, behind at least its "data" field name,
// so it moves left in place.
func (p *Parser) appendData(value []byte, spanning bool) {
	if !spanning {
		if p.haveData {
			p.hold = p.appendHold(p.hold, []byte{'\n'})
		}
		p.hold = p.appendHold(p.hold, value)
		p.dataLen = len(p.hold)
		p.haveData = true
		return
	}
	dst := p.dataLen
	if p.haveData {
		p.hold[dst] = '\n'
		dst++
	}
	p.dataLen = dst + copy(p.hold[dst:], value)
	p.haveData = true
}

func (p *Parser) dispatch() (Block, bool) {
	b := Block{ID: p.id, Event: p.event, Retry: p.retry, HasData: p.haveData}
	if p.haveData {
		b.Data = p.hold[:p.dataLen:p.dataLen]
	}
	p.hold, p.id, p.event, p.retry = nil, "", "", ""
	p.dataLen, p.blockBytes, p.haveData = 0, 0, false
	return b, b.HasData || b.Retry != ""
}

func allDigits(b []byte) bool {
	for _, c := range b {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
