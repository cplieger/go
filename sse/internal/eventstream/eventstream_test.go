package eventstream

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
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

// blockCounter counts the wire bytes since the last blank line the parser
// passed, from what the parser has read.
type blockCounter struct {
	r       io.Reader
	maxSeen int
	since   int
	prev    byte
}

func (c *blockCounter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	for _, b := range p[:n] {
		c.since++
		blank := (b == '\n' && (c.prev == '\n' || c.prev == '\r')) || (b == '\r' && c.prev == '\r') || (b == '\n' && c.prev == 0)
		c.maxSeen = max(c.maxSeen, c.since)
		if blank {
			c.since = 0
		}
		c.prev = b
	}
	return n, err
}

func FuzzParser_bounded(f *testing.F) {
	for _, seed := range []string{
		"data: a\n\n", "retry: 15\ndata: x\r\n\r\n", ": c\rid: 7\r\r", "\uFEFFevent: e\ndata\n\n",
		"data: a\xffb\n\n", "data: x", "id: a\x00b\ndata: a\n\n",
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
