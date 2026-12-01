package envx

import (
	"cmp"
	"context"
	"log"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// recorder is a minimal slog.Handler capturing messages + attrs so tests can
// assert on the Warn diagnostics without an external dependency.
type recorder struct {
	mu     sync.Mutex
	msgs   []string
	keys   []string // the "key" attr of each record
	values []string // the "value" attr of each record
}

func (*recorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *recorder) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, rec.Message)
	rec.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "key":
			r.keys = append(r.keys, a.Value.String())
		case "value":
			r.values = append(r.values, a.Value.String())
		}
		return true
	})
	return nil
}

func (r *recorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *recorder) WithGroup(string) slog.Handler      { return r }

func (r *recorder) count(sub string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, m := range r.msgs {
		if strings.Contains(m, sub) {
			n++
		}
	}
	return n
}

// installDefaultLogger swaps slog's default handler for the duration of tb.
// slog.SetDefault also redirects the standard log package, and reinstalling
// slog's own default does not undo that, so the log writer and flags are
// restored explicitly, after slog, whose reinstall would otherwise overwrite
// them.
func installDefaultLogger(tb testing.TB, h slog.Handler) {
	tb.Helper()
	prev, prevWriter, prevFlags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(h))
	tb.Cleanup(func() {
		slog.SetDefault(prev)
		log.SetOutput(prevWriter)
		log.SetFlags(prevFlags)
	})
}

// captureWarns swaps in a recording default logger for the test's duration.
// Tests using it must not run in parallel (global logger state); env-var tests
// already can't (t.Setenv forbids t.Parallel).
func captureWarns(t *testing.T) *recorder {
	t.Helper()
	rec := &recorder{}
	installDefaultLogger(t, rec)
	return rec
}

// TestCaptureWarnsRestoresLogGlobals pins the restore in installDefaultLogger:
// the swap redirects the log package's writer and zeroes its flags, and the
// cleanup must put both back.
func TestCaptureWarnsRestoresLogGlobals(t *testing.T) {
	wantWriter, wantFlags := log.Writer(), log.Flags()

	t.Run("swap", func(t *testing.T) {
		captureWarns(t)
		if log.Writer() == wantWriter {
			t.Fatal("captureWarns did not redirect log.Writer(); the restore under test would guard nothing")
		}
	})

	if got := log.Writer(); got != wantWriter {
		t.Errorf("log.Writer() after captureWarns cleanup = %#v, want the original %#v", got, wantWriter)
	}
	if got := log.Flags(); got != wantFlags {
		t.Errorf("log.Flags() after captureWarns cleanup = %d, want %d", got, wantFlags)
	}
}

func TestString(t *testing.T) {
	tests := []struct {
		name     string
		set      bool
		value    string
		fallback string
		want     string
	}{
		{name: "unset returns fallback", set: false, fallback: "def", want: "def"},
		{name: "empty returns fallback", set: true, value: "", fallback: "def", want: "def"},
		{name: "set returns value", set: true, value: "v", fallback: "def", want: "v"},
		{name: "whitespace value returned verbatim", set: true, value: "  ", fallback: "def", want: "  "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set {
				t.Setenv("ENVX_TEST_STRING", tt.value)
			}
			if got := cmp.Or(String("ENVX_TEST_STRING"), tt.fallback); got != tt.want {
				t.Errorf("cmp.Or(String(), %q) = %q, want %q", tt.fallback, got, tt.want)
			}
		})
	}
}

func TestBool(t *testing.T) {
	tests := []struct {
		name     string
		set      bool
		value    string
		fallback bool
		want     bool
		wantWarn bool
	}{
		{name: "unset returns fallback true", fallback: true, want: true},
		{name: "unset returns fallback false", fallback: false, want: false},
		{name: "empty returns fallback", set: true, value: "", fallback: true, want: true},
		{name: "whitespace-only returns fallback", set: true, value: "   ", fallback: true, want: true},
		{name: "true", set: true, value: "true", want: true},
		{name: "TRUE case-insensitive", set: true, value: "TRUE", want: true},
		{name: "1", set: true, value: "1", want: true},
		{name: "yes", set: true, value: "yes", want: true},
		{name: "on", set: true, value: "on", want: true},
		{name: "padded true", set: true, value: " True ", want: true},
		{name: "false", set: true, value: "false", fallback: true, want: false},
		{name: "0", set: true, value: "0", fallback: true, want: false},
		{name: "no", set: true, value: "no", fallback: true, want: false},
		{name: "off", set: true, value: "off", fallback: true, want: false},
		{name: "malformed returns fallback and warns", set: true, value: "ture", fallback: true, want: true, wantWarn: true},
		{name: "numeric junk warns", set: true, value: "2", fallback: false, want: false, wantWarn: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := captureWarns(t)
			if tt.set {
				t.Setenv("ENVX_TEST_BOOL", tt.value)
			}
			if got := Bool("ENVX_TEST_BOOL", tt.fallback); got != tt.want {
				t.Errorf("Bool() = %v, want %v", got, tt.want)
			}
			if warned := rec.count("malformed") > 0; warned != tt.wantWarn {
				t.Errorf("warned = %v, want %v (msgs: %v)", warned, tt.wantWarn, rec.msgs)
			}
		})
	}
}

func TestInt(t *testing.T) {
	tests := []struct {
		name     string
		set      bool
		value    string
		fallback int
		want     int
		wantWarn bool
	}{
		{name: "unset returns fallback", fallback: 42, want: 42},
		{name: "empty returns fallback", set: true, value: "", fallback: 42, want: 42},
		{name: "valid", set: true, value: "7", fallback: 42, want: 7},
		{name: "negative", set: true, value: "-3", fallback: 42, want: -3},
		{name: "padded", set: true, value: " 9 ", fallback: 42, want: 9},
		{name: "zero", set: true, value: "0", fallback: 42, want: 0},
		{name: "malformed warns", set: true, value: "seven", fallback: 42, want: 42, wantWarn: true},
		{name: "float warns", set: true, value: "1.5", fallback: 42, want: 42, wantWarn: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := captureWarns(t)
			if tt.set {
				t.Setenv("ENVX_TEST_INT", tt.value)
			}
			if got := Int("ENVX_TEST_INT", tt.fallback); got != tt.want {
				t.Errorf("Int() = %d, want %d", got, tt.want)
			}
			if warned := rec.count("malformed") > 0; warned != tt.wantWarn {
				t.Errorf("warned = %v, want %v", warned, tt.wantWarn)
			}
		})
	}
}

func TestDuration(t *testing.T) {
	tests := []struct {
		name     string
		set      bool
		value    string
		fallback time.Duration
		want     time.Duration
		wantWarn bool
	}{
		{name: "unset returns fallback", fallback: time.Minute, want: time.Minute},
		{name: "empty returns fallback", set: true, value: "", fallback: time.Minute, want: time.Minute},
		{name: "seconds", set: true, value: "30s", fallback: time.Minute, want: 30 * time.Second},
		{name: "compound", set: true, value: "1h30m", fallback: time.Minute, want: 90 * time.Minute},
		{name: "padded", set: true, value: " 6h ", fallback: time.Minute, want: 6 * time.Hour},
		{name: "zero", set: true, value: "0s", fallback: time.Minute, want: 0},
		{name: "bare number warns", set: true, value: "30", fallback: time.Minute, want: time.Minute, wantWarn: true},
		{name: "junk warns", set: true, value: "soon", fallback: time.Minute, want: time.Minute, wantWarn: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := captureWarns(t)
			if tt.set {
				t.Setenv("ENVX_TEST_DUR", tt.value)
			}
			if got := Duration("ENVX_TEST_DUR", tt.fallback); got != tt.want {
				t.Errorf("Duration() = %v, want %v", got, tt.want)
			}
			if warned := rec.count("malformed") > 0; warned != tt.wantWarn {
				t.Errorf("warned = %v, want %v", warned, tt.wantWarn)
			}
		})
	}
}

// TestWarnCarriesKey pins the diagnostic contract: the Warn line names the
// offending variable so an operator can find it in the deployment.
func TestWarnCarriesKey(t *testing.T) {
	rec := captureWarns(t)
	t.Setenv("ENVX_TEST_KEYATTR", "junk")
	Bool("ENVX_TEST_KEYATTR", false)
	if len(rec.keys) != 1 || rec.keys[0] != "ENVX_TEST_KEYATTR" {
		t.Errorf("warn key attrs = %v, want [ENVX_TEST_KEYATTR]", rec.keys)
	}
}

// assertCappedEcho checks one echo of a rejected value against the 64-byte cap
// every echo shares: a Go string literal of at most 64 bytes, valid UTF-8 as
// rendered, that is the whole value when its quoted form fits, else a prefix
// of the value, byte for byte, with "..." added. The quoting escapes CR and LF,
// which OWASP's Logging Cheat Sheet asks a log writer to neutralise ("Event
// collection"), and every invalid byte, so the echo is valid UTF-8 whatever
// the value holds.
func assertCappedEcho(t *testing.T, echo, value string) {
	t.Helper()
	if len(echo) > 64 {
		t.Errorf("echo is %d bytes, want at most 64: %s", len(echo), echo)
	}
	if strings.ContainsAny(echo, "\r\n") {
		t.Errorf("echo %q holds a raw CR or LF", echo)
	}
	if !utf8.ValidString(echo) {
		t.Errorf("echo %q is not valid UTF-8", echo)
	}
	unquoted, err := strconv.Unquote(echo)
	if err != nil {
		t.Fatalf("echo %s is not a Go string literal: %v", echo, err)
	}
	if len(strconv.Quote(value)) <= 64 {
		if unquoted != value {
			t.Errorf("echo = %s, want the whole value %q", echo, value)
		}
		return
	}
	prefix, cut := strings.CutSuffix(unquoted, "...")
	if !cut || !strings.HasPrefix(value, prefix) {
		t.Errorf("echo = %s, want a prefix of %q followed by ...", echo, value)
	}
}

// TestWarn_caps_the_echoed_value pins the tolerant getters' Warn: the trimmed
// value is echoed so a typo can be fixed, but capped, since a long value or a
// secret wired to the wrong key would otherwise reach the log whole.
func TestWarn_caps_the_echoed_value(t *testing.T) {
	long := strings.Repeat("s3cret-", 30)
	for name, tc := range map[string]struct {
		value string
		read  func(Source, Key)
	}{
		"a short bool":                  {value: "ture", read: func(s Source, k Key) { s.Bool(k, false) }},
		"a long int":                    {value: long, read: func(s Source, k Key) { s.Int(k, 0) }},
		"a long duration":               {value: "5" + long, read: func(s Source, k Key) { s.Duration(k, 0) }},
		"padding is trimmed":            {value: "  ture\t", read: func(s Source, k Key) { s.Bool(k, false) }},
		"an interior line break":        {value: "1\n2", read: func(s Source, k Key) { s.Int(k, 0) }},
		"a multibyte value":             {value: strings.Repeat("é", 40), read: func(s Source, k Key) { s.Int(k, 0) }},
		"a value of invalid UTF-8":      {value: "\xff\xfe", read: func(s Source, k Key) { s.Int(k, 0) }},
		"a long value of invalid UTF-8": {value: strings.Repeat("\xff", 20), read: func(s Source, k Key) { s.Int(k, 0) }},
	} {
		t.Run(name, func(t *testing.T) {
			rec := captureWarns(t)
			// An injected source keeps the bytes as written; Windows would store
			// the process environment as UTF-16 (syscall/wtf8_windows.go).
			src := Source{Lookup: mapLookup(map[string]string{"ENVX_TEST_ECHO": tc.value})}
			tc.read(src, "ENVX_TEST_ECHO")
			if len(rec.values) != 1 {
				t.Fatalf("value attrs = %q, want one", rec.values)
			}
			assertCappedEcho(t, rec.values[0], strings.TrimSpace(tc.value))
		})
	}
}
