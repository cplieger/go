//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package sealed

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cplieger/go/filesafe"
)

// logRecorder is a slog.Handler that keeps each record as one line: its
// level, message and attributes in order, as "WARN msg k=v k=v".
type logRecorder struct {
	mu    sync.Mutex
	lines []string
}

func (*logRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (h *logRecorder) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	b.WriteString(r.Level.String() + " " + r.Message)
	r.Attrs(func(a slog.Attr) bool {
		fmt.Fprintf(&b, " %s=%s", a.Key, a.Value)
		return true
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lines = append(h.lines, b.String())
	return nil
}

func (h *logRecorder) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *logRecorder) WithGroup(string) slog.Handler { return h }

// got returns the lines h kept, in order.
func (h *logRecorder) got() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.lines)
}

// sealedLines returns the sealed.file.reachable lines h kept, in order.
func (h *logRecorder) sealedLines() []string {
	var out []string
	for _, l := range h.got() {
		if strings.HasPrefix(l, "WARN sealed.file.reachable ") {
			out = append(out, l)
		}
	}
	return out
}

// recordDefault points slog.Default at a new recorder until the test ends.
func recordDefault(t *testing.T) *logRecorder {
	t.Helper()
	h := new(logRecorder)
	prev := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return h
}

// reachLine is the sealed.file.reachable line for the object file names
// whose reach filesafe reports as r.
func reachLine(file string, r *filesafe.Reach) string {
	return "WARN sealed.file.reachable file=" + file + " reach=" + r.String()
}

// dirReach is filesafe's verdict on the directory dir, the oracle a
// sealed line must repeat.
func dirReach(t *testing.T, dir string) *filesafe.Reach {
	t.Helper()
	r, err := filesafe.CheckDataDir(dir)
	if err != nil {
		t.Fatalf("CheckDataDir: %v", err)
	}
	return r
}

// fileReach is filesafe's verdict on the file at path, read from an open
// descriptor as sealed reads it.
func fileReach(t *testing.T, path string) *filesafe.Reach {
	t.Helper()
	f, err := os.Open(path) // #nosec G304 -- the test's own fixture
	if err != nil {
		t.Fatalf("open the fixture: %v", err)
	}
	defer func() { _ = f.Close() }()
	r, err := filesafe.ReachOf(f)
	if err != nil {
		t.Fatalf("ReachOf: %v", err)
	}
	return r
}

// reachLines is what an open of the key file at path logs: one line for
// its directory, then one for the file, for each that filesafe shows others
// can reach.
func reachLines(t *testing.T, path string) []string {
	t.Helper()
	var want []string
	if r := dirReach(t, filepath.Dir(path)); r != nil {
		want = append(want, reachLine("key_dir", r))
	}
	if r := fileReach(t, path); r != nil {
		want = append(want, reachLine("key_file", r))
	}
	return want
}

// reachableFixture writes a key file at 0640 in a key directory at 0750,
// which the group can reach, and returns its path and the two lines an
// open of it logs. A fixture filesafe shows owner-only fails the test.
func reachableFixture(t *testing.T) (path string, want []string) {
	t.Helper()
	dir := filepath.Join(privateDir(t), "keys")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("mkdir the key directory: %v", err)
	}
	path = writeKeyFile(t, dir, keyFileText(t, "one key"), 0o640)
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatalf("chmod the key directory: %v", err)
	}
	if want = reachLines(t, path); len(want) != 2 {
		t.Fatalf("fixture invalid: filesafe reports %q, want a reach for the directory and the file", want)
	}
	return path, want
}

// checkMode checks that the file at path has the permission bits want.
func checkMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if got := fi.Mode().Perm(); got != want {
		t.Errorf("%s mode = %#o, want %#o", filepath.Base(path), got, want)
	}
}

// TestReachIsLoggedNotRefused checks the ErrUnsafeKeyFile godoc's "Who else
// can reach a key file or directory is never refused" with no logger
// passed: both opens of a key file at 0640 in a key directory at 0750
// succeed, and slog.Default receives one sealed.file.reachable line for
// each, the directory first, with filesafe's reach and no path. OpenKeyFile
// writes the file again at its 0640 and adds no line for it, since its read
// logged it (one line per finding). Serial: it swaps slog.Default.
func TestReachIsLoggedNotRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		open func(ctx context.Context, path string) error
	}{
		{"OpenKeyFile", func(ctx context.Context, path string) error {
			f, err := OpenKeyFile(ctx, path)
			if err == nil {
				err = f.Close()
			}
			return err
		}},
		{"OpenKeyFileReadOnly", func(ctx context.Context, path string) error {
			o, err := OpenKeyFileReadOnly(ctx, path)
			if err == nil && o == nil {
				return fmt.Errorf("a nil Opener with no error")
			}
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, want := reachableFixture(t)
			logged := recordDefault(t)
			if err := tc.open(t.Context(), path); err != nil {
				t.Fatalf("open a key file others can reach: %v; want it opened", err)
			}
			if got := logged.got(); !slices.Equal(got, want) {
				t.Errorf("slog.Default received\n%q\nwant\n%q", got, want)
			}
			for _, l := range logged.got() {
				if strings.Contains(l, filepath.Dir(path)) {
					t.Errorf("line %q names a path", l)
				}
			}
			checkMode(t, path, 0o640)
		})
	}
}

// TestReachableModesOpen checks that no mode refuses a key file or key
// directory: each mode below (group or other access, owner execute,
// setuid, sticky; a key directory at 0755) opens with both opens, and logs
// exactly the lines filesafe's own verdicts call for. OpenKeyFile keeps
// the file's permission bits. Serial: it swaps slog.Default.
func TestReachableModesOpen(t *testing.T) {
	text := keyFileText(t, "one key")
	for _, tc := range []struct {
		name    string
		mode    os.FileMode
		dirMode os.FileMode
		reach   bool // the fixture must show a reach
	}{
		{"mode 0640", 0o640, 0o700, true},
		{"mode 0604", 0o604, 0o700, true},
		{"mode 0700", 0o700, 0o700, false},
		{"mode 04600", 0o600 | os.ModeSetuid, 0o700, false},
		{"mode 01600", 0o600 | os.ModeSticky, 0o700, false},
		{"directory 0755", 0o600, 0o755, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, open := range []string{"OpenKeyFile", "OpenKeyFileReadOnly"} {
				t.Run(open, func(t *testing.T) {
					dir := filepath.Join(privateDir(t), "keys")
					if err := os.Mkdir(dir, 0o700); err != nil {
						t.Fatal(err)
					}
					if tc.mode&os.ModeSticky != 0 && runtime.GOOS != "linux" && os.Geteuid() != 0 {
						t.Skip("only Linux lets a user other than root set the sticky bit on a file (chmod(2): EFTYPE on macOS and the BSDs, cleared on illumos)")
					}
					path := writeKeyFile(t, dir, text, tc.mode)
					fi, lerr := os.Lstat(path)
					if lerr != nil {
						t.Fatal(lerr)
					}
					const special = os.ModeSetuid | os.ModeSticky
					if got := fi.Mode() & special; got != tc.mode&special {
						t.Fatalf("fixture invalid: the key file's special bits are %v, want %v", got, tc.mode&special)
					}
					if err := os.Chmod(dir, tc.dirMode); err != nil {
						t.Fatal(err)
					}
					want := reachLines(t, path)
					if tc.reach && len(want) == 0 {
						t.Fatal("fixture invalid: filesafe shows no reach")
					}
					logged := recordDefault(t)
					var err error
					if open == "OpenKeyFile" {
						var f *KeyFile
						if f, err = OpenKeyFile(t.Context(), path); err == nil {
							err = f.Close()
						}
					} else {
						_, err = OpenKeyFileReadOnly(t.Context(), path)
					}
					if err != nil {
						t.Fatalf("%s: %v; want it opened", open, err)
					}
					if got := logged.got(); !slices.Equal(got, want) {
						t.Errorf("slog.Default received\n%q\nwant\n%q", got, want)
					}
					checkMode(t, path, tc.mode.Perm())
				})
			}
		})
	}
}
