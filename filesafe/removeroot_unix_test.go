//go:build !windows

package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// TestOpenParentInRoot_AncestorRefusalsMatchSentinels pins that a refused
// ancestor is matchable: a symlinked one matches ErrSymlinkTarget and a
// regular file in a directory's position matches ErrNotDirectory, so a caller
// can tell both from ErrRaced, the refusal a retry can cure.
func TestOpenParentInRoot_AncestorRefusalsMatchSentinels(t *testing.T) {
	t.Parallel()
	root, dir := openTestRoot(t)
	if err := os.Mkdir(filepath.Join(dir, "real"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]error{
		"link/x": ErrSymlinkTarget,
		"file/x": ErrNotDirectory,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parent, _, err := OpenParentInRoot(root, name)
			if err == nil {
				_ = parent.Close()
			}
			if !errors.Is(err, want) || errors.Is(err, ErrRaced) {
				t.Errorf("OpenParentInRoot(%q) = %v, want %v and not ErrRaced", name, err, want)
			}
			if rmErr := RemoveFileInRoot(root, name); !errors.Is(rmErr, want) {
				t.Errorf("RemoveFileInRoot(%q) = %v, want %v", name, rmErr, want)
			}
		})
	}
}

// seedPinnedComponent opens a root over a fresh directory holding one
// directory component and returns what an Lstat of that component saw, the
// state pinChildInRoot holds when it re-reads the entry.
func seedPinnedComponent(t *testing.T) (*os.Root, string, os.FileInfo) {
	t.Helper()
	root, dir := openTestRoot(t)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatalf("seed mkdir = %v", err)
	}
	fi, err := root.Lstat("sub")
	if err != nil {
		t.Fatalf("seed lstat = %v", err)
	}
	return root, dir, fi
}

// TestConfirmChildEntry_ClassesTheReReadOfTheComponent pins the class of the
// pin's second read of one component: only a failure saying the name itself is
// gone is ErrRaced, the refusal a retry can cure, and any other failure comes
// back terminal, so a lease retrying on ErrRaced cannot poll a refusal no
// retry cures.
func TestConfirmChildEntry_ClassesTheReReadOfTheComponent(t *testing.T) {
	t.Parallel()

	t.Run("the name is gone", func(t *testing.T) {
		t.Parallel()
		root, dir, fi := seedPinnedComponent(t)
		if err := os.Remove(filepath.Join(dir, "sub")); err != nil {
			t.Fatalf("take the name away = %v", err)
		}
		got := confirmChildEntry(root, "sub", fi)
		if !errors.Is(got, ErrRaced) {
			t.Errorf("confirmChildEntry(a name taken away) = %v, want ErrRaced", got)
		}
	})

	t.Run("the component cannot be read", func(t *testing.T) {
		t.Parallel()
		root, _, fi := seedPinnedComponent(t)
		// A closed root answers every Lstat with os.ErrClosed, a failure that
		// says nothing about what holds the name.
		if err := root.Close(); err != nil {
			t.Fatalf("close the root = %v", err)
		}
		got := confirmChildEntry(root, "sub", fi)
		if errors.Is(got, ErrRaced) {
			t.Errorf("confirmChildEntry(a component that cannot be read) = %v, want a terminal refusal", got)
		}
		if !errors.Is(got, os.ErrClosed) {
			t.Errorf("confirmChildEntry(a component that cannot be read) lost its cause: %v", got)
		}
		if name, ok := FailedName(got); !ok || name != "sub" {
			t.Errorf("FailedName(%v) = (%q, %v), want (\"sub\", true)", got, name, ok)
		}
	})
}

// TestConfirmChildEntry_DeniedComponentIsNotARace is the trigger an operator
// meets: the component's own directory loses search permission between the
// pin's two reads, so the re-read answers EACCES with nothing racing the name.
// A lease told that is a race polls the denial until its context expires.
// Unprivileged only: root reads a 0000 directory.
func TestConfirmChildEntry_DeniedComponentIsNotARace(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root is not denied by a 0000 directory, so the re-read cannot fail that way")
	}
	t.Parallel()
	root, dir, fi := seedPinnedComponent(t)
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatalf("deny the component's directory = %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	got := confirmChildEntry(root, "sub", fi)
	if errors.Is(got, ErrRaced) {
		t.Errorf("confirmChildEntry(a denied component) = %v, want a terminal refusal", got)
	}
	if !errors.Is(got, fs.ErrPermission) {
		t.Errorf("confirmChildEntry(a denied component) = %v, want fs.ErrPermission", got)
	}
}
