package ownersock

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/cplieger/go/core/filesafe"
)

// pathOfLen is a socket path of exactly n bytes in a directory not yet made.
func pathOfLen(t *testing.T, n int) (dir, path string) {
	t.Helper()
	dir = filepath.Join(shortRoot(t), "d")
	pad := n - len(dir) - len("/.sock")
	if pad < 1 {
		t.Fatalf("the temporary root %s is too long for a %d-byte path", dir, n)
	}
	path = filepath.Join(dir, strings.Repeat("p", pad)+".sock")
	if len(path) != n {
		t.Fatalf("built a %d-byte path, want %d", len(path), n)
	}
	return dir, path
}

func absent(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Lstat(%s) = %v, want it absent", p, err)
	}
}

// modeDir makes dir with mode, set by chmod so the umask cannot narrow it.
func modeDir(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
}

func wantMode(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	fi, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.IsDir() || fi.Mode().Perm() != mode {
		t.Errorf("the directory is %v, want a %#o directory, unchanged", fi.Mode(), mode)
	}
}

func onDefaultLogger(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	old, w, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, nil)))
	t.Cleanup(func() {
		slog.SetDefault(old)
		log.SetOutput(w)
		log.SetFlags(flags)
	})
	return buf
}

// refusedWriter requires Listen's refusal of a socket directory another
// principal can modify, before the lock file or the socket exists.
func refusedWriter(t *testing.T, path string) {
	t.Helper()
	ln, err := Listen(Config{Path: path, Logger: slog.New(slog.DiscardHandler)})
	if err == nil {
		_ = ln.Close()
		t.Fatal("Listen succeeded, want the directory refused")
	}
	if cerr, ok := errors.AsType[*filesafe.CustodyError](err); !ok || !errors.Is(err, filesafe.ErrNoCustody) || cerr.Kind != filesafe.CustodyWriter {
		t.Errorf("Listen: %v, want filesafe's custody refusal of a writer", err)
	}
	noSecret(t, err, "ownersock: socket directory: ")
	absent(t, path+".lock")
	absent(t, path)
}

// unix(7): Linux's sun_path is 108 bytes and a pathname socket's path is
// NUL-terminated inside it, so 107 bytes is the longest that binds.
func TestListen_pathBound(t *testing.T) {
	t.Run("a 107-byte path binds", func(t *testing.T) {
		_, path := pathOfLen(t, 107)
		listens(t, path, nil)
		dials(t, path)
	})
	t.Run("a 108-byte path is refused before the directory is made", func(t *testing.T) {
		dir, path := pathOfLen(t, 108)
		ln, err := Listen(Config{Path: path})
		if err == nil {
			_ = ln.Close()
			t.Fatal("Listen of a 108-byte path succeeded, want refused")
		}
		msg := err.Error()
		if strings.Contains(msg, path) {
			t.Errorf("error %q names the path", msg)
		}
		if !strings.Contains(msg, "108") || !strings.Contains(msg, "107") {
			t.Errorf("error %q, want the path's length and the 107-byte limit", msg)
		}
		absent(t, dir)
	})
	t.Run("an over-long path is not named at all", func(t *testing.T) {
		dir, path := pathOfLen(t, 120)
		path = strings.Replace(path, "pp", "p\x1b[2J\n", 1)
		_, err := Listen(Config{Path: path})
		if err == nil {
			t.Fatal("Listen succeeded, want refused")
		}
		if msg := err.Error(); strings.ContainsAny(msg, "\x1b\n") || strings.Contains(msg, path) {
			t.Errorf("error %q carries the path", msg)
		}
		absent(t, dir)
	})
}

func TestListen_refusesAPathItCannotCheck(t *testing.T) {
	root := shortRoot(t)
	for name, path := range map[string]string{
		"an empty path":                "",
		"a relative path":              "d/s.sock",
		"a path through a parent step": root + "/a/../b/s.sock",
		"a path ending in a separator": root + "/b/s.sock/",
	} {
		t.Run(name, func(t *testing.T) {
			ln, err := Listen(Config{Path: path})
			if err == nil {
				_ = ln.Close()
				t.Fatalf("Listen(%q) succeeded, want refused", path)
			}
			for _, d := range []string{"a", "b", "d"} {
				absent(t, filepath.Join(root, d))
			}
		})
	}
}

func TestListen_custody(t *testing.T) {
	t.Run("a fresh directory is 0700 and the socket 0600", func(t *testing.T) {
		dir, path := sockPaths(t)
		listens(t, path, nil)
		fi, err := os.Lstat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Errorf("directory mode %v, want a 0700 directory", fi.Mode())
		}
		fi, err = os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Type() != fs.ModeSocket || fi.Mode().Perm() != 0o600 {
			t.Errorf("socket mode %v, want a socket with mode 0600", fi.Mode())
		}
		dials(t, path)
	})
	t.Run("a missing parent is refused and not created", func(t *testing.T) {
		dir, _ := sockPaths(t)
		path := filepath.Join(dir, "sub", "s.sock")
		if _, err := Listen(Config{Path: path}); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Listen: %v, want fs.ErrNotExist", err)
		}
		absent(t, dir)
	})
	t.Run("a directory others can only read is served with one warning on Config.Logger", func(t *testing.T) {
		dir, path := secretSock(t)
		modeDir(t, dir, 0o750)
		defaults := onDefaultLogger(t)
		logs := &syncBuffer{}
		listens(t, path, slog.New(slog.NewTextHandler(logs, nil)))
		dials(t, path)
		out := logs.String()
		if n := strings.Count(out, "level=WARN"); n != 1 || !strings.Contains(out, "others can reach the socket's directory") {
			t.Errorf("logs %q, want one warning about the reach", out)
		}
		if strings.Contains(out, secretDir) {
			t.Errorf("the warning %q names the directory", out)
		}
		if got := defaults.String(); got != "" {
			t.Errorf("slog.Default got %q, want nothing beside Config.Logger", got)
		}
		wantMode(t, dir, 0o750)
	})
	for _, mode := range []os.FileMode{0o707, 0o770} {
		t.Run(fmt.Sprintf("a %#o directory others can write is refused unchanged", mode), func(t *testing.T) {
			dir, path := secretSock(t)
			modeDir(t, dir, mode)
			refusedWriter(t, path)
			wantMode(t, dir, mode)
		})
	}
	t.Run("a directory under a parent others can write, not sticky, is refused and not made", func(t *testing.T) {
		parent := filepath.Join(shortRoot(t), secretDir)
		modeDir(t, parent, 0o777)
		dir := filepath.Join(parent, "d")
		refusedWriter(t, filepath.Join(dir, "s.sock"))
		absent(t, dir)
	})
	t.Run("a directory made under a sticky parent others can write is served", func(t *testing.T) {
		parent := filepath.Join(shortRoot(t), "shared")
		modeDir(t, parent, 0o777|os.ModeSticky)
		path := filepath.Join(parent, "d", "s.sock")
		listens(t, path, nil)
		dials(t, path)
	})
	t.Run("a lock file others can open, in a directory they can reach, is refused", func(t *testing.T) {
		dir, path := secretSock(t)
		modeDir(t, dir, 0o750)
		if err := os.WriteFile(path+".lock", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path+".lock", 0o644); err != nil {
			t.Fatal(err)
		}
		ln, err := Listen(Config{Path: path, Logger: slog.New(slog.DiscardHandler)})
		if err == nil {
			_ = ln.Close()
			t.Fatal("Listen succeeded, want the lock file refused")
		}
		if !errors.Is(err, filesafe.ErrNoCustody) {
			t.Errorf("Listen: %v, want ErrNoCustody", err)
		}
		noSecret(t, err, "ownersock: socket lock: ")
		absent(t, path)
	})
	t.Run("a lock file granting others read, in a directory only its user can search, is served", func(t *testing.T) {
		dir, path := sockPaths(t)
		modeDir(t, dir, 0o700)
		if err := os.WriteFile(path+".lock", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path+".lock", 0o644); err != nil {
			t.Fatal(err)
		}
		listens(t, path, nil)
		dials(t, path)
	})
	t.Run("a symlinked directory is refused", func(t *testing.T) {
		dir, path := sockPaths(t)
		target := dir + "-target"
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, dir); err != nil {
			t.Fatal(err)
		}
		if _, err := Listen(Config{Path: path}); !errors.Is(err, filesafe.ErrSymlinkTarget) {
			t.Errorf("Listen: %v, want ErrSymlinkTarget", err)
		}
		absent(t, filepath.Join(target, filepath.Base(path)))
	})
	t.Run("a directory of another owner is refused", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("needs root to chown; the mode and symlink cases are its unprivileged witnesses")
		}
		dir, path := sockPaths(t)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(dir, 65534, 65534); err != nil {
			t.Fatal(err)
		}
		if _, err := Listen(Config{Path: path}); !errors.Is(err, filesafe.ErrNotOwned) {
			t.Errorf("Listen: %v, want ErrNotOwned", err)
		}
		absent(t, path)
	})
}

func TestListen_whatIsAlreadyAtThePath(t *testing.T) {
	t.Run("a live socket refuses a second Listen and keeps answering", func(t *testing.T) {
		_, path := sockPaths(t)
		listens(t, path, nil)
		ln, err := Listen(Config{Path: path})
		if err == nil {
			_ = ln.Close()
			t.Fatal("a second Listen on a live socket succeeded, want refused")
		}
		if msg := err.Error(); strings.Contains(msg, path) || !strings.Contains(msg, "already listening") {
			t.Errorf("error %q, want the live-server refusal and no path", msg)
		}
		dials(t, path)
	})
	t.Run("a dead server's socket is replaced", func(t *testing.T) {
		dir, path := sockPaths(t)
		deadSocket(t, dir, path)
		listens(t, path, nil)
		dials(t, path)
	})
	t.Run("a regular file is refused and left as it was", func(t *testing.T) {
		dir, path := sockPaths(t)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("keep me"), 0o600); err != nil {
			t.Fatal(err)
		}
		ln, err := Listen(Config{Path: path})
		if err == nil {
			_ = ln.Close()
			t.Fatal("Listen over a regular file succeeded, want refused")
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != "keep me" {
			t.Errorf("the file reads %q, %v after the refusal; want it untouched", got, err)
		}
	})
	t.Run("a symlink is refused and left as it was", func(t *testing.T) {
		dir, path := sockPaths(t)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		_, live := sockPaths(t)
		listens(t, live, nil)
		if err := os.Symlink(live, path); err != nil {
			t.Fatal(err)
		}
		ln, err := Listen(Config{Path: path})
		if err == nil {
			_ = ln.Close()
			t.Fatal("Listen over a symlink succeeded, want refused")
		}
		if got, err := os.Readlink(path); err != nil || got != live {
			t.Errorf("the link reads %q, %v after the refusal; want it untouched", got, err)
		}
		dials(t, live)
	})
}

// Each racer's bind on a crashed server's socket fails with EADDRINUSE, and
// unserialized, both find it dead, remove it and bind, the first one orphaned.
func TestListen_ConcurrentStartsOnADeadSocketHaveOneWinner(t *testing.T) {
	for i := range 200 {
		dir, path := sockPaths(t)
		deadSocket(t, dir, path)
		var (
			wg  sync.WaitGroup
			lns [2]net.Listener
		)
		start := make(chan struct{})
		for j := range lns {
			wg.Go(func() {
				<-start
				lns[j], _ = Listen(Config{Path: path, Logger: slog.New(slog.DiscardHandler)})
			})
		}
		close(start)
		wg.Wait()
		won := 0
		for _, ln := range lns {
			if ln != nil {
				won++
				_ = ln.Close()
			}
		}
		if won != 1 {
			t.Fatalf("iteration %d: %d of two racing starts bound, want 1", i, won)
		}
	}
}

func withProbeDial(t *testing.T, f func(ctx context.Context, network, addr string) (net.Conn, error)) {
	t.Helper()
	old := probeDial
	probeDial = f
	t.Cleanup(func() { probeDial = old })
}

func dialFailure(cause error) error {
	return &net.OpError{Op: "dial", Net: "unix", Err: cause}
}

func TestListen_whatTheProbeFinds(t *testing.T) {
	t.Run("a socket its server removed after the first bind is bound", func(t *testing.T) {
		dir, path := sockPaths(t)
		deadSocket(t, dir, path)
		withProbeDial(t, func(context.Context, string, string) (net.Conn, error) {
			if err := os.Remove(path); err != nil {
				t.Errorf("removing the socket as its closing server would: %v", err)
			}
			return nil, dialFailure(os.NewSyscallError("connect", syscall.ENOENT))
		})
		listens(t, path, nil)
		dials(t, path)
	})
	for name, c := range map[string]struct {
		cause, want error
		says        string
	}{
		"a full backlog":           {os.NewSyscallError("connect", syscall.EAGAIN), ErrServerRunning, "ownersock: a server is already listening"},
		"a socket of another kind": {os.NewSyscallError("connect", syscall.EPROTOTYPE), ErrServerRunning, "ownersock: a server is already listening"},
		"a timeout":                {os.ErrDeadlineExceeded, os.ErrDeadlineExceeded, "ownersock: probing the socket"},
	} {
		t.Run(name+" refuses start and removes nothing", func(t *testing.T) {
			dir, path := sockPaths(t)
			deadSocket(t, dir, path)
			withProbeDial(t, func(context.Context, string, string) (net.Conn, error) {
				return nil, dialFailure(c.cause)
			})
			ln, err := Listen(Config{Path: path})
			if err == nil {
				_ = ln.Close()
				t.Fatal("Listen succeeded, want refused")
			}
			if !errors.Is(err, c.want) {
				t.Errorf("Listen: %v, want it to match %v", err, c.want)
			}
			if msg := err.Error(); strings.Contains(msg, path) || !strings.HasPrefix(msg, c.says) {
				t.Errorf("Listen: %q, want %q and no path", msg, c.says)
			}
			if fi, err := os.Lstat(path); err != nil || fi.Mode().Type() != fs.ModeSocket {
				t.Errorf("Lstat after the refusal: %v, %v; want the socket left in place", fi, err)
			}
		})
	}
}

func TestListen_closeRemovesTheSocket(t *testing.T) {
	_, path := sockPaths(t)
	ln := listens(t, path, nil)
	if err := ln.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	absent(t, path)
}

func TestListen_hidesTheUncheckedAccept(t *testing.T) {
	_, path := sockPaths(t)
	ln := listens(t, path, nil)
	if _, ok := ln.(interface {
		AcceptUnix() (*net.UnixConn, error)
	}); ok {
		t.Error("the listener exposes AcceptUnix, which skips the peer check")
	}
	if got := ln.Addr().String(); got != path {
		t.Errorf("Addr() = %q, want %q", got, path)
	}
}

// TestListen_chmodStaysInTheDirectory swaps the bound socket's name for a
// symlink to a file outside the socket's directory before the chmod, as a
// writer of that directory could. The chmod must not reach the file.
func TestListen_chmodStaysInTheDirectory(t *testing.T) {
	dir, path := sockPaths(t)
	outside := filepath.Join(filepath.Dir(dir), "outside")
	if err := os.WriteFile(outside, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outside, 0o644); err != nil {
		t.Fatal(err)
	}
	old := chmod
	chmod = func(root *os.Root, name string, mode os.FileMode) error {
		if err := os.Remove(path); err != nil {
			return err
		}
		if err := os.Symlink(outside, path); err != nil {
			return err
		}
		return old(root, name, mode)
	}
	t.Cleanup(func() { chmod = old })
	if ln, err := Listen(Config{Path: path}); err == nil {
		_ = ln.Close()
		t.Error("Listen succeeded with the socket's name swapped for a symlink out of its directory, want the chmod refused")
	}
	fi, err := os.Stat(outside)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("the outside file's mode is %v, want 0644 untouched", fi.Mode().Perm())
	}
}
