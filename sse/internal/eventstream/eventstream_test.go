package eventstream

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// watched reports, after every Read, the most the parser held.
type watched struct {
	r    io.Reader
	p    *Parser
	peak int
}

func (w *watched) Read(b []byte) (int, error) {
	w.peak = max(w.peak, w.p.held())
	return w.r.Read(b)
}

func parseWatched(r io.Reader) (*watched, []Block, error) {
	w := &watched{r: r}
	w.p = New(w)
	var blocks []Block
	for {
		b, err := w.p.Next()
		w.peak = max(w.peak, w.p.held())
		if err != nil {
			return w, blocks, err
		}
		blocks = append(blocks, b)
	}
}

type repeat struct {
	pattern []byte
	off     int
}

func (e *repeat) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = e.pattern[e.off]
		e.off = (e.off + 1) % len(e.pattern)
	}
	return len(p), nil
}

func TestParser_heldStaysWithinTheBound(t *testing.T) {
	over := map[string][]byte{
		"one_unterminated_line": []byte("x"),
		"short_field_lines":     []byte("data: x\n"),
		"empty_data_lines":      []byte("data:\n"),
		"long_event_lines":      []byte("event: " + strings.Repeat("e", 70<<10) + "\n"),
	}
	for name, pattern := range over {
		t.Run(name, func(t *testing.T) {
			w, _, err := parseWatched(&repeat{pattern: pattern})
			if !errors.Is(err, ErrFrameTooLarge) {
				t.Fatalf("Next = %v, want ErrFrameTooLarge", err)
			}
			if w.peak > MaxFrameBytes {
				t.Errorf("held %d bytes, want at most %d", w.peak, MaxFrameBytes)
			}
		})
	}
	t.Run("exact_cap_of_spanning_data", func(t *testing.T) {
		exact := "data: " + strings.Repeat("x", MaxFrameBytes-len("data: ")-2) + "\n\n"
		w, blocks, err := parseWatched(strings.NewReader(exact))
		if !errors.Is(err, io.EOF) || len(blocks) != 1 {
			t.Fatalf("blocks %d, err %v, want one block then io.EOF", len(blocks), err)
		}
		if w.peak > MaxFrameBytes {
			t.Errorf("held %d bytes, want at most %d", w.peak, MaxFrameBytes)
		}
	})
	t.Run("id_beside_spanning_data", func(t *testing.T) {
		half := MaxFrameBytes / 2
		in := "id: " + strings.Repeat("i", half) + "\ndata: " + strings.Repeat("x", MaxFrameBytes-half-len("id: \ndata: \n\n")) + "\n\n"
		w, blocks, err := parseWatched(strings.NewReader(in))
		if !errors.Is(err, io.EOF) || len(blocks) != 1 {
			t.Fatalf("blocks %d, err %v, want one block then io.EOF", len(blocks), err)
		}
		if w.peak > MaxFrameBytes {
			t.Errorf("held %d bytes, want at most %d", w.peak, MaxFrameBytes)
		}
	})
}

// lines hands the parser one line per Read and records hold's capacity at
// each, so a test counts the reallocations between lines.
type lines struct {
	rest []string
	p    *Parser
	caps []int
}

func (l *lines) Read(b []byte) (int, error) {
	if c := cap(l.p.hold); len(l.caps) == 0 || l.caps[len(l.caps)-1] != c {
		l.caps = append(l.caps, c)
	}
	if len(l.rest) == 0 {
		return 0, io.EOF
	}
	n := copy(b, l.rest[0])
	if l.rest[0] = l.rest[0][n:]; l.rest[0] == "" {
		l.rest = l.rest[1:]
	}
	return n, nil
}

func TestParser_growingFieldsReallocateRarely(t *testing.T) {
	in := []string{"data: " + strings.Repeat("x", 600<<10) + "\n"}
	for i := 1; i <= 900; i++ {
		in = append(in, "event: "+strings.Repeat("e", i)+"\n")
	}
	l := &lines{rest: append(in, "\n")}
	l.p = New(l)
	if _, err := l.p.Next(); err != nil {
		t.Fatalf("Next = %v, want the block", err)
	}
	if len(l.caps) > 40 {
		t.Errorf("hold's capacity changed %d times over 900 growing event lines, want at most 40", len(l.caps))
	}
}

func TestParser_crBlankLineAtTheEndOfARead(t *testing.T) {
	t.Run("dispatches without waiting for the next read", func(t *testing.T) {
		r, w := io.Pipe()
		defer w.Close()
		go func() { _, _ = w.Write([]byte("data: a\r\r")) }()
		got := make(chan error, 1)
		go func() {
			_, err := New(r).Next()
			got <- err
		}()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case err := <-got:
			if err != nil {
				t.Errorf("Next = %v, want the block", err)
			}
		case <-timer.C:
			t.Fatal("Next waited for more input after a complete block")
		}
	})
	t.Run("its LF counts toward no block", func(t *testing.T) {
		block := "data: " + strings.Repeat("x", MaxFrameBytes-len("data: ")-4) + "\r\n\r\n"
		var parts []io.Reader
		for range 2 {
			parts = append(parts, strings.NewReader(block[:len(block)-1]), strings.NewReader(block[len(block)-1:]))
		}
		_, blocks, err := parseWatched(io.MultiReader(parts...))
		if !errors.Is(err, io.EOF) || len(blocks) != 2 {
			t.Errorf("blocks %d, err %v, want two blocks of MaxFrameBytes then io.EOF", len(blocks), err)
		}
	})
	t.Run("over the bound with its LF it waits for the LF", func(t *testing.T) {
		line := "data: " + strings.Repeat("x", MaxFrameBytes-len("data: ")-2) + "\n"
		_, blocks, err := parseWatched(io.MultiReader(strings.NewReader(line+"\r"), strings.NewReader("\n")))
		if !errors.Is(err, ErrFrameTooLarge) {
			t.Errorf("blocks %d, err %v, want ErrFrameTooLarge", len(blocks), err)
		}
	})
}

// blockCounter counts the wire bytes since the last blank line the parser
// passed, from what the parser has read. A CRLF is one line terminator
// (https://html.spec.whatwg.org/multipage/server-sent-events.html#parsing-an-event-stream).
type blockCounter struct {
	r         io.Reader
	maxSeen   int
	since     int
	pendingCR bool
	lineBytes int
}

func (c *blockCounter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	for _, b := range p[:n] {
		if c.pendingCR && b == '\n' {
			c.pendingCR = false
			// The LF is a wire byte of its line, unless that line was the
			// blank one ending the block.
			if c.since > 0 {
				c.since++
				c.maxSeen = max(c.maxSeen, c.since)
			}
			continue
		}
		c.pendingCR = b == '\r'
		c.since++
		c.maxSeen = max(c.maxSeen, c.since)
		if b != '\r' && b != '\n' {
			c.lineBytes++
			continue
		}
		if c.lineBytes == 0 {
			c.since = 0
		}
		c.lineBytes = 0
	}
	return n, err
}

func FuzzParser_bounded(f *testing.F) {
	for _, seed := range []string{
		"data: a\n\n", "retry: 15\ndata: x\r\n\r\n", ": c\rid: 7\r\r", "\uFEFFevent: e\ndata\n\n",
		"data: a\xffb\n\n", "data: x", "id: a\x00b\ndata: a\n\n",
		strings.Repeat("data: "+strings.Repeat("x", 1024)+"\r\n", MaxFrameBytes/1024+2) + "\r\n",
		strings.Repeat("data: a\r\nid: 1\n\revent: e\rdata: b\r\r", 512),
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		c := &blockCounter{r: bytes.NewReader(in)}
		w := &watched{r: c}
		w.p = New(w)
		for range len(in) + 1 {
			b, err := w.p.Next()
			w.peak = max(w.peak, w.p.held())
			if err != nil {
				break
			}
			if !utf8.ValidString(b.ID) || !utf8.ValidString(b.Event) || !utf8.Valid(b.Data) {
				t.Fatalf("block %+v is not valid UTF-8", b)
			}
		}
		if w.peak > MaxFrameBytes {
			t.Errorf("held %d bytes, want at most %d", w.peak, MaxFrameBytes)
		}
		if c.maxSeen > MaxFrameBytes+readBufferBytes {
			t.Errorf("read %d wire bytes of one block, want at most %d", c.maxSeen, MaxFrameBytes+readBufferBytes)
		}
	})
}

// held is the decoded storage p holds, which the bound's tests watch.
func (p *Parser) held() int {
	return cap(p.hold) + len(p.id) + len(p.event) + len(p.retry)
}
