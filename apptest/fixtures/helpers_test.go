package fixtures_test

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io/fs"
	"runtime"
	"slices"
	"sync"
	"testing"
	"testing/fstest"
)

// recorder is a testing.TB that keeps what a check reports and runs its
// cleanups when run's check returns. Fatalf ends the goroutine run starts,
// as testing.T's does.
type recorder struct {
	testing.TB
	fatal    string
	errors   []string
	cleanups []func()
	mu       sync.Mutex
}

func (r *recorder) Helper() {}

func (r *recorder) Cleanup(f func()) { r.cleanups = append(r.cleanups, f) }

func (r *recorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.mu.Lock()
	r.fatal = fmt.Sprintf(format, args...)
	r.mu.Unlock()
	runtime.Goexit()
}

// run calls check with a recorder and returns it once check returns or
// fails fatally and its cleanups have run.
func run(t *testing.T, check func(testing.TB)) *recorder {
	t.Helper()
	r := &recorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			for _, f := range slices.Backward(r.cleanups) {
				f()
			}
		}()
		check(r)
	}()
	<-done
	return r
}

// answerFile writes an answer file by hand, apart from Encode. body is a
// string, a map holding "base64", or nil for none.
func answerFile(t *testing.T, headers map[string][]string, body any) []byte {
	t.Helper()
	m := map[string]any{
		"source":  "Example upstream 1.0",
		"read":    "2026-12-08",
		"request": "GET /System/Info with a test API key",
		"status":  200,
	}
	if headers != nil {
		m["headers"] = headers
	}
	if body != nil {
		m["body"] = body
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// gzipBody is a gzip stream, which is never valid UTF-8: its second byte,
// 0x8b, cannot follow 0x1f.
func gzipBody(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte("<subtitles>synthetic</subtitles>")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// absRoot is where absFS says its files live.
const absRoot = "/srv/synthetic-root/"

// absFS is a tree whose file fail cannot be opened, with an error naming
// the file by an absolute path, as an fs.FS may.
type absFS struct {
	fstest.MapFS
	fail string
}

func (a absFS) Open(name string) (fs.File, error) {
	if name == a.fail {
		return nil, &fs.PathError{Op: "open", Path: absRoot + name, Err: fs.ErrPermission}
	}
	return a.MapFS.Open(name)
}

func (a absFS) ReadFile(name string) ([]byte, error) {
	if name == a.fail {
		return nil, &fs.PathError{Op: "read", Path: absRoot + name, Err: fs.ErrPermission}
	}
	return a.MapFS.ReadFile(name)
}
