//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package imagecache

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/filesafe"
)

// fifoNeverOpened runs call while this goroutine tries to open fifo for
// writing without blocking, which succeeds only while a reader holds it open
// (fifo(7)), and fails the test if that ever happened: the code under test
// never opens what is at a name before it knows it is a directory or a
// regular file. The writer's open also lets a reader waiting in open(2) go
// on, so a regression ends instead of hanging.
func fifoNeverOpened(t *testing.T, fifo string, call func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		call()
	}()
	opened := false
	for {
		select {
		case <-done:
			if opened {
				t.Error("the call opened the FIFO at the name for reading")
			}
			return
		default:
		}
		if f, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil { // #nosec G304 -- the test's own FIFO
			_ = f.Close()
			opened = true
		}
		runtime.Gosched()
	}
}

var otherKey = Key{Space: "radarr-1", ID: "2", File: "poster.jpg"}

// linkedCache is a Cache over a fresh directory holding orphanKey's file
// with the image filled with 'A' and otherKey's with 'B', after which put
// replaces orphanKey's file. Its Fetch answers 'A' for orphanKey.
func linkedCache(t *testing.T, put func(dir, name string)) *Cache {
	t.Helper()
	dir := t.TempDir()
	fetch := func(_ context.Context, k Key) (Image, bool, error) {
		if k == orphanKey {
			return pngImage('A'), true, nil
		}
		return pngImage('B'), true, nil
	}
	c := newCacheAt(t, dir, Options{Fetch: fetch})
	serveBody(t, c, orphanKey)
	serveBody(t, c, otherKey)
	name := fileName(orphanKey)
	if err := os.Remove(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	put(dir, name)
	return c
}

// TestServeDoesNotFollowALinkAtAKeptName checks that a link put at a kept
// file's name, to another kept file, is not served for the first key.
func TestServeDoesNotFollowALinkAtAKeptName(t *testing.T) {
	c := linkedCache(t, func(dir, name string) {
		if err := os.Symlink(fileName(otherKey), filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	})
	if got := serveBody(t, c, orphanKey); !bytes.Equal(got, pngImage('A').Data) {
		t.Errorf("served %d bytes not the key's own image: the link was followed", len(got))
	}
}

// TestServeDoesNotWaitOnAFIFOAtAKeptName checks that a FIFO put at a kept
// file's name does not hold the request: the image is fetched again.
func TestServeDoesNotWaitOnAFIFOAtAKeptName(t *testing.T) {
	var fifo string
	c := linkedCache(t, func(dir, name string) {
		fifo = filepath.Join(dir, name)
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
	})
	var got []byte
	fifoNeverOpened(t, fifo, func() { got = serveBody(t, c, orphanKey) })
	if !bytes.Equal(got, pngImage('A').Data) {
		t.Errorf("served %d bytes, want the image fetched again", len(got))
	}
}

// TestLoadFileOpensOnlyARegularFileAtItsName checks the start's read of a
// listed name: a link there is refused, even to a valid file for that key,
// and a FIFO there is refused without waiting.
func TestLoadFileOpensOnlyARegularFileAtItsName(t *testing.T) {
	dir := t.TempDir()
	c := newCacheAt(t, dir, Options{Fetch: func(context.Context, Key) (Image, bool, error) { return Image{}, false, nil }})
	name := fileName(orphanKey)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeCacheFile(t, filepath.Join(dir, "sub"), orphanKey, pngImage('A'))
	if err := os.Symlink(filepath.Join("sub", name), filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.loadFile(name); !errors.Is(err, filesafe.ErrSymlinkTarget) {
		t.Errorf("loadFile(a link): %v, want ErrSymlinkTarget", err)
	}
	if err := os.Remove(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, name)
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	fifoNeverOpened(t, fifo, func() { _, err = c.loadFile(name) })
	if !errors.Is(err, filesafe.ErrNotRegular) {
		t.Errorf("loadFile(a FIFO): %v, want ErrNotRegular", err)
	}
}

// TestSweepLinesGoToTheCachesLogger checks that the start's stale-temp sweep
// logs through Options.Logger, never slog.Default: a temp it cannot remove
// gives filesafe's Debug line there. Only an unprivileged uid fails the
// removal.
func TestSweepLinesGoToTheCachesLogger(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes the temp from a read-only directory")
	}
	dir := t.TempDir()
	tmp := filepath.Join(dir, filesafe.TempName())
	if err := os.WriteFile(tmp, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(tmp, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	var own, def bytes.Buffer
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&def, &slog.HandlerOptions{Level: slog.LevelDebug})))
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	fetch := func(context.Context, Key) (Image, bool, error) { return Image{}, false, nil }
	logger := slog.New(slog.NewTextHandler(&own, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c, err := New(Options{Root: root, Fetch: fetch, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Shutdown(context.WithoutCancel(t.Context())) })
	if !strings.Contains(own.String(), "filesafe.CleanupStaleTempsInRoot: remove failed") {
		t.Errorf("Options.Logger lacks filesafe's sweep line:\n%s", own.String())
	}
	if strings.Contains(def.String(), "filesafe") {
		t.Errorf("slog.Default received a filesafe line:\n%s", def.String())
	}
}
