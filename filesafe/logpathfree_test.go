package filesafe

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// canaryDir creates a directory whose own path holds a credential-shaped
// element of secretPath, so a log line rendering it fails assertLogLine.
func canaryDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "tok3n-abc123")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// canaryRoot opens a root at a fresh canaryDir, so a log line rendering
// root.Name() fails assertLogLine.
func canaryRoot(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := canaryDir(t)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root, dir
}

// renderRecord renders r the way a text handler writes it to an operator's
// log, every attribute value through its own formatting.
func renderRecord(t *testing.T, r slog.Record) string {
	t.Helper()
	var buf bytes.Buffer
	th := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})
	if err := th.Handle(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// assertLogLine fails unless h captured a record at level with message msg
// whose rendering holds every want, and fails when any captured record
// renders part of secretPath or carries an error value, whose text can name
// a path.
func assertLogLine(t *testing.T, h *captureHandler, level slog.Level, msg string, want ...string) {
	t.Helper()
	found := false
	for _, r := range h.Records() {
		line := renderRecord(t, r)
		assertPathFree(t, "log record", line)
		r.Attrs(func(a slog.Attr) bool {
			if _, isErr := a.Value.Any().(error); isErr || a.Key == "error" || a.Key == "err" {
				t.Errorf("log record = %q, want no error value (attribute %q)", line, a.Key)
			}
			return true
		})
		if r.Level != level || r.Message != msg {
			continue
		}
		found = true
		for _, w := range want {
			if !strings.Contains(line, w) {
				t.Errorf("log record = %q, want it to hold %q", line, w)
			}
		}
	}
	if !found {
		t.Errorf("no %v record %q captured", level, msg)
	}
}

// secretShapedPath returns a path under a fresh temp directory whose levels
// below it end in secretPath's, none of them created yet.
func secretShapedPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "run", "secrets", "tok3n-abc123", "state.json")
}

// refuteNameAttr fails when any record h captured carries one of keys, the
// attributes that would name an absolute-path call's own argument.
func refuteNameAttr(t *testing.T, h *captureHandler, keys ...string) {
	t.Helper()
	for _, r := range h.Records() {
		r.Attrs(func(a slog.Attr) bool {
			if slices.Contains(keys, a.Key) {
				t.Errorf("log record %q carries %s=%v, want no name from the caller's path", r.Message, a.Key, a.Value)
			}
			return true
		})
	}
}

// A Cleanup whose temp close fails logs the temp's root-relative name, never
// the descriptor's absolute path the close error carries.
func TestLogPathFree_PendingCleanupCloseDebug(t *testing.T) {
	h := &captureHandler{}
	p, err := NewPendingFile(t.Context(), filepath.Join(canaryDir(t), "f"), WithLogger(slog.New(h)))
	if err != nil {
		t.Fatalf("NewPendingFile = %v, want nil", err)
	}
	if err := p.File.Close(); err != nil {
		t.Fatalf("close the staged descriptor: %v", err)
	}
	if err := p.Cleanup(); err != nil {
		t.Fatalf("Cleanup = %v, want nil", err)
	}
	assertLogLine(t, h, slog.LevelDebug, "filesafe: pending file close during cleanup failed", "path=.atomicfile-")
}
