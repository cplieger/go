package ssetest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/sse/v3"
)

// testClient has no timeout because it reads streams; every request carries
// the test's context.
var testClient = &http.Client{}

// logBuffer collects slog output from stream goroutines that may still be
// logging when the test reads it.
type logBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func captureLog() (*slog.Logger, *logBuffer) {
	buf := &logBuffer{}
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})), buf
}

func mustHub(t *testing.T, opts ...sse.Option) *sse.Hub {
	t.Helper()
	h, err := sse.New(opts...)
	if err != nil {
		t.Fatalf("Setup: sse.New: %v", err)
	}
	h.Position(sse.All())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = h.Shutdown(ctx)
	})
	return h
}

// get opens a stream with the given headers. The caller closes the body.
func get(t *testing.T, url string, header http.Header) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := testClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestReadFrames_parsesEncoderOutput(t *testing.T) {
	h := mustHub(t, sse.WithReplay(8), sse.WithReplayTTL(10*time.Minute))
	if err := h.Publish(sse.Event{Data: []byte("line one\r\nline two\nline three")}); err != nil {
		t.Fatal(err)
	}
	if err := h.Publish(sse.Event{Name: "named", Data: []byte(`{"n":2}`)}); err != nil {
		t.Fatal(err)
	}
	epoch := h.Position(sse.All()).Epoch
	url := Serve(t, h, sse.All())
	resp := get(t, url, http.Header{"Last-Event-ID": {epoch + ":0"}})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	frames, err := ReadFrames(resp.Body, 4)
	if err != nil {
		t.Fatalf("ReadFrames = %v, want nil; frames so far %+v", err, frames)
	}
	want := []Frame{
		{Event: RetryEvent, Data: "1500"},
		{Event: "sse:hello"},
		{ID: epoch + ":1", Data: "line one\nline two\nline three"},
		{ID: epoch + ":2", Event: "named", Data: `{"n":2}`},
	}
	for i, w := range want {
		got := frames[i]
		if w.Event == "sse:hello" {
			var hello sse.Hello
			if err := json.Unmarshal([]byte(got.Data), &hello); err != nil || hello.Epoch != epoch || !hello.Resumed {
				t.Errorf("frame %d = %+v, want a resumed hello for %s (decode error %v)", i, got, epoch, err)
			}
			continue
		}
		if got != w {
			t.Errorf("frame %d = %+v, want %+v", i, got, w)
		}
	}
}

func TestReadFrames_skipsCommentsAndEmptyDispatch(t *testing.T) {
	input := ": keepalive\n\n\n\nevent: ping\n\ndata: a\ndata:b\n\n"
	frames, err := ReadFrames(strings.NewReader(input), 0)
	if err != nil {
		t.Fatalf("ReadFrames = %v, want nil", err)
	}
	want := []Frame{{Data: "a\nb"}}
	if len(frames) != len(want) || frames[0] != want[0] {
		t.Errorf("ReadFrames(%q) = %+v, want %+v (comments, blank lines and a data-less event dispatch nothing)", input, frames, want)
	}
	if _, err := ReadFrames(strings.NewReader("data: a\n\n"), 2); err == nil {
		t.Error("ReadFrames asked for 2 frames of a 1-frame stream = nil error, want io.ErrUnexpectedEOF")
	}
}

// chunkReader delivers its payload in fixed-size reads, so a test can put a
// stream's frames in one read or in separate ones deterministically.
type chunkReader struct {
	s    string
	i    int
	size int
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if c.i >= len(c.s) {
		return 0, io.EOF
	}
	n := copy(p, c.s[c.i:min(c.i+c.size, len(c.s))])
	c.i += n
	return n, nil
}

func TestFrameReader_readsAreIndependentOfChunking(t *testing.T) {
	const stream = "retry: 1500\n\nevent: sse:hello\ndata: {\"epoch\":\"a\"}\n\ndata: {\"type\":\"connected\"}\n\nid: a:1\nevent: notify\ndata: third\n\n"
	want := []Frame{
		{Event: RetryEvent, Data: "1500"},
		{Event: "sse:hello", Data: `{"epoch":"a"}`},
		{Data: `{"type":"connected"}`},
		{ID: "a:1", Event: "notify", Data: "third"},
	}
	tests := map[string]int{
		"one_byte_per_read":        1,
		"mid_frame_boundaries":     7,
		"handshake_then_the_rest":  len("retry: 1500\n\nevent: sse:hello\ndata: {\"epoch\":\"a\"}\n\n"),
		"whole_stream_in_one_read": len(stream),
	}
	for name, size := range tests {
		t.Run(name, func(t *testing.T) {
			fr := NewFrameReader(&chunkReader{s: stream, size: size})
			handshake, err := fr.Read(2)
			if err != nil {
				t.Fatalf("FrameReader.Read(2) over %d-byte reads = %v, want nil", size, err)
			}
			rest, err := fr.Read(0)
			if err != nil {
				t.Fatalf("FrameReader.Read(0) over %d-byte reads = %v, want nil", size, err)
			}
			got := make([]Frame, 0, len(handshake)+len(rest))
			got = append(got, handshake...)
			got = append(got, rest...)
			if !slices.Equal(got, want) {
				t.Errorf("FrameReader over %d-byte reads = %+v, want %+v", size, got, want)
			}
		})
	}
}

func TestRecorder_holdsALiveStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := mustHub(t, sse.WithLogger(slog.New(slog.DiscardHandler)))
		rec := NewRecorder()
		ctx, cancel := context.WithCancel(t.Context())
		served := make(chan struct{})
		go func() {
			defer close(served)
			h.Serve(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/events", http.NoBody), sse.All())
		}()
		synctest.Wait()
		if err := h.Publish(sse.Event{Name: "note", Data: []byte("one")}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		cancel()
		<-served
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		frames, err := rec.Frames()
		if err != nil {
			t.Fatalf("Frames = %v, want nil", err)
		}
		if len(frames) != 3 || frames[0].Event != RetryEvent || frames[1].Event != "sse:hello" || frames[2].Event != "note" || frames[2].Data != "one" {
			t.Errorf("Frames = %+v, want the retry field, the hello and the published frame", frames)
		}
	})
}

func TestReadFrames_retryField(t *testing.T) {
	rows := []struct {
		name, in string
		want     []Frame
	}{
		{name: "retry_only", in: "retry: 1500\n\n", want: []Frame{{Event: RetryEvent, Data: "1500"}}},
		{name: "retry_then_data", in: "retry: 1500\ndata: x\n\n", want: []Frame{{Event: RetryEvent, Data: "1500"}, {Data: "x"}}},
		{name: "not_digits", in: "retry: 15x0\n\nretry: -1\n\nretry:\n\n"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			got, err := ReadFrames(strings.NewReader(row.in), 0)
			if err != nil {
				t.Fatalf("ReadFrames = %v, want nil", err)
			}
			if !slices.Equal(got, row.want) {
				t.Errorf("ReadFrames = %+v, want %+v", got, row.want)
			}
		})
	}
	fr := NewFrameReader(strings.NewReader("retry: 1500\ndata: x\n\n"))
	first, err := fr.Read(1)
	if err != nil || !slices.Equal(first, []Frame{{Event: RetryEvent, Data: "1500"}}) {
		t.Fatalf("Read(1) = %+v, %v, want the RetryEvent frame", first, err)
	}
	if second, err := fr.Read(1); err != nil || !slices.Equal(second, []Frame{{Data: "x"}}) {
		t.Errorf("second Read(1) = %+v, %v, want the data frame of the same block", second, err)
	}
}

func TestReadFrames_parserRefusals(t *testing.T) {
	rows := map[string]struct {
		in   string
		want error
	}{
		"unterminated_frame": {in: "data: a\n\nid: x\ndata: last", want: io.ErrUnexpectedEOF},
		"invalid_utf8":       {in: "data: a\xffb\n\n", want: sse.ErrInvalidUTF8},
		"over_the_cap":       {in: "data: " + strings.Repeat("x", sse.MaxFrameBytes) + "\n\n", want: sse.ErrFrameTooLarge},
	}
	for name, row := range rows {
		t.Run(name, func(t *testing.T) {
			if _, err := ReadFrames(strings.NewReader(row.in), 0); !errors.Is(err, row.want) {
				t.Errorf("ReadFrames = %v, want %v", err, row.want)
			}
		})
	}
}
