package sse

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestWriteFrame_table(t *testing.T) {
	id := testEpoch + ":7"
	tests := []struct {
		name  string
		id    string
		event string
		data  string
		want  string
	}{
		{name: "IdAndData", id: id, data: `{"a":1}`, want: "id: " + id + "\ndata: {\"a\":1}\n\n"},
		{name: "NamedEvent", id: id, event: "notify", data: "x", want: "id: " + id + "\nevent: notify\ndata: x\n\n"},
		{name: "EmptyNameOmitsEventLine", id: id, event: "", data: "x", want: "id: " + id + "\ndata: x\n\n"},
		{name: "Idless", data: "x", want: "data: x\n\n"},
		{name: "LFSplits", id: id, data: "a\nb", want: "id: " + id + "\ndata: a\ndata: b\n\n"},
		{name: "CRLFSplits", id: id, data: "a\r\nb", want: "id: " + id + "\ndata: a\ndata: b\n\n"},
		{name: "CRSplits", id: id, data: "a\rb", want: "id: " + id + "\ndata: a\ndata: b\n\n"},
		{name: "MixedTerminators", data: "a\r\nb\rc\nd", want: "data: a\ndata: b\ndata: c\ndata: d\n\n"},
		{name: "TrailingTerminatorYieldsEmptyLine", data: "a\n", want: "data: a\ndata: \n\n"},
		{name: "TrailingCRYieldsEmptyLine", data: "a\r", want: "data: a\ndata: \n\n"},
		{name: "LeadingLF", data: "\nb", want: "data: \ndata: b\n\n"},
		{name: "LeadingCR", data: "\rb", want: "data: \ndata: b\n\n"},
		{name: "LFRightAfterCRLF", data: "a\r\n\nb", want: "data: a\ndata: \ndata: b\n\n"},
		{name: "EmptyDataOneLine", id: id, data: "", want: "id: " + id + "\ndata: \n\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			lines := splitDataLines([]byte(tt.data))
			if err := writeFrame(&buf, tt.id, tt.event, lines); err != nil {
				t.Fatalf("writeFrame(%q, %q, %q) error = %v", tt.id, tt.event, tt.data, err)
			}
			if got := buf.String(); got != tt.want {
				t.Errorf("writeFrame(%q, %q, %q) = %q, want %q", tt.id, tt.event, tt.data, got, tt.want)
			}
			if got, want := frameSize(len(tt.event), lines, len(tt.id)), buf.Len(); got != want {
				t.Errorf("frameSize(%q, %q, %q) = %d, want the %d bytes written", tt.id, tt.event, tt.data, got, want)
			}
		})
	}
}

// Publish sizes every frame at MaxOffset's id width, whatever the audience's
// next offset, and each ring charges the frame at its own id.
func TestPublish_frameLimitAtEveryOffset(t *testing.T) {
	widest := dataOfFrameSize(MaxFrameBytes, digits(MaxOffset))
	var buf bytes.Buffer
	if err := writeFrame(&buf, Cursor{Epoch: testEpoch, Offset: MaxOffset}.String(), "", splitDataLines(widest)); err != nil {
		t.Fatalf("Setup: writeFrame: %v", err)
	}
	if buf.Len() != MaxFrameBytes {
		t.Fatalf("Setup: encoded frame at MaxOffset is %d bytes, want %d", buf.Len(), MaxFrameBytes)
	}
	for _, seq := range []uint64{0, 8, 9, MaxOffset - 1} {
		t.Run(fmt.Sprint(seq+1), func(t *testing.T) {
			h := mustNew(t, withEpoch(testEpoch), WithReplay(4), WithReplayTTL(replayTTL))
			audienceOf(h, All()).seq = seq
			if err := h.Publish(Event{Data: dataOfFrameSize(MaxFrameBytes+1, digits(MaxOffset))}); !errors.Is(err, ErrFrameTooLarge) {
				t.Errorf("Publish(one byte over at MaxOffset's width) at offset %d = %v, want ErrFrameTooLarge", seq+1, err)
			}
			if err := h.Publish(Event{Data: widest}); err != nil {
				t.Errorf("Publish(%d bytes at MaxOffset's width) at offset %d = %v, want nil", MaxFrameBytes, seq+1, err)
			}
			want := MaxFrameBytes - idLineBytes(digits(MaxOffset)) + idLineBytes(digits(seq+1))
			if got := ringBytes(h, All()); got != want {
				t.Errorf("ring charged %d at offset %d, want %d", got, seq+1, want)
			}
		})
	}
}

func TestPublish_frameTooLargeLeavesNoTrace(t *testing.T) {
	h := mustNew(t, WithReplay(8), WithReplayTTL(replayTTL))
	err := h.Publish(Event{Data: dataOfFrameSize(MaxFrameBytes+1, 1)})
	if !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("Publish(oversize) error = %v, want ErrFrameTooLarge", err)
	}
	sized := fmt.Sprint(MaxFrameBytes + 1 - idLineBytes(1) + idLineBytes(digits(MaxOffset)))
	if !strings.Contains(err.Error(), sized) || !strings.Contains(err.Error(), "1048576") {
		t.Errorf("Publish(oversize) error = %q, want the size at MaxOffset's id width (%s) and the cap", err, sized)
	}
	if got := h.Position(All()).Head; got != 0 {
		t.Errorf("Position().Head after a refused frame = %d, want 0", got)
	}
	if got := h.Snapshot(All()); len(got) != 0 {
		t.Errorf("Snapshot() after a refused frame has %d entries, want 0", len(got))
	}
}

func TestWriterEvent_frameTooLargeBoundary(t *testing.T) {
	h := mustNew(t)
	rec := newLiveRecorder()
	sw := &Writer{w: rec, rc: http.NewResponseController(rec), ctx: t.Context(), keepalive: h.cfg.keepaliveEvent, timeout: h.cfg.writeTimeout}
	exact := bytes.Repeat([]byte{'x'}, MaxFrameBytes-frameSize(0, [][]byte{nil}, 0))
	if err := sw.Event("", exact); err != nil {
		t.Errorf("Writer.Event(%d-byte frame) error = %v, want nil", MaxFrameBytes, err)
	}
	if rec.Body.Len() != MaxFrameBytes {
		t.Errorf("Writer.Event wrote %d bytes, want exactly %d", rec.Body.Len(), MaxFrameBytes)
	}
	if err := sw.Event("", bytes.Repeat([]byte{'x'}, len(exact)+1)); !errors.Is(err, ErrFrameTooLarge) {
		t.Errorf("Writer.Event(%d-byte frame) error = %v, want ErrFrameTooLarge", MaxFrameBytes+1, err)
	}
}

func TestPublish_invalidUTF8Refused(t *testing.T) {
	h := mustNew(t, WithReplay(8), WithReplayTTL(replayTTL))
	err := h.Publish(Event{Data: []byte("ok\xffbad")})
	if !errors.Is(err, ErrInvalidUTF8) {
		t.Fatalf("Publish(invalid UTF-8) error = %v, want ErrInvalidUTF8", err)
	}
	if !strings.Contains(err.Error(), "offset 2") {
		t.Errorf("Publish(invalid UTF-8) error = %q, want the byte offset 2", err)
	}
	if got := h.Position(All()).Head; got != 0 {
		t.Errorf("Position().Head after a refused frame = %d, want 0", got)
	}
	if got := h.Snapshot(All()); len(got) != 0 {
		t.Errorf("Snapshot() after a refused frame has %d entries, want 0", len(got))
	}
}

func mustPanic(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("no panic, want one containing %q", want)
		}
		if s, ok := r.(string); !ok || !strings.Contains(s, want) {
			t.Errorf("panic = %v, want it to contain %q", r, want)
		}
	}()
	fn()
}

func TestPublish_reservedNameRefused(t *testing.T) {
	h := mustNew(t)
	for _, name := range []string{"sse:hello", "sse:reset", "sse:anything", "sse:"} {
		if err := h.Publish(Event{Name: name}); !errors.Is(err, ErrEventName) {
			t.Errorf("Publish(%q) error = %v, want ErrEventName", name, err)
		}
	}
	if got := h.Position(All()).Head; got != 0 {
		t.Errorf("Position().Head after refused names = %d, want 0", got)
	}
}

// TestPublish_crlfNameRefused pins that a CR or LF in a name is refused and
// that the error never quotes the name, which would carry the line break.
func TestPublish_crlfNameRefused(t *testing.T) {
	h := mustNew(t)
	for _, name := range []string{"beat\nid: 9", "beat\rid: 9", "\n", "\r\n"} {
		err := h.Publish(Event{Name: name})
		if !errors.Is(err, ErrEventName) {
			t.Errorf("Publish(%q) error = %v, want ErrEventName", name, err)
		}
		if err != nil && strings.ContainsAny(err.Error(), "\r\n") {
			t.Errorf("Publish(%q) error %q carries a line break", name, err)
		}
	}
}

func TestPublish_keepaliveNameCollisionRefused(t *testing.T) {
	h := mustNew(t, WithKeepaliveEvent("heartbeat"))
	if err := h.Publish(Event{Name: "heartbeat"}); !errors.Is(err, ErrEventName) {
		t.Errorf("Publish(heartbeat) error = %v, want ErrEventName", err)
	}

	rec := newLiveRecorder()
	sw := &Writer{w: rec, rc: http.NewResponseController(rec), ctx: t.Context(), keepalive: "heartbeat", timeout: h.cfg.writeTimeout}
	if err := sw.Event("heartbeat", nil); !errors.Is(err, ErrEventName) {
		t.Errorf("Writer.Event(heartbeat) error = %v, want ErrEventName", err)
	}
	if err := sw.Event("sse:x", nil); !errors.Is(err, ErrEventName) {
		t.Errorf("Writer.Event(sse:x) error = %v, want ErrEventName", err)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("Writer.Event wrote %q for a refused name, want nothing", rec.Body.String())
	}

	comment := mustNew(t, WithKeepaliveEvent(""))
	if err := comment.Publish(Event{Name: "heartbeat"}); err != nil {
		t.Errorf("Publish(heartbeat) under WithKeepaliveEvent(\"\") error = %v, want nil", err)
	}
	if err := comment.Publish(Event{Name: ""}); err != nil {
		t.Errorf("Publish(empty name) under WithKeepaliveEvent(\"\") error = %v, want nil", err)
	}
}
