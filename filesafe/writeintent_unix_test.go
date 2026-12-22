//go:build !windows

package filesafe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// stubEnforceMode makes enforceMode behave like a filesystem whose inherited
// ACL widens every requested mode, restoring the real one on test end. The
// returned func reports the modes it was asked for, in call order. Callers
// must not use t.Parallel: package state.
func stubEnforceMode(t *testing.T) func() []os.FileMode {
	t.Helper()
	orig := enforceMode
	t.Cleanup(func() { enforceMode = orig })
	var asked []os.FileMode
	enforceMode = func(f *os.File, want os.FileMode, name string) (os.FileMode, error) {
		asked = append(asked, want)
		stored := want | 0o070
		return stored, &ModeNotStoredError{name: new(f.Name()), Requested: want, Stored: stored}
	}
	return func() []os.FileMode { return asked }
}

// stubChmodErrno makes enforceMode fail as an fchmod refused with errno.
func stubChmodErrno(t *testing.T, errno syscall.Errno) {
	t.Helper()
	orig := enforceMode
	t.Cleanup(func() { enforceMode = orig })
	enforceMode = func(f *os.File, _ os.FileMode, _ string) (os.FileMode, error) {
		return 0, &fs.PathError{Op: "chmod", Path: f.Name(), Err: errno}
	}
}

func TestWriteFile_WithoutWithMode_TheUmaskDecidesTheMode(t *testing.T) {
	cases := []struct {
		name string
		mask int
		want os.FileMode
	}{
		{name: "umask077", mask: 0o077, want: 0o600},
		{name: "umask022", mask: 0o022, want: 0o644},
		{name: "umask002", mask: 0o002, want: 0o664},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withUmask(t, tc.mask)
			path := filepath.Join(t.TempDir(), "f.txt")
			if _, err := WriteFile(t.Context(), path, []byte("x")); err != nil {
				t.Fatalf("WriteFile(no options) under umask %#o = %v", tc.mask, err)
			}
			fi, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := fi.Mode().Perm(); got != tc.want {
				t.Errorf("WriteFile(no options) under umask %#o published mode %#o, want %#o", tc.mask, got, tc.want)
			}
		})
	}
}

// The observation runs inside the reader the engine pulls from, between
// creating the staging file and finalizing it.
func TestWrite_WithoutWithMode_StagingFileIsCreatedLikeOSCreate(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	target := filepath.Join(dir, "page.html")

	var (
		observedName string
		observedMode os.FileMode
	)
	probe := readerFunc(func(p []byte) (int, error) {
		if observedName == "" {
			observedName, observedMode = tempInDir(t, dir, "page.html")
		}
		return strings.NewReader("").Read(p)
	})
	if _, err := WriteReader(t.Context(), target, io.MultiReader(strings.NewReader("<p>hi</p>"), probe)); err != nil {
		t.Fatalf("WriteReader: %v", err)
	}
	if observedName == "" {
		t.Fatal("the probe never ran, so nothing was observed mid-write")
	}
	if observedMode != 0o644 {
		t.Errorf("staging file %s was mode %#o mid-write under umask 022, want 0644", observedName, observedMode)
	}
}

// writeEntryPoint runs one write entry point against dir/target.txt, writing
// "new".
type writeEntryPoint struct {
	run  func(ctx context.Context, dir string, opts ...WriteOption) error
	name string
}

func writeEntryPoints() []writeEntryPoint {
	const name = "target.txt"
	inRoot := func(dir string, fn func(root *os.Root) error) error {
		root, err := os.OpenRoot(dir)
		if err != nil {
			return err
		}
		defer root.Close()
		return fn(root)
	}
	commit := func(ctx context.Context, pf *PendingFile, err error) error {
		if err != nil {
			return err
		}
		defer func() { _ = pf.Cleanup() }()
		if _, err := pf.Write([]byte("new")); err != nil {
			return err
		}
		_, err = pf.Commit(ctx)
		return err
	}
	return []writeEntryPoint{
		{name: "WriteFile", run: func(ctx context.Context, dir string, opts ...WriteOption) error {
			_, err := WriteFile(ctx, filepath.Join(dir, name), []byte("new"), opts...)
			return err
		}},
		{name: "WriteReader", run: func(ctx context.Context, dir string, opts ...WriteOption) error {
			_, err := WriteReader(ctx, filepath.Join(dir, name), strings.NewReader("new"), opts...)
			return err
		}},
		{name: "NewPendingFile", run: func(ctx context.Context, dir string, opts ...WriteOption) error {
			pf, err := NewPendingFile(ctx, filepath.Join(dir, name), opts...)
			return commit(ctx, pf, err)
		}},
		{name: "WriteFileInRoot", run: func(ctx context.Context, dir string, opts ...WriteOption) error {
			return inRoot(dir, func(root *os.Root) error {
				_, err := WriteFileInRoot(ctx, root, name, []byte("new"), opts...)
				return err
			})
		}},
		{name: "WriteReaderInRoot", run: func(ctx context.Context, dir string, opts ...WriteOption) error {
			return inRoot(dir, func(root *os.Root) error {
				_, err := WriteReaderInRoot(ctx, root, name, strings.NewReader("new"), opts...)
				return err
			})
		}},
		{name: "NewPendingFileInRoot", run: func(ctx context.Context, dir string, opts ...WriteOption) error {
			return inRoot(dir, func(root *os.Root) error {
				pf, err := NewPendingFileInRoot(ctx, root, name, opts...)
				return commit(ctx, pf, err)
			})
		}},
	}
}

func seedTarget(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatalf("Setup: seed target: %v", err)
	}
	return path
}

func TestWrite_WithoutWithMode_SucceedsOnAWideningFilesystem(t *testing.T) {
	for _, ep := range writeEntryPoints() {
		t.Run(ep.name, func(t *testing.T) {
			asked := stubEnforceMode(t)
			dir := t.TempDir()
			path := seedTarget(t, dir)
			if err := ep.run(t.Context(), dir); err != nil {
				t.Fatalf("%s(no WithMode) on a widening filesystem = %v, want nil", ep.name, err)
			}
			if got := asked(); len(got) != 0 {
				t.Errorf("%s(no WithMode) asked enforceMode for %#o, want no mode enforced", ep.name, got)
			}
			assertContent(t, path, "new")
			assertNoTempLeak(t, dir)
		})
	}
}

// On a filesystem that stores no mode a WithMode write publishes, asking for
// 0600 on the staging file and again as the final mode, and warns once with
// the reach it could not show. Serial: captureDefault.
func TestWrite_WithMode_PublishesOnAWideningFilesystem(t *testing.T) {
	for _, ep := range writeEntryPoints() {
		t.Run(ep.name, func(t *testing.T) {
			asked := stubEnforceMode(t)
			logged := captureDefault(t)
			dir := t.TempDir()
			path := seedTarget(t, dir)
			if err := ep.run(t.Context(), dir, WithMode(0o600)); err != nil {
				t.Fatalf("%s(WithMode(0o600)) on a widening filesystem = %v, want nil", ep.name, err)
			}
			if got := asked(); !slices.Equal(got, []os.FileMode{0o600, 0o600}) {
				t.Errorf("%s(WithMode(0o600)) asked enforceMode for %#o, want [0600 0600] (staging, then final)", ep.name, got)
			}
			assertContent(t, path, "new")
			assertWarnedReach(t, logged, warnPrivateFile, unprovenAt(t, path))
			assertNoTempLeak(t, dir)
		})
	}
}

// A final chmod that fails for a reason other than reach fails the write at
// PhaseTempChmod and leaves the target as it was.
func TestWriteFile_WithMode_FailedFinalChmodFailsAtPhaseTempChmod(t *testing.T) {
	orig := enforceMode
	t.Cleanup(func() { enforceMode = orig })
	enforceMode = func(f *os.File, want os.FileMode, name string) (os.FileMode, error) {
		if want == 0o600 {
			return orig(f, want, name)
		}
		return 0, &fs.PathError{Op: "chmod", Path: f.Name(), Err: syscall.EIO}
	}
	dir := t.TempDir()
	path := seedTarget(t, dir)
	_, err := WriteFile(t.Context(), path, []byte("new"), WithMode(0o640))
	if we, ok := errors.AsType[*WriteError](err); !ok || we.Phase != PhaseTempChmod || !errors.Is(err, syscall.EIO) {
		t.Fatalf("WriteFile(WithMode(0o640)) with the final chmod failing = %v, want a *WriteError at PhaseTempChmod matching EIO", err)
	}
	assertContent(t, path, "old")
	assertNoTempLeak(t, dir)
}

func TestProbeWritable_FollowsTheWriteModeRule(t *testing.T) {
	t.Run("without_WithMode", func(t *testing.T) {
		asked := stubEnforceMode(t)
		dir := t.TempDir()
		res, err := ProbeWritable(t.Context(), dir)
		if err != nil || !res.OK() || res.Reach != nil {
			t.Fatalf("ProbeWritable(no WithMode) on a widening filesystem = %+v, %v; want OK with no reach", res, err)
		}
		if got := asked(); len(got) != 0 {
			t.Errorf("ProbeWritable(no WithMode) asked enforceMode for %#o, want no mode enforced", got)
		}
		assertNoTempLeak(t, dir)
	})
	t.Run("with_WithMode", func(t *testing.T) {
		asked := stubEnforceMode(t)
		logged := captureDefault(t)
		dir := t.TempDir()
		res, err := ProbeWritable(t.Context(), dir, WithMode(0o600))
		if err != nil || !res.OK() || res.Reach == nil || res.Reach.Kind != ReachUnproven {
			t.Fatalf("ProbeWritable(WithMode(0o600)) on a widening filesystem = %+v, %v; want OK with ReachUnproven", res, err)
		}
		if got := asked(); !slices.Equal(got, []os.FileMode{0o600, 0o600}) {
			t.Errorf("ProbeWritable(WithMode(0o600)) asked enforceMode for %#o, want [0600 0600] (staging, then final)", got)
		}
		assertWarnedReach(t, logged, warnPrivateFile, res.Reach)
		assertNoTempLeak(t, dir)
	})
	t.Run("a failed final chmod", func(t *testing.T) {
		orig := enforceMode
		t.Cleanup(func() { enforceMode = orig })
		enforceMode = func(f *os.File, want os.FileMode, name string) (os.FileMode, error) {
			if want == 0o600 {
				return orig(f, want, name)
			}
			return 0, &fs.PathError{Op: "chmod", Path: f.Name(), Err: syscall.EIO}
		}
		dir := t.TempDir()
		res, err := ProbeWritable(t.Context(), dir, WithMode(0o640))
		if err != nil || res.Phase != ProbePhaseChmod || !errors.Is(res.Err, syscall.EIO) || res.Reach != nil {
			t.Errorf("ProbeWritable(WithMode(0o640)) with the final chmod failing = %+v, %v; want ProbePhaseChmod matching EIO, no reach", res, err)
		}
		if res.Leaked {
			t.Error("the probe file leaked, want it removed")
		}
		assertNoTempLeak(t, dir)
	})
}

// The probe sets the final mode before its sync, so it reports the reach the
// real write publishes (WithMode(0o644): group and other read), and WithMode
// warns it while WithDataMode does not. Serial: captureDefault.
func TestProbeWritable_ReportsTheReachTheWriteWould(t *testing.T) {
	for name, tc := range map[string]struct {
		opt   WriteOption
		warns bool
	}{
		"WithMode":     {opt: WithMode(0o644), warns: true},
		"WithDataMode": {opt: WithDataMode(0o644)},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "f")
			if _, err := WriteFile(t.Context(), path, []byte("x"), tc.opt); err != nil {
				t.Fatal(err)
			}
			want := fileReach(t, path)
			if want == nil {
				t.Fatal("CheckDataFile(0644) = nil, want group or other reach")
			}
			logged := captureDefault(t)
			res, err := ProbeWritable(t.Context(), dir, tc.opt)
			if err != nil || !res.OK() || !sameReach(res.Reach, want) {
				t.Errorf("ProbeWritable = %+v, %v; want OK with Reach %v", res, err, want)
			}
			if !tc.warns {
				want = nil
			}
			assertWarnedReach(t, logged, warnPrivateFile, want)
		})
	}
}

func TestWrite_WithMkdirModeButNoWithMode_EnforcesTheDirectoryOnly(t *testing.T) {
	t.Run("widening_filesystem", func(t *testing.T) {
		asked := stubEnforceMode(t)
		path := filepath.Join(t.TempDir(), "sub", "f.txt")
		_, err := WriteFile(t.Context(), path, []byte("x"), WithMkdirMode(0o750))
		if !errors.Is(err, ErrModeNotStored) {
			t.Fatalf("WriteFile(WithMkdirMode(0o750)) on a widening filesystem = %v, want errors.Is ErrModeNotStored", err)
		}
		if got := asked(); len(got) != 1 || got[0] != 0o750 {
			t.Errorf("enforceMode asked for %#o, want exactly [0750] (the created directory)", got)
		}
	})
	t.Run("umask077", func(t *testing.T) {
		withUmask(t, 0o077)
		dir := t.TempDir()
		path := filepath.Join(dir, "sub", "f.txt")
		if _, err := WriteFile(t.Context(), path, []byte("x"), WithMkdirMode(0o750)); err != nil {
			t.Fatalf("WriteFile(WithMkdirMode(0o750)) under umask 077 = %v", err)
		}
		assertDirMode(t, filepath.Join(dir, "sub"), 0o750)
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != 0o600 {
			t.Errorf("file mode under umask 077 without WithMode = %#o, want 0600", got)
		}
	})
}

func TestWriteFile_WithoutWithMode_KeepsEveryOtherRefusal(t *testing.T) {
	cases := []struct {
		setup   func(t *testing.T, dir string) (path string, unchanged func() error)
		ctx     func(t *testing.T) context.Context
		wantErr error
		name    string
		opts    []WriteOption
	}{
		{
			name:    "symlink_target",
			wantErr: ErrSymlinkTarget,
			setup: func(t *testing.T, dir string) (string, func() error) {
				realPath := seedTarget(t, dir)
				link := filepath.Join(dir, "link.txt")
				if err := os.Symlink(realPath, link); err != nil {
					t.Fatalf("Setup: symlink: %v", err)
				}
				return link, func() error { return holds(realPath, "old") }
			},
		},
		{
			name:    "fifo_target",
			wantErr: ErrNotRegular,
			setup: func(t *testing.T, dir string) (string, func() error) {
				fifo := filepath.Join(dir, "pipe")
				if err := MkfifoForTest(fifo); err != nil {
					t.Fatalf("Setup: mkfifo: %v", err)
				}
				return fifo, func() error {
					fi, err := os.Lstat(fifo)
					if err != nil {
						return err
					}
					if fi.Mode()&os.ModeNamedPipe == 0 {
						return fmt.Errorf("%s is now %v, want the FIFO left in place", fifo, fi.Mode())
					}
					return nil
				}
			},
		},
		{
			name:    "over_WithMaxBytes",
			wantErr: ErrFileTooLarge,
			opts:    []WriteOption{WithMaxBytes(2)},
			setup: func(t *testing.T, dir string) (string, func() error) {
				path := seedTarget(t, dir)
				return path, func() error { return holds(path, "old") }
			},
		},
		{
			name:    "cancelled_ctx",
			wantErr: context.Canceled,
			ctx: func(t *testing.T) context.Context {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				return ctx
			},
			setup: func(t *testing.T, dir string) (string, func() error) {
				path := seedTarget(t, dir)
				return path, func() error { return holds(path, "old") }
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path, unchanged := tc.setup(t, dir)
			ctx := t.Context()
			if tc.ctx != nil {
				ctx = tc.ctx(t)
			}
			_, err := WriteFile(ctx, path, []byte("new"), tc.opts...)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("WriteFile(%s, no WithMode) = %v, want errors.Is %v", tc.name, err, tc.wantErr)
			}
			if uErr := unchanged(); uErr != nil {
				t.Errorf("WriteFile(%s, no WithMode) disturbed the target: %v", tc.name, uErr)
			}
			assertNoTempLeak(t, dir)
		})
	}
}

func TestWriteFile_WithoutWithMode_ReportsADirFsyncFailureAsNotDurable(t *testing.T) {
	stubFsyncRootDir(t, errors.New("injected dir fsync failure"))
	path := filepath.Join(t.TempDir(), "f.txt")
	res, err := WriteFile(t.Context(), path, []byte("payload"))
	if err != nil {
		t.Fatalf("WriteFile(no WithMode, dir-fsync fail) = %v, want nil error", err)
	}
	if res.Durable {
		t.Error("Result.Durable = true after a dir-fsync failure, want false")
	}
	assertContent(t, path, "payload")
}

// holds reports whether path still holds exactly want.
func holds(path, want string) error {
	got, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if string(got) != want {
		return fmt.Errorf("%s holds %q, want %q", path, got, want)
	}
	return nil
}
