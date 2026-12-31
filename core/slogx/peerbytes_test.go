package slogx

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

const unsolicitedFormat = "Unsolicited response received on idle HTTP channel starting with %q; err=%v"

// lockedBuffer is written by net/http's read loop and read by the test.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestUnsolicitedResponseLineThroughNetHTTP(t *testing.T) {
	for _, form := range []Format{JSON, Text} {
		t.Run(form.String(), func(t *testing.T) { unsolicitedResponse(t, form) })
	}
}

func unsolicitedResponse(t *testing.T, form Format) {
	t.Helper()
	// Not parallel: Setup mutates the global slog default and the log package.
	restoreLoggingDefaults(t)
	var out lockedBuffer
	Setup(Options{Output: &out, Format: form})

	const marker = "token-echoed-by-peer"
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	served := make(chan struct{})
	go func() {
		defer close(served)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		for {
			line, err := br.ReadString('\n')
			if err != nil || line == "\r\n" {
				break
			}
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
		time.Sleep(50 * time.Millisecond) // the fixture: let the connection go idle first
		_, _ = io.WriteString(conn, marker)
		_, _ = io.Copy(io.Discard, conn) // hold the connection until the client closes it
	}()

	transport := &http.Transport{}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	resp, err := client.Get("http://" + ln.Addr().String() + "/")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	deadline := time.Now().Add(5 * time.Second)
	for out.String() == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	transport.CloseIdleConnections()
	<-served

	got := out.String()
	if got == "" {
		t.Fatal("net/http logged no unsolicited-response line within 5s")
	}
	if strings.Contains(got, marker) {
		t.Errorf("the server's bytes reached the log: %q", got)
	}
	want := fmt.Sprintf("%s[%d bytes]; err=", unsolicitedPrefix, len(marker))
	if !strings.Contains(got, want) {
		t.Errorf("log = %q, want it to contain %q", got, want)
	}
}

func TestWithholdPeerBytes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, msg, want string
		ok              bool
	}{
		{
			name: "quoted bytes become their count",
			msg:  fmt.Sprintf(unsolicitedFormat, []byte("a\"b\x00\nc"), nil),
			want: unsolicitedPrefix + "[6 bytes]; err=<nil>",
			ok:   true,
		},
		{
			name: "err text is kept",
			msg:  fmt.Sprintf(unsolicitedFormat, []byte("x"), io.EOF),
			want: unsolicitedPrefix + "[1 bytes]; err=EOF",
			ok:   true,
		},
		{
			name: "a log prefix and flags before the line are kept",
			msg:  "app: 2026/12/10 10:36:50 " + fmt.Sprintf(unsolicitedFormat, []byte("secret"), nil),
			want: "app: 2026/12/10 10:36:50 " + unsolicitedPrefix + "[6 bytes]; err=<nil>",
			ok:   true,
		},
		{
			name: "an unparsable quote keeps only what precedes it",
			msg:  "app: " + unsolicitedPrefix + `"open-ended secret`,
			want: "app: " + unsolicitedPrefix + "[bytes withheld]",
			ok:   true,
		},
		{
			name: "another message is untouched",
			msg:  "Unsolicited response received elsewhere",
			ok:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := withholdPeerBytes(tc.msg)
			if ok != tc.ok || got != tc.want {
				t.Errorf("withholdPeerBytes(%q) = (%q, %v), want (%q, %v)", tc.msg, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestReplaceAttrScope(t *testing.T) {
	t.Parallel()
	line := fmt.Sprintf(unsolicitedFormat, []byte("secret"), nil)
	cases := []struct {
		name   string
		groups []string
		attr   slog.Attr
		want   string
	}{
		{name: "top-level message", attr: slog.String(slog.MessageKey, line), want: unsolicitedPrefix + "[6 bytes]; err=<nil>"},
		{name: "msg key inside a group", groups: []string{"g"}, attr: slog.String(slog.MessageKey, line), want: line},
		{name: "another key", attr: slog.String("detail", line), want: line},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := replaceAttr(tc.groups, tc.attr).Value.String(); got != tc.want {
				t.Errorf("replaceAttr(%v, %v) = %q, want %q", tc.groups, tc.attr, got, tc.want)
			}
		})
	}
}

func TestJSONHandlerWithholdsPeerBytes(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	handler, _, _ := NewHandler(Options{Output: &buf, Format: JSON})
	slog.NewLogLogger(handler, slog.LevelInfo).Printf(unsolicitedFormat, []byte("secret"), errors.New("boom"))
	if got := buf.String(); strings.Contains(got, "secret") || !strings.Contains(got, `[6 bytes]; err=boom`) {
		t.Errorf("JSON output = %q, want the bytes counted and withheld", got)
	}
}
