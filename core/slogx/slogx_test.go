package slogx

import (
	"bufio"
	"bytes"
	"encoding/json"
	"log"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestNew(t *testing.T) {
	var out bytes.Buffer
	l, at, err := New(&out, "", "JSON")
	if err != nil {
		t.Fatal(err)
	}
	l.Debug("hidden")
	at.Set(slog.LevelDebug)
	l.Debug("shown", "until", time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("", 3600)), slog.Group("g", "msg", unasked+" stays"))
	var line struct {
		Time  time.Time
		Level string
		Msg   string
		G     struct{ Msg string }
	}
	if err := json.Unmarshal(out.Bytes(), &line); err != nil {
		t.Fatalf("%v in %q, want one line", err, out.String())
	}
	if line.Msg != "shown" || line.Level != "DEBUG" || !strings.HasSuffix(line.G.Msg, "stays") || !strings.Contains(out.String(), `Z","level"`) || !strings.Contains(out.String(), `"until":"2026-01-02T02:04:05Z"`) {
		t.Errorf("line = %s", out.String())
	}
	out.Reset()
	l, _, _ = New(&out, " Warning ", "")
	l.Info("hidden")
	l.Warn("a b")
	if got := out.String(); !strings.Contains(got, `level=WARN msg="a b"`) || strings.Contains(got, "hidden") {
		t.Errorf("text = %q", got)
	}
	for _, bad := range [][2]string{{"loud", ""}, {"", "xml"}} {
		if _, _, err := New(&out, bad[0], bad[1]); err == nil {
			t.Errorf("New(%q, %q) took it", bad[0], bad[1])
		}
	}
}

func TestSetup(t *testing.T) {
	was, flags := slog.Default(), log.Flags()
	defer func() { slog.SetDefault(was); log.SetFlags(flags) }()
	if _, err := Setup("error", "json"); err != nil || slog.Default() == was || slog.Default().Enabled(t.Context(), slog.LevelWarn) {
		t.Errorf("Setup = %v, and the default log is not the new one", err)
	}
	mine := slog.Default()
	if _, err := Setup("loud", ""); err == nil || slog.Default() != mine {
		t.Error("a wrong level changed the log")
	}
}

// net/http really writes that line, and the server's text is not in ours.
func TestUnaskedAnswer(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		_, _ = http.ReadRequest(bufio.NewReader(c))
		_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"))
		time.Sleep(50 * time.Millisecond)
		_, _ = c.Write([]byte("Bearer geheim"))
	}()
	pr, pw := net.Pipe()
	was, flags := slog.Default(), log.Flags()
	defer func() { slog.SetDefault(was); log.SetFlags(flags) }()
	ours, _, _ := New(pw, "", "")
	slog.SetDefault(ours)
	client := &http.Client{Transport: &http.Transport{}}
	resp, err := client.Get("http://" + l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	_ = pr.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(pr).ReadString('\n')
	if err != nil || !strings.Contains(line, unasked) || strings.Contains(line, "geheim") {
		t.Errorf("line = %q, %v", line, err)
	}
}

func TestPanic(t *testing.T) {
	var got slog.Value
	func() {
		defer func() { got = Panic(recover()) }()
		var none []int
		_ = none[len(got.String())]
	}()
	text := got.String()
	if !strings.Contains(text, "index out of range") || !strings.Contains(text, "slogx.TestPanic") || strings.Contains(text, "runtime.gopanic") {
		t.Errorf("Panic = %s", text)
	}
}

func TestRarely(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := Rarely{Every: time.Minute}
		var said []int
		for range 130 {
			r.Do(func(skipped int) { said = append(said, skipped) })
			time.Sleep(time.Second)
		}
		if !slices.Equal(said, []int{0, 59, 59}) {
			t.Errorf("said with %v left out, want 0, 59, 59", said)
		}
	})
}
