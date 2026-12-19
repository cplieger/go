//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package sealed

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/filesafe"
)

// newRecorder returns a logger that keeps its lines in the recorder.
func newRecorder() (*logRecorder, KeyFileOption) {
	h := new(logRecorder)
	return h, WithLogger(slog.New(h))
}

// TestWithLoggerOpens checks the WithLogger godoc for both opens: with a
// logger passed, a key file at 0640 in a key directory at 0750 logs its two
// sealed.file.reachable lines there, the directory first, and nothing on
// slog.Default; OpenKeyFile's write of the file it read adds no filesafe
// line (one line per finding), and OpenKeyFileReadOnly ignores
// WithLongestTTL. Serial: it swaps slog.Default.
func TestWithLoggerOpens(t *testing.T) {
	t.Run("OpenKeyFile", func(t *testing.T) {
		path, want := reachableFixture(t)
		def := recordDefault(t)
		rec, opt := newRecorder()
		f, err := OpenKeyFile(t.Context(), path, WithLongestTTL(time.Hour), opt)
		if err != nil {
			t.Fatalf("OpenKeyFile: %v", err)
		}
		t.Cleanup(func() { _ = f.Close() })
		if got := rec.got(); !slices.Equal(got, want) {
			t.Errorf("the passed logger received\n%q\nwant\n%q", got, want)
		}
		if got := def.got(); len(got) != 0 {
			t.Errorf("slog.Default received %q, want nothing", got)
		}
	})
	t.Run("OpenKeyFileReadOnly", func(t *testing.T) {
		path, want := reachableFixture(t)
		def := recordDefault(t)
		rec, opt := newRecorder()
		o, err := OpenKeyFileReadOnly(t.Context(), path, WithLongestTTL(time.Hour), nil, opt)
		if err != nil || o == nil {
			t.Fatalf("OpenKeyFileReadOnly = an Opener %v, %v; want one", o != nil, err)
		}
		if got := rec.got(); !slices.Equal(got, want) {
			t.Errorf("the passed logger received\n%q\nwant\n%q", got, want)
		}
		if got := def.got(); len(got) != 0 {
			t.Errorf("slog.Default received %q, want nothing", got)
		}
	})
	t.Run("the last WithLogger wins", func(t *testing.T) {
		path, want := reachableFixture(t)
		first, opt1 := newRecorder()
		last, opt2 := newRecorder()
		if _, err := OpenKeyFileReadOnly(t.Context(), path, opt1, opt2); err != nil {
			t.Fatalf("OpenKeyFileReadOnly: %v", err)
		}
		if got := first.got(); len(got) != 0 {
			t.Errorf("the first logger received %q, want nothing", got)
		}
		if got := last.got(); !slices.Equal(got, want) {
			t.Errorf("the last logger received\n%q\nwant\n%q", got, want)
		}
	})
}

// TestWithLoggerCreate checks that the KeyFile's logger reaches the
// warnings of the filesafe calls Create makes: a key directory Create finds
// at 0750 is judged by EnsurePrivateDir, whose warning lands on the passed
// logger with filesafe's reach, and sealed adds no line of its own for it.
// Serial: it swaps slog.Default.
func TestWithLoggerCreate(t *testing.T) {
	dir := filepath.Join(privateDir(t), "keys")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	r := dirReach(t, dir)
	if r == nil {
		t.Fatal("fixture invalid: filesafe shows no reach for a directory at 0750")
	}
	def := recordDefault(t)
	rec, opt := newRecorder()
	f := openKeyless(t, filepath.Join(dir, "sealing.key"), opt)
	if err := f.Create(t.Context()); err != nil {
		t.Fatalf("Create: %v", err)
	}
	var dirLines []string
	for _, l := range rec.got() {
		if strings.HasPrefix(l, "WARN filesafe: ") && strings.Contains(l, "directory") {
			dirLines = append(dirLines, l)
		}
	}
	if len(dirLines) != 1 || !strings.HasSuffix(dirLines[0], " reach="+r.String()) {
		t.Errorf("the passed logger's filesafe directory lines = %q, want one with reach %q", dirLines, r.String())
	}
	if got := rec.sealedLines(); len(got) != 0 {
		t.Errorf("sealed logged %q for the key directory filesafe judged, want nothing", got)
	}
	if got := def.got(); len(got) != 0 {
		t.Errorf("slog.Default received %q, want nothing", got)
	}
}

// TestWithLoggerRotation checks that a KeyFile keeps its logger for
// RunRotateKey: a rotation directory the run finds at 0750 gets one
// sealed.file.reachable line on the KeyFile's logger, and nothing reaches
// slog.Default. Serial: it swaps slog.Default.
func TestWithLoggerRotation(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	rec, opt := newRecorder()
	f := createKeyFile(t, path, opt)
	rot := path + rotationSuffix
	if err := os.Mkdir(rot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(rot, 0o750); err != nil {
		t.Fatal(err)
	}
	want := []string{reachLine("rotation_dir", dirReach(t, rot))}
	def := recordDefault(t)
	h := newAtRestHolder(t, f.Sealer(), "x")
	if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 0 || errOut != "" {
		t.Fatalf("RunRotateKey: exit %d, stderr %q; want 0 and nothing", code, errOut)
	}
	if got := rec.sealedLines(); !slices.Equal(got, want) {
		t.Errorf("the KeyFile's logger received sealed lines\n%q\nwant\n%q", got, want)
	}
	if got := def.got(); len(got) != 0 {
		t.Errorf("slog.Default received %q, want nothing", got)
	}
}

// TestNoLoggerReadsDefaultAtEachLine checks "A nil l, or no WithLogger,
// means slog.Default(), read again for each line": a KeyFile opened with no
// logger,
// or a nil one, logs a rotation's line on the slog.Default set after the
// open, not the one in place at it. Serial: it swaps slog.Default.
func TestNoLoggerReadsDefaultAtEachLine(t *testing.T) {
	for name, opts := range map[string][]KeyFileOption{"no WithLogger": nil, "WithLogger(nil)": {WithLogger(nil)}} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			atOpen := recordDefault(t)
			f := createKeyFile(t, path, opts...)
			rot := path + rotationSuffix
			if err := os.Mkdir(rot, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(rot, 0o750); err != nil {
				t.Fatal(err)
			}
			want := []string{reachLine("rotation_dir", dirReach(t, rot))}
			later := recordDefault(t)
			h := newAtRestHolder(t, f.Sealer(), "x")
			if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 0 || errOut != "" {
				t.Fatalf("RunRotateKey: exit %d, stderr %q; want 0 and nothing", code, errOut)
			}
			if got := later.sealedLines(); !slices.Equal(got, want) {
				t.Errorf("the later slog.Default received sealed lines\n%q\nwant\n%q", got, want)
			}
			if got := atOpen.sealedLines(); len(got) != 0 {
				t.Errorf("the slog.Default of the open received %q, want no sealed line", got)
			}
		})
	}
}

// TestRotationReachOncePerCall checks the rotation directory's one line per
// finding: in one call, a record and a copy found at 0640 are logged once
// each however often the call reads them, and a file the call wrote itself
// is not logged on its read back, since filesafe's write reported it.
func TestRotationReachOncePerCall(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	rec, opt := newRecorder()
	f := createKeyFile(t, path, opt)
	data, ids, err := f.keyFileBytes(t.Context())
	if err != nil {
		t.Fatalf("keyFileBytes: %v", err)
	}
	copyName := beforePrefix + ids.Current
	d := openRotation(t, f)
	if err := d.takeCopy(t.Context(), copyName, data, ids); err != nil {
		t.Fatalf("takeCopy: %v", err)
	}
	if err := d.write(t.Context(), recordName, []byte("not a record\n")); err != nil {
		t.Fatalf("write the record: %v", err)
	}
	if _, _, err := d.readRecord(t.Context()); err == nil {
		t.Fatal("readRecord parsed the fixture's record, want errRecordFormat")
	}
	if got := rec.sealedLines(); len(got) != 0 {
		t.Fatalf("reading back what the call wrote logged %q, want nothing", got)
	}
	d.Close()
	rot := path + rotationSuffix
	for _, name := range []string{copyName, recordName} {
		if err := os.Chmod(filepath.Join(rot, name), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	var want []string
	if r := dirReach(t, rot); r != nil {
		want = append(want, reachLine("rotation_dir", r))
	}
	want = append(want,
		reachLine("rotation_record", fileReach(t, filepath.Join(rot, recordName))),
		reachLine("rotation_copy", fileReach(t, filepath.Join(rot, copyName))))
	d2 := openRotation(t, f)
	for range 2 {
		_, _, _ = d2.readRecord(t.Context())
		if found, err := d2.checkCopy(t.Context(), copyName, ids, nil); err != nil || !found {
			t.Fatalf("checkCopy = %v, %v; want found, nil", found, err)
		}
	}
	if _, err := d2.openCopy(t.Context(), copyName, ids); err != nil {
		t.Fatalf("openCopy: %v", err)
	}
	if got := rec.sealedLines(); !slices.Equal(got, want) {
		t.Errorf("the KeyFile's logger received sealed lines\n%q\nwant\n%q", got, want)
	}
}

// TestOpenLogsTheRewritesOwnReach checks that the open's write of the key
// file it read, whose filesafe warning goes to a discard logger, still
// reports its own finding: a rewritten file whose reach differs from the one
// read gets a second key_file line on the passed logger. The fixture's write
// reports a reach for the other class, as on a filesystem that keeps an
// inherited grant.
func TestOpenLogsTheRewritesOwnReach(t *testing.T) {
	for _, durable := range []bool{true, false} {
		t.Run(map[bool]string{true: "durable", false: "published, not durable"}[durable], func(t *testing.T) {
			path := writeKeyFile(t, privateDir(t), keyFileText(t, "one key"), 0o600)
			want := reachLines(t, path)
			rewritten := &filesafe.Reach{Kind: filesafe.ReachFile, Principals: filesafe.PrincipalOtherBits}
			stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
				res, err := filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
				res.Reach = rewritten
				res.Durable = res.Durable && durable
				return res, err
			})
			rec, opt := newRecorder()
			f, err := OpenKeyFile(t.Context(), path, opt)
			if f != nil {
				t.Cleanup(func() { _ = f.Close() })
			}
			if durable && err != nil || !durable && !errors.Is(err, ErrNotDurable) {
				t.Fatalf("OpenKeyFile = %v; want %v", err, map[bool]string{true: "nil", false: "ErrNotDurable"}[durable])
			}
			want = append(want, reachLine("key_file", rewritten))
			if got := rec.sealedLines(); !slices.Equal(got, want) {
				t.Errorf("the passed logger received sealed lines\n%q\nwant\n%q", got, want)
			}
		})
	}
}

// TestWithLoggerFilesafeLines checks that filesafe's own warnings from the
// calls sealed makes reach the KeyFile's logger and never slog.Default, at a
// first-start Create (the key directory it makes and the key file it
// writes), RunRotateKey and RetireKey. Off Linux filesafe reports every new
// object's reach as unproven, so there the passed logger must receive them;
// on Linux the objects sealed makes are owner-only and filesafe stays
// silent. Serial: it swaps slog.Default.
func TestWithLoggerFilesafeLines(t *testing.T) {
	// needLines checks slog.Default stayed empty and, off Linux, that the
	// passed logger received filesafe's warning for the files sealed wrote
	// and one for each of the dirs directories it made.
	needLines := func(t *testing.T, rec, def *logRecorder, step string, dirs int) {
		t.Helper()
		if got := def.got(); len(got) != 0 {
			t.Errorf("%s: slog.Default received %q, want nothing", step, got)
		}
		if runtime.GOOS == "linux" {
			return
		}
		var gotDirs, files int
		for _, l := range rec.got() {
			switch {
			case strings.HasPrefix(l, "WARN filesafe: private directory "):
				gotDirs++
			case strings.HasPrefix(l, "WARN filesafe: private file "):
				files++
			}
		}
		if files == 0 || gotDirs != dirs {
			t.Errorf("%s: the passed logger received %d directory and %d file warnings from filesafe, want %d and at least one", step, gotDirs, files, dirs)
		}
	}
	t.Run("Create and RunRotateKey", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "keys", "sealing.key")
		def := recordDefault(t)
		rec, opt := newRecorder()
		f := openKeyless(t, path, opt)
		if err := f.Create(t.Context()); err != nil {
			t.Fatalf("Create: %v", err)
		}
		needLines(t, rec, def, "Create", 1)
		rot, ropt := newRecorder()
		f = reopen(t, f, path, ropt)
		h := newAtRestHolder(t, f.Sealer(), "x")
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 0 || errOut != "" {
			t.Fatalf("RunRotateKey: exit %d, stderr %q; want 0 and nothing", code, errOut)
		}
		needLines(t, rot, def, "RunRotateKey", 1)
	})
	t.Run("RetireKey", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := rotatedForRetire(t, "a")
			rec, opt := newRecorder()
			fx.f = reopen(t, fx.f, fx.path, opt)
			def := recordDefault(t)
			pastWait()
			if _, err := RetireKey(t.Context(), fx.input()); err != nil {
				t.Fatalf("RetireKey: %v", err)
			}
			needLines(t, rec, def, "RetireKey", 0)
		})
	})
}
