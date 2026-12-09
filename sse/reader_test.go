package sse

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"pgregory.net/rapid"
)

// readAll returns every frame r yields up to its first error.
func readAll(r io.Reader) ([]Frame, error) {
	rd := NewReader(r)
	var frames []Frame
	for {
		f, err := rd.Next()
		if err != nil {
			return frames, err
		}
		frames = append(frames, f)
	}
}

func TestReader_framingCorpus(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "framing.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []framingCase
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.InvalidUTF8 {
			continue
		}
		t.Run(row.Name, func(t *testing.T) {
			wire, err := hex.DecodeString(row.EncodedHex)
			if err != nil {
				t.Fatal(err)
			}
			frames, err := readAll(bytes.NewReader(wire))
			if !errors.Is(err, io.EOF) {
				t.Fatalf("read to the end = %v, want io.EOF", err)
			}
			want := Frame{ID: row.ID, Event: row.Event, Data: []byte(row.Decoded)}
			if len(frames) != 1 || frames[0].ID != want.ID || frames[0].Event != want.Event || !bytes.Equal(frames[0].Data, want.Data) {
				t.Errorf("frames = %+v, want [%+v]", frames, want)
			}
		})
	}
}

func TestReader_writerRoundTrip(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		names := rapid.SliceOfN(rapid.StringMatching(`[a-z]{0,8}`), 1, 6).Draw(rt, "names")
		w := newProbeWriter()
		sw, err := NewWriter(w, liveRequest(t), MaxFrameBytes)
		if err != nil {
			rt.Fatalf("NewWriter = %v", err)
		}
		var want []Frame
		for i, name := range names {
			data := rapid.StringMatching(`([a-z é]|\r\n|\r|\n){0,40}`).Draw(rt, "data"+string(rune('0'+i)))
			if err := sw.Event(name, []byte(data)); err != nil {
				rt.Fatalf("Event(%q, %q) = %v", name, data, err)
			}
			norm := strings.ReplaceAll(strings.ReplaceAll(data, "\r\n", "\n"), "\r", "\n")
			want = append(want, Frame{Event: name, Data: []byte(norm)})
		}
		wire := w.body.Bytes()
		for name, r := range map[string]io.Reader{"whole": bytes.NewReader(wire), "one_byte": iotest.OneByteReader(bytes.NewReader(wire))} {
			got, err := readAll(r)
			if !errors.Is(err, io.EOF) {
				rt.Fatalf("%s: read = %v, want io.EOF", name, err)
			}
			if len(got) != len(want) {
				rt.Fatalf("%s: %d frames, want %d", name, len(got), len(want))
			}
			for i := range want {
				if got[i].Event != want[i].Event || !bytes.Equal(got[i].Data, want[i].Data) {
					rt.Fatalf("%s: frame %d = %+v, want %+v", name, i, got[i], want[i])
				}
			}
		}
	})
}

// splitReader returns its parts one per Read, so a test can place a read
// boundary inside a terminator.
type splitReader struct{ parts []string }

func (s *splitReader) Read(p []byte) (int, error) {
	if len(s.parts) == 0 {
		return 0, io.EOF
	}
	n := copy(p, s.parts[0])
	if n == len(s.parts[0]) {
		s.parts = s.parts[1:]
	} else {
		s.parts[0] = s.parts[0][n:]
	}
	return n, nil
}

func TestReader_grammar(t *testing.T) {
	rows := []struct {
		name  string
		parts []string
		want  []Frame
	}{
		{name: "lf", parts: []string{"data: a\n\n"}, want: []Frame{{Data: []byte("a")}}},
		{name: "crlf", parts: []string{"data: a\r\n\r\n"}, want: []Frame{{Data: []byte("a")}}},
		{name: "cr", parts: []string{"data: a\r\r"}, want: []Frame{{Data: []byte("a")}}},
		{name: "crlf_split_across_reads", parts: []string{"data: a\r", "\n\r", "\ndata: b\n\n"}, want: []Frame{{Data: []byte("a")}, {Data: []byte("b")}}},
		{name: "bom", parts: []string{"\uFEFFdata: a\n\n"}, want: []Frame{{Data: []byte("a")}}},
		{name: "comment", parts: []string{": hi\ndata: a\n\n"}, want: []Frame{{Data: []byte("a")}}},
		{name: "no_colon_field", parts: []string{"data\ndata\n\n"}, want: []Frame{{Data: []byte("\n")}}},
		{name: "one_leading_space_dropped", parts: []string{"data:  a\ndata:b\n\n"}, want: []Frame{{Data: []byte(" a\nb")}}},
		{name: "unknown_field", parts: []string{"foo: bar\ndata: a\n\n"}, want: []Frame{{Data: []byte("a")}}},
		{name: "id_with_nul_ignored", parts: []string{"id: a\x00b\ndata: a\n\n"}, want: []Frame{{Data: []byte("a")}}},
		{name: "id_and_event", parts: []string{"id: 7\nevent: e\ndata: a\n\n"}, want: []Frame{{ID: "7", Event: "e", Data: []byte("a")}}},
		{name: "event_resets_at_blank", parts: []string{"event: e\n\ndata: a\n\n"}, want: []Frame{{Data: []byte("a")}}},
		{name: "id_only_mark", parts: []string{"id: 7\n\ndata: a\n\n"}, want: []Frame{{Data: []byte("a")}}},
		{name: "comment_run", parts: []string{": a\n: b\n\n"}},
		{name: "retry_only", parts: []string{"retry: 1500\n\n"}},
		{name: "retry_with_data", parts: []string{"retry: 1500\ndata: x\n\n"}, want: []Frame{{Data: []byte("x")}}},
		{name: "retry_not_digits", parts: []string{"retry: 15x0\n\nretry: -1\n\nretry:\n\n"}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			got, err := readAll(&splitReader{parts: append([]string(nil), row.parts...)})
			if !errors.Is(err, io.EOF) {
				t.Fatalf("read = %v, want io.EOF", err)
			}
			if len(got) != len(row.want) {
				t.Fatalf("frames = %+v, want %+v", got, row.want)
			}
			for i := range row.want {
				if got[i].ID != row.want[i].ID || got[i].Event != row.want[i].Event || !bytes.Equal(got[i].Data, row.want[i].Data) {
					t.Errorf("frame %d = %+v, want %+v", i, got[i], row.want[i])
				}
			}
		})
	}
}

// countingReader counts the bytes read through it.
type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// endless repeats one pattern forever.
type endless struct {
	pattern []byte
	off     int
}

func (e *endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = e.pattern[e.off]
		e.off = (e.off + 1) % len(e.pattern)
	}
	return len(p), nil
}

func TestReader_frameBound(t *testing.T) {
	over := map[string]*endless{
		"one_unterminated_line": {pattern: []byte("x")},
		"field_lines_no_blank":  {pattern: []byte("data: x\n")},
		"empty_data_lines":      {pattern: []byte("data:\n")},
	}
	for name, src := range over {
		t.Run(name, func(t *testing.T) {
			cr := &countingReader{r: src}
			_, err := NewReader(cr).Next()
			if !errors.Is(err, ErrFrameTooLarge) {
				t.Fatalf("Next = %v, want ErrFrameTooLarge", err)
			}
			if limit := MaxFrameBytes + 64<<10; cr.n > limit {
				t.Errorf("consumed %d bytes, want at most %d", cr.n, limit)
			}
		})
	}
	exact := "data: " + strings.Repeat("x", MaxFrameBytes-len("data: ")-2) + "\n\n"
	t.Run("exact_cap_dispatches", func(t *testing.T) {
		if f, err := NewReader(strings.NewReader(exact)).Next(); err != nil || len(f.Data) != MaxFrameBytes-len("data: ")-2 {
			t.Errorf("Next = %d bytes, %v, want the frame", len(f.Data), err)
		}
	})
	crlf := "data: " + strings.Repeat("x", MaxFrameBytes-len("data: ")-4) + "\r\n\r"
	t.Run("exact_cap_crlf_split_at_the_cap", func(t *testing.T) {
		f, err := NewReader(&splitReader{parts: []string{crlf, "\n"}}).Next()
		if err != nil || len(f.Data) != MaxFrameBytes-len("data: ")-4 {
			t.Errorf("Next = %d bytes, %v, want the frame", len(f.Data), err)
		}
	})
	t.Run("one_byte_over", func(t *testing.T) {
		if _, err := NewReader(strings.NewReader("x" + exact)).Next(); !errors.Is(err, ErrFrameTooLarge) {
			t.Errorf("Next = %v, want ErrFrameTooLarge", err)
		}
		if _, err := NewReader(&splitReader{parts: []string{"x" + crlf, "\n"}}).Next(); !errors.Is(err, ErrFrameTooLarge) {
			t.Errorf("split CRLF one over: Next = %v, want ErrFrameTooLarge", err)
		}
	})
	t.Run("blank_lines_reset_the_count", func(t *testing.T) {
		var b strings.Builder
		for b.Len() < MaxFrameBytes {
			b.WriteString(": c\n\nid: 7\n\n")
		}
		b.WriteString("data: a\n\n")
		if f, err := NewReader(strings.NewReader(b.String())).Next(); err != nil || string(f.Data) != "a" {
			t.Errorf("Next = %q, %v, want the data frame", f.Data, err)
		}
	})
}

func TestReader_refusals(t *testing.T) {
	errX := errors.New("read failed")
	rows := []struct {
		name string
		r    io.Reader
		want error
	}{
		{name: "invalid_utf8_data", r: strings.NewReader("data: a\xffb\n\n"), want: ErrInvalidUTF8},
		{name: "invalid_utf8_comment", r: strings.NewReader(": a\xffb\n\ndata: a\n\n"), want: ErrInvalidUTF8},
		{name: "eof_after_field_line", r: strings.NewReader("data: x\n"), want: io.ErrUnexpectedEOF},
		{name: "eof_mid_line", r: strings.NewReader("data: x"), want: io.ErrUnexpectedEOF},
		{name: "eof_after_comment", r: strings.NewReader(": c\n"), want: io.ErrUnexpectedEOF},
		{name: "eof_after_id", r: strings.NewReader("id: 7\n"), want: io.ErrUnexpectedEOF},
		{name: "eof_after_retry", r: strings.NewReader("retry: 9\n"), want: io.ErrUnexpectedEOF},
		{name: "empty", r: strings.NewReader(""), want: io.EOF},
		{name: "reader_error", r: iotest.ErrReader(errX), want: errX},
		{name: "too_large", r: &endless{pattern: []byte("x")}, want: ErrFrameTooLarge},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			rd := NewReader(row.r)
			_, first := rd.Next()
			if !errors.Is(first, row.want) {
				t.Fatalf("Next = %v, want %v", first, row.want)
			}
			if _, second := rd.Next(); second != first {
				t.Errorf("second Next = %v, want the latched %v", second, first)
			}
		})
	}
	t.Run("frame_then_eof", func(t *testing.T) {
		rd := NewReader(strings.NewReader("data: x\n\n"))
		if f, err := rd.Next(); err != nil || string(f.Data) != "x" {
			t.Fatalf("Next = %q, %v, want x", f.Data, err)
		}
		if _, err := rd.Next(); !errors.Is(err, io.EOF) {
			t.Errorf("Next after the frame = %v, want io.EOF", err)
		}
	})
}
