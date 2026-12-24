package filesafe_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

// openTestRoot opens dir as an *os.Root and closes it when the test ends.
func openTestRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot(%q) = %v, want nil", dir, err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

// writeTestFile writes n bytes at dir/name and returns the full path.
func writeTestFile(t *testing.T, dir, name string, n int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, make([]byte, n), 0o600); err != nil {
		t.Fatalf("write %q = %v, want nil", path, err)
	}
	return path
}

// capCases are the three read-bound outcomes both open primitives must produce
// once the descriptor they hand back is read through ReadBoundedFile: a file
// under the cap and one landing exactly on it read whole, one byte past it is
// refused with ErrFileTooLarge rather than silently truncated.
var capCases = []struct {
	name    string
	size    int
	maxByte int64
	wantErr error
}{
	{"under_the_cap", 512, 1024, nil},
	{"exactly_at_the_cap", 1024, 1024, nil},
	{"one_byte_over_the_cap", 1025, 1024, filesafe.ErrFileTooLarge},
}

func TestOpenRegularInRoot(t *testing.T) {
	t.Parallel()

	t.Run("hands_back_a_readable_descriptor_and_its_own_stat", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "in.pem"), []byte("payload"), 0o600); err != nil {
			t.Fatal(err)
		}
		root := openTestRoot(t, dir)

		f, fi, err := filesafe.OpenRegularInRoot(root, "in.pem")
		if err != nil {
			t.Fatalf("OpenRegularInRoot = %v, want nil", err)
		}
		defer f.Close()

		if !fi.Mode().IsRegular() {
			t.Errorf("FileInfo mode = %s, want a regular file", fi.Mode())
		}
		if fi.Size() != int64(len("payload")) {
			t.Errorf("FileInfo size = %d, want %d", fi.Size(), len("payload"))
		}
		got, err := filesafe.ReadBoundedFile(t.Context(), f, 1024)
		if err != nil {
			t.Fatalf("ReadBoundedFile = %v, want nil", err)
		}
		if string(got) != "payload" {
			t.Errorf("read %q, want %q", got, "payload")
		}
	})

	t.Run("the_stat_describes_the_descriptors_own_inode", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := writeTestFile(t, dir, "snapshot.json", 16)
		root := openTestRoot(t, dir)

		f, fi, err := filesafe.OpenRegularInRoot(root, "snapshot.json")
		if err != nil {
			t.Fatalf("OpenRegularInRoot = %v, want nil", err)
		}
		defer f.Close()

		// The point of returning the FileInfo: it is the reload-staleness
		// observation, taken from the same descriptor the bytes come from, so a
		// caller never has to stat the pathname a second time to record it.
		id := filesafe.Identify(fi)
		if !id.Recorded() {
			t.Fatal("Identify(fi).Recorded() = false, want true")
		}
		onDisk, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !id.Matches(onDisk) {
			t.Error("Identify(fi) does not match a fresh stat of the same untouched file")
		}
	})

	for _, tc := range capCases {
		t.Run("bounds_the_read_"+tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeTestFile(t, dir, "feed.json", tc.size)
			root := openTestRoot(t, dir)

			f, _, err := filesafe.OpenRegularInRoot(root, "feed.json")
			if err != nil {
				t.Fatalf("OpenRegularInRoot = %v, want nil", err)
			}
			defer f.Close()

			data, err := filesafe.ReadBoundedFile(t.Context(), f, tc.maxByte)
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("ReadBoundedFile(%d bytes, max %d) = %v, want %v", tc.size, tc.maxByte, err, tc.wantErr)
				}
			case err != nil:
				t.Errorf("ReadBoundedFile(%d bytes, max %d) = %v, want nil", tc.size, tc.maxByte, err)
			case len(data) != tc.size:
				t.Errorf("read %d bytes, want %d", len(data), tc.size)
			}
		})
	}

	t.Run("read_bounded_in_root_is_this_composition", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "in.pem"), []byte("payload"), 0o600); err != nil {
			t.Fatal(err)
		}
		root := openTestRoot(t, dir)

		f, _, err := filesafe.OpenRegularInRoot(root, "in.pem")
		if err != nil {
			t.Fatalf("OpenRegularInRoot = %v, want nil", err)
		}
		defer f.Close()
		composed, err := filesafe.ReadBoundedFile(t.Context(), f, 1024)
		if err != nil {
			t.Fatalf("ReadBoundedFile = %v, want nil", err)
		}
		whole, err := filesafe.ReadBoundedInRoot(t.Context(), root, "in.pem", 1024)
		if err != nil {
			t.Fatalf("ReadBoundedInRoot = %v, want nil", err)
		}
		if string(whole) != string(composed) {
			t.Errorf("ReadBoundedInRoot read %q, the open+read composition read %q", whole, composed)
		}
	})

	t.Run("missing_file_matches_fs_ErrNotExist", func(t *testing.T) {
		t.Parallel()
		root := openTestRoot(t, t.TempDir())

		f, fi, err := filesafe.OpenRegularInRoot(root, "absent.json")
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("OpenRegularInRoot(missing) = %v, want fs.ErrNotExist", err)
		}
		assertNoHandle(t, f, fi)
	})

	t.Run("escaping_symlink_is_refused", func(t *testing.T) {
		t.Parallel()
		dir, outside := t.TempDir(), t.TempDir()
		secret := filepath.Join(outside, "secret.pem")
		if err := os.WriteFile(secret, []byte("do not leak"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(secret, filepath.Join(dir, "leak.pem")); err != nil {
			t.Fatal(err)
		}
		root := openTestRoot(t, dir)

		f, fi, err := filesafe.OpenRegularInRoot(root, "leak.pem")
		if err == nil {
			_ = f.Close()
			t.Fatal("OpenRegularInRoot(escaping symlink) = nil error, want a confinement refusal")
		}
		assertNoHandle(t, f, fi)
	})

	t.Run("parent_traversal_is_refused", func(t *testing.T) {
		t.Parallel()
		parent := t.TempDir()
		if err := os.WriteFile(filepath.Join(parent, "secret.pem"), []byte("nope"), 0o600); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(parent, "inner")
		if err := os.Mkdir(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		root := openTestRoot(t, dir)

		f, fi, err := filesafe.OpenRegularInRoot(root, "../secret.pem")
		if err == nil {
			_ = f.Close()
			t.Fatal("OpenRegularInRoot(traversal) = nil error, want a refusal")
		}
		assertNoHandle(t, f, fi)
	})

	t.Run("fifo_is_refused_without_blocking", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := filesafe.MkfifoForTest(filepath.Join(dir, "pipe.pem")); err != nil {
			t.Skipf("mkfifo unsupported here: %v", err)
		}
		root := openTestRoot(t, dir)

		assertRefusesFIFO(t, func() (*os.File, os.FileInfo, error) {
			return filesafe.OpenRegularInRoot(root, "pipe.pem")
		})
	})

	t.Run("directory_is_refused", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "sub"), 0o750); err != nil {
			t.Fatal(err)
		}
		root := openTestRoot(t, dir)

		f, fi, err := filesafe.OpenRegularInRoot(root, "sub")
		if !errors.Is(err, filesafe.ErrNotRegular) {
			t.Errorf("OpenRegularInRoot(directory) = %v, want ErrNotRegular", err)
		}
		assertNoHandle(t, f, fi)
	})

	t.Run("empty_name_and_nil_root_are_refused", func(t *testing.T) {
		t.Parallel()
		root := openTestRoot(t, t.TempDir())

		if _, _, err := filesafe.OpenRegularInRoot(root, ""); !errors.Is(err, filesafe.ErrEmptyPath) {
			t.Errorf("empty name = %v, want ErrEmptyPath", err)
		}
		if _, _, err := filesafe.OpenRegularInRoot(nil, "x"); err == nil {
			t.Error("nil root = nil error, want a rejection")
		}
	})
}

func TestOpenRegular(t *testing.T) {
	t.Parallel()

	t.Run("hands_back_a_readable_descriptor_and_its_own_stat", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := filepath.Join(dir, "state.json")
		if err := os.WriteFile(path, []byte("payload"), 0o600); err != nil {
			t.Fatal(err)
		}

		f, fi, err := filesafe.OpenRegularNoFollow(path)
		if err != nil {
			t.Fatalf("OpenRegularNoFollow = %v, want nil", err)
		}
		defer f.Close()

		if !fi.Mode().IsRegular() {
			t.Errorf("FileInfo mode = %s, want a regular file", fi.Mode())
		}
		got, err := filesafe.ReadBoundedFile(t.Context(), f, 1024)
		if err != nil {
			t.Fatalf("ReadBoundedFile = %v, want nil", err)
		}
		if string(got) != "payload" {
			t.Errorf("read %q, want %q", got, "payload")
		}
	})

	for _, tc := range capCases {
		t.Run("bounds_the_read_"+tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeTestFile(t, t.TempDir(), "feed.json", tc.size)

			f, _, err := filesafe.OpenRegularNoFollow(path)
			if err != nil {
				t.Fatalf("OpenRegularNoFollow = %v, want nil", err)
			}
			defer f.Close()

			data, err := filesafe.ReadBoundedFile(t.Context(), f, tc.maxByte)
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("ReadBoundedFile(%d bytes, max %d) = %v, want %v", tc.size, tc.maxByte, err, tc.wantErr)
				}
			case err != nil:
				t.Errorf("ReadBoundedFile(%d bytes, max %d) = %v, want nil", tc.size, tc.maxByte, err)
			case len(data) != tc.size:
				t.Errorf("read %d bytes, want %d", len(data), tc.size)
			}
		})
	}

	t.Run("missing_file_matches_fs_ErrNotExist", func(t *testing.T) {
		t.Parallel()

		f, fi, err := filesafe.OpenRegularNoFollow(filepath.Join(t.TempDir(), "absent.json"))
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("OpenRegularNoFollow(missing) = %v, want fs.ErrNotExist", err)
		}
		assertNoHandle(t, f, fi)
	})

	t.Run("final_component_symlink_is_refused", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		target := filepath.Join(dir, "real.json")
		if err := os.WriteFile(target, []byte("real"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "link.json")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}

		f, fi, err := filesafe.OpenRegularNoFollow(link)
		if !errors.Is(err, filesafe.ErrSymlinkTarget) {
			t.Errorf("OpenRegularNoFollow(symlink) = %v, want ErrSymlinkTarget", err)
		}
		assertNoHandle(t, f, fi)
	})

	t.Run("symlink_out_of_the_directory_is_refused_unread", func(t *testing.T) {
		t.Parallel()
		dir, outside := t.TempDir(), t.TempDir()
		secret := filepath.Join(outside, "secret.pem")
		if err := os.WriteFile(secret, []byte("do not leak"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "leak.pem")
		if err := os.Symlink(secret, link); err != nil {
			t.Fatal(err)
		}

		f, fi, err := filesafe.OpenRegularNoFollow(link)
		if !errors.Is(err, filesafe.ErrSymlinkTarget) {
			t.Errorf("OpenRegularNoFollow(escaping symlink) = %v, want ErrSymlinkTarget", err)
		}
		assertNoHandle(t, f, fi)
	})

	t.Run("read_bounded_still_follows_symlinks", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		target := filepath.Join(dir, "real.json")
		if err := os.WriteFile(target, []byte("real"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "link.json")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}

		// OpenRegularNoFollow refusing a symlink must not have changed ReadBounded,
		// whose documented contract is that os.Open resolves the link.
		got, err := filesafe.ReadBounded(t.Context(), link, 1024)
		if err != nil {
			t.Fatalf("ReadBounded(symlink) = %v, want nil", err)
		}
		if string(got) != "real" {
			t.Errorf("ReadBounded(symlink) read %q, want %q", got, "real")
		}
	})

	t.Run("fifo_is_refused_without_blocking", func(t *testing.T) {
		t.Parallel()
		fifo := filepath.Join(t.TempDir(), "pipe.pem")
		if err := filesafe.MkfifoForTest(fifo); err != nil {
			t.Skipf("mkfifo unsupported here: %v", err)
		}

		assertRefusesFIFO(t, func() (*os.File, os.FileInfo, error) {
			return filesafe.OpenRegularNoFollow(fifo)
		})
	})

	t.Run("directory_is_refused", func(t *testing.T) {
		t.Parallel()

		f, fi, err := filesafe.OpenRegularNoFollow(t.TempDir())
		if !errors.Is(err, filesafe.ErrNotRegular) {
			t.Errorf("OpenRegularNoFollow(directory) = %v, want ErrNotRegular", err)
		}
		assertNoHandle(t, f, fi)
	})

	t.Run("applies_the_validate_path_rule", func(t *testing.T) {
		t.Parallel()
		tests := map[string]struct {
			path string
			want error
		}{
			"empty":        {"", filesafe.ErrEmptyPath},
			"relative":     {"state.json", filesafe.ErrUnsafePath},
			"null_byte":    {"/tmp/a\x00b", filesafe.ErrUnsafePath},
			"dot_relative": {"./state.json", filesafe.ErrUnsafePath},
		}
		for name, tc := range tests {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				f, fi, err := filesafe.OpenRegularNoFollow(tc.path)
				if !errors.Is(err, tc.want) {
					t.Errorf("OpenRegularNoFollow(%q) = %v, want %v", tc.path, err, tc.want)
				}
				assertNoHandle(t, f, fi)
			})
		}
	})
}

// assertNoHandle fails t unless a refused open handed back neither a descriptor
// (which the caller could never close, since it has no reason to believe one
// exists) nor a FileInfo.
func assertNoHandle(t *testing.T, f *os.File, fi os.FileInfo) {
	t.Helper()
	if f != nil {
		_ = f.Close()
		t.Errorf("a refused open returned a descriptor (%q), want nil", f.Name())
	}
	if fi != nil {
		t.Errorf("a refused open returned a FileInfo (%v), want nil", fi.Mode())
	}
}

// assertRefusesFIFO fails t unless open refuses a named pipe with ErrNotRegular
// promptly. The prompt part is the point of O_NONBLOCK: open(2) on a FIFO with
// no writer blocks indefinitely, so a caller with one goroutine would hang
// instead of getting an error it can act on.
func assertRefusesFIFO(t *testing.T, open func() (*os.File, os.FileInfo, error)) {
	t.Helper()
	type result struct {
		f   *os.File
		fi  os.FileInfo
		err error
	}
	done := make(chan result, 1)
	go func() {
		f, fi, err := open()
		done <- result{f, fi, err}
	}()
	select {
	case got := <-done:
		if !errors.Is(got.err, filesafe.ErrNotRegular) {
			t.Errorf("open(fifo) = %v, want ErrNotRegular", got.err)
		}
		assertNoHandle(t, got.f, got.fi)
	case <-time.After(3 * time.Second):
		t.Fatal("open blocked on a FIFO; the open must be non-blocking")
	}
}

func TestOpenRegularInRootNoFollow(t *testing.T) {
	t.Parallel()

	t.Run("opens_a_regular_file_like_its_sibling", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "in.pem"), []byte("payload"), 0o600); err != nil {
			t.Fatal(err)
		}
		root := openTestRoot(t, dir)

		f, fi, err := filesafe.OpenRegularInRootNoFollow(root, "in.pem")
		if err != nil {
			t.Fatalf("OpenRegularInRootNoFollow = %v, want nil", err)
		}
		defer f.Close()

		if !fi.Mode().IsRegular() {
			t.Errorf("FileInfo mode = %s, want a regular file", fi.Mode())
		}
		got, err := filesafe.ReadBoundedFile(t.Context(), f, 1024)
		if err != nil {
			t.Fatalf("ReadBoundedFile = %v, want nil", err)
		}
		if string(got) != "payload" {
			t.Errorf("read %q, want %q", got, "payload")
		}
	})

	// The whole reason the function exists: os.Root resolves an in-root
	// symlink itself, so O_NOFOLLOW through it is inert, and the Lstat is what
	// refuses a link that is there to be found.
	t.Run("refuses_an_in_root_symlink_the_sibling_follows", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "real"), []byte("payload"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("real", filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
		root := openTestRoot(t, dir)

		if _, _, err := filesafe.OpenRegularInRootNoFollow(root, "link"); !errors.Is(err, filesafe.ErrSymlinkTarget) {
			t.Errorf("NoFollow on a symlink = %v, want ErrSymlinkTarget", err)
		}
		// The sibling's behaviour is unchanged, which is what makes this an
		// addition rather than a default flip: a caller depending on the
		// resolution keeps getting it.
		f, _, err := filesafe.OpenRegularInRoot(root, "link")
		if err != nil {
			t.Fatalf("OpenRegularInRoot on the same symlink = %v, want nil (it follows by design)", err)
		}
		f.Close()
	})

	t.Run("refuses_a_directory_with_the_mode_in_a_typed_error", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "sub"), 0o750); err != nil {
			t.Fatal(err)
		}
		root := openTestRoot(t, dir)

		_, _, err := filesafe.OpenRegularInRootNoFollow(root, "sub")
		if !errors.Is(err, filesafe.ErrNotRegular) {
			t.Fatalf("NoFollow on a directory = %v, want ErrNotRegular", err)
		}
		var nre *filesafe.NotRegularError
		if !errors.As(err, &nre) {
			t.Fatalf("err = %v, want a *NotRegularError a caller can read the mode from", err)
		}
		if !nre.Mode.IsDir() {
			t.Errorf("NotRegularError.Mode = %s, want a directory mode", nre.Mode)
		}
		if nre.Name() != "sub" {
			t.Errorf("NotRegularError.Name = %q, want %q", nre.Name(), "sub")
		}
	})

	t.Run("a_missing_file_is_the_roots_own_error", func(t *testing.T) {
		t.Parallel()
		root := openTestRoot(t, t.TempDir())
		if _, _, err := filesafe.OpenRegularInRootNoFollow(root, "absent"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("NoFollow on a missing name = %v, want fs.ErrNotExist", err)
		}
	})

	t.Run("refuses_an_absolute_name", func(t *testing.T) {
		t.Parallel()
		root := openTestRoot(t, t.TempDir())
		if _, _, err := filesafe.OpenRegularInRootNoFollow(root, "/etc/passwd"); !errors.Is(err, filesafe.ErrUnsafePath) {
			t.Errorf("NoFollow on an absolute name = %v, want ErrUnsafePath", err)
		}
	})

	// On Linux the leaf is opened with a raw openat on its parent, which
	// os.Root's own escape check never sees, so such a name is refused first.
	t.Run("refuses_a_name_leaving_the_root", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "r")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		root := openTestRoot(t, dir)
		for _, name := range []string{"..", "a/../..", "../r/x"} {
			if f, _, err := filesafe.OpenRegularInRootNoFollow(root, name); !errors.Is(err, filesafe.ErrUnsafePath) {
				if f != nil {
					_ = f.Close()
				}
				t.Errorf("NoFollow(%q) = %v, want ErrUnsafePath", name, err)
			}
		}
	})

	t.Run("a_nil_root_is_refused", func(t *testing.T) {
		t.Parallel()
		if _, _, err := filesafe.OpenRegularInRootNoFollow(nil, "x"); err == nil {
			t.Error("NoFollow with a nil root = nil, want an error")
		}
	})
}

// TestNotRegularError_EveryProducerCarriesTheMode holds the typed error across
// all three refusal sites, so a later site cannot go back to a bare sentinel
// and silently cost callers the diagnostic.
func TestNotRegularError_EveryProducerCarriesTheMode(t *testing.T) {
	t.Parallel()

	newFIFO := func(t *testing.T, dir, name string) {
		t.Helper()
		if err := filesafe.MkfifoForTest(filepath.Join(dir, name)); err != nil {
			t.Skipf("mkfifo unavailable: %v", err)
		}
	}

	t.Run("read_side", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		newFIFO(t, dir, "pipe")
		root := openTestRoot(t, dir)

		_, err := filesafe.ReadBoundedInRoot(t.Context(), root, "pipe", 16)
		var nre *filesafe.NotRegularError
		if !errors.As(err, &nre) || nre.Mode.Type()&os.ModeNamedPipe == 0 {
			t.Errorf("read of a FIFO = %v, want a *NotRegularError naming a pipe", err)
		}
	})

	t.Run("remove_side", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		newFIFO(t, dir, "pipe")
		root := openTestRoot(t, dir)

		err := filesafe.RemoveFileInRoot(root, "pipe")
		var nre *filesafe.NotRegularError
		if !errors.As(err, &nre) || nre.Mode.Type()&os.ModeNamedPipe == 0 {
			t.Errorf("remove of a FIFO = %v, want a *NotRegularError naming a pipe", err)
		}
		if _, statErr := os.Lstat(filepath.Join(dir, "pipe")); statErr != nil {
			t.Error("the refused FIFO was removed anyway")
		}
	})

	t.Run("write_side", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		newFIFO(t, dir, "pipe")
		root := openTestRoot(t, dir)

		_, err := filesafe.WriteFileInRoot(t.Context(), root, "pipe", []byte("x"))
		var nre *filesafe.NotRegularError
		if !errors.As(err, &nre) || nre.Mode.Type()&os.ModeNamedPipe == 0 {
			t.Errorf("write over a FIFO = %v, want a *NotRegularError naming a pipe", err)
		}
	})
}
