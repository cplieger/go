package filesafe

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
)

// openMapFile opens a file that no operating system knows.
func openMapFile(t *testing.T, content string) fs.File {
	t.Helper()
	f, err := fstest.MapFS{"key": {Data: []byte(content)}}.Open("key")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestReadBoundedFile_ReadsAFileOfAnyFS(t *testing.T) {
	t.Parallel()
	got, err := ReadBoundedFile(t.Context(), openMapFile(t, "12345678"), 8)
	if err != nil || string(got) != "12345678" {
		t.Errorf("a file at the limit = %q, %v; want it whole", got, err)
	}
	_, err = ReadBoundedFile(t.Context(), openMapFile(t, "123456789"), 8)
	assertTooLarge(t, err, 9, 8)
}

func TestReadBoundedFile_RefusesATypedNilFile(t *testing.T) {
	t.Parallel()
	var f *os.File
	if got, err := ReadBoundedFile(t.Context(), f, 8); !errors.Is(err, ErrUnsafePath) || got != nil {
		t.Errorf("ReadBoundedFile of a nil *os.File = %q, %v; want ErrUnsafePath", got, err)
	}
}

// growing is a file to which somebody appends right after its size was asked.
type growing struct {
	*os.File
	more string
}

func (g growing) Stat() (fs.FileInfo, error) {
	fi, err := g.File.Stat()
	if err != nil {
		return nil, err
	}
	w, err := os.OpenFile(g.Name(), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return nil, err
	}
	_, err = w.WriteString(g.more)
	return fi, errors.Join(err, w.Close())
}

func TestReadBoundedFile_TellsGrownFromTooLarge(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before, more string
		text         string
		tooLarge     bool
		grew         bool
	}{
		"grown past the limit":     {before: "1234", more: "56789", tooLarge: true, grew: true, text: "filesafe: file too large: 9 bytes (max 8); the file grew during the read"},
		"too large from the start": {before: "123456789", more: "0", tooLarge: true, text: "filesafe: file too large: 9 bytes (max 8)"},
		"grown within the limit":   {before: "1234", more: "5678"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "key")
			if err := os.WriteFile(path, []byte(tc.before), 0o600); err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			got, err := ReadBoundedFile(t.Context(), growing{File: f, more: tc.more}, 8)
			if !tc.tooLarge {
				if err != nil || string(got) != tc.before+tc.more {
					t.Errorf("ReadBoundedFile = %q, %v; want the whole file", got, err)
				}
				return
			}
			assertTooLarge(t, err, 9, 8)
			if tl, ok := errors.AsType[*FileTooLargeError](err); !ok || tl.Grew != tc.grew || err.Error() != tc.text {
				t.Errorf("ReadBoundedFile = %q with Grew %v, want %q with %v", err, tl.Grew, tc.text, tc.grew)
			}
		})
	}
}

// nameless is a file without a Name method, whose calls fail with a path in the error.
type nameless struct{ err error }

func (n nameless) Stat() (fs.FileInfo, error) { return nil, n.err }
func (n nameless) Read([]byte) (int, error)   { return 0, n.err }
func (nameless) Close() error                 { return nil }

func TestReadBoundedFile_AFailureOfANamelessFileHasNoNameAndNoPath(t *testing.T) {
	t.Parallel()
	const secret = "tok3n-abc123"
	_, err := ReadBoundedFile(t.Context(), nameless{&fs.PathError{Op: "stat", Path: secret, Err: syscall.EIO}}, 8)
	if !errors.Is(err, syscall.EIO) || strings.Contains(fmt.Sprintf("%v %+v %#v", err, err, err), secret) {
		t.Errorf("ReadBoundedFile = %v, want EIO without the path", err)
	}
	if name, ok := FailedName(err); ok || name != "" {
		t.Errorf("FailedName = %q, %v; want none", name, ok)
	}
}

func TestReadBoundedFile(t *testing.T) {
	t.Parallel()

	t.Run("reads_open_file_within_limit", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "f.txt")
		if err := os.WriteFile(path, []byte("hello handle"), 0o644); err != nil {
			t.Fatalf("seed: %v", err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		defer f.Close()
		got, err := ReadBoundedFile(t.Context(), f, 1024)
		if err != nil {
			t.Fatalf("ReadBoundedFile: %v", err)
		}
		if string(got) != "hello handle" {
			t.Errorf("got %q, want %q", got, "hello handle")
		}
	})

	t.Run("rejects_file_exceeding_limit", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "big.txt")
		if err := os.WriteFile(path, make([]byte, 100), 0o644); err != nil {
			t.Fatalf("seed: %v", err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		defer f.Close()
		_, err = ReadBoundedFile(t.Context(), f, 50)
		assertTooLarge(t, err, 100, 50)
	})

	t.Run("honors_cancelled_context", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "c.txt")
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatalf("seed: %v", err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		defer f.Close()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := ReadBoundedFile(ctx, f, 1024); !errors.Is(err, context.Canceled) {
			t.Fatalf("ReadBoundedFile(cancelled) = %v, want context.Canceled", err)
		}
	})

	t.Run("rejects_nil_file_without_panic", func(t *testing.T) {
		t.Parallel()
		got, err := ReadBoundedFile(t.Context(), nil, 1024)
		if err == nil {
			t.Fatalf("ReadBoundedFile(nil) = %v, want non-nil error", got)
		}
		if got != nil {
			t.Errorf("ReadBoundedFile(nil) data = %q, want nil", got)
		}
	})

	t.Run("does_not_close_caller_handle", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "twice.txt")
		if err := os.WriteFile(path, []byte("reuse"), 0o644); err != nil {
			t.Fatalf("seed: %v", err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		defer f.Close()
		if _, err := ReadBoundedFile(t.Context(), f, 1024); err != nil {
			t.Fatalf("first read: %v", err)
		}
		// The caller owns f; ReadBoundedFile must not close it.
		if _, err := f.Stat(); err != nil {
			t.Fatalf("handle closed by ReadBoundedFile: %v", err)
		}
	})

	t.Run("reads_through_os_root_handle", func(t *testing.T) {
		t.Parallel()
		// The intended seam: open through an *os.Root, read with ReadBoundedFile.
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "in.pem"), []byte("rooted"), 0o644); err != nil {
			t.Fatalf("seed: %v", err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatalf("OpenRoot: %v", err)
		}
		defer root.Close()
		f, err := root.Open("in.pem")
		if err != nil {
			t.Fatalf("root.Open: %v", err)
		}
		defer f.Close()
		got, err := ReadBoundedFile(t.Context(), f, 1024)
		if err != nil {
			t.Fatalf("ReadBoundedFile via root: %v", err)
		}
		if string(got) != "rooted" {
			t.Errorf("got %q, want %q", got, "rooted")
		}
	})
}
