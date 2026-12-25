package filesafe

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadKeepsTheLimit(t *testing.T) {
	path := put(t, filepath.Join(t.TempDir(), "x"), "12345")
	for limit, want := range map[int64]error{
		math.MaxInt64: nil, 6: nil, 5: nil,
		4: ErrTooLarge, 0: ErrTooLarge, -1: ErrTooLarge,
	} {
		content, err := ReadFile(path, limit)
		if want != nil {
			wantErr(t, err, want, path)
		} else if err != nil || string(content) != "12345" {
			t.Errorf("limit %d: %q, %v", limit, content, err)
		}
		if err != nil && content != nil {
			t.Errorf("limit %d: %d bytes beside an error", limit, len(content))
		}
	}
	// This file says it is empty and then holds more, as one does that grows
	// after the first look.
	_, err := ReadFile("/proc/self/status", 10)
	wantErr(t, err, ErrTooLarge, "/proc/self/status")
}

func TestReadRefusesWhatIsNoFile(t *testing.T) {
	dir := t.TempDir()
	d := open(t, dir)
	for name, want := range oddities(t, dir) {
		path := filepath.Join(dir, name)
		_, err := d.Read(name, 100)
		wantErr(t, err, want, path)
		_, err = d.Open(name)
		wantErr(t, err, want, path)
		_, err = ReadFile(path, 100)
		wantErr(t, err, want, path)
	}
	_, err := ReadFile("/dev/zero", 100)
	wantErr(t, err, ErrNotFile, "/dev/zero")
	_, err = ReadFile(filepath.Join(dir, "missing"), 100)
	wantErr(t, err, os.ErrNotExist, filepath.Join(dir, "missing"))
}

// Somebody who can write to the folder puts a link in the place of the file
// again and again. The secret behind it may never be read.
func TestReadNeverFollowsAPlantedLink(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "secret"), "secret")
	put(t, filepath.Join(dir, "x"), "plain")
	stop, stopped := make(chan struct{}), make(chan struct{})
	defer func() { close(stop); <-stopped }()
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = os.Symlink("secret", filepath.Join(dir, "new"))
			_ = os.Rename(filepath.Join(dir, "new"), filepath.Join(dir, "x"))
			_ = os.WriteFile(filepath.Join(dir, "new"), []byte("plain"), 0o600)
			_ = os.Rename(filepath.Join(dir, "new"), filepath.Join(dir, "x"))
		}
	}()
	d := open(t, dir)
	plain, links := 0, 0
	for end := time.Now().Add(time.Second); time.Now().Before(end) || plain == 0 || links == 0; {
		content, err := d.Read("x", 100)
		if err == nil {
			content, err = ReadFile(filepath.Join(dir, "x"), 100)
		}
		switch {
		case err == nil && string(content) == "plain":
			plain++
		case errors.Is(err, ErrLink):
			links++
		default:
			t.Fatalf("%q, %v", content, err)
		}
	}
}

func TestOpenFileNeedsNoRightToListTheFolder(t *testing.T) {
	dir := letIn(t)
	path := put(t, filepath.Join(dir, "x"), "x")
	must(t, os.Chmod(path, 0o644))
	must(t, os.Chmod(dir, 0o711))
	asStranger(t, func() {
		if content, err := ReadFile(path, 10); err != nil || string(content) != "x" {
			t.Errorf("%q, %v", content, err)
		}
		_, err := Open(dir)
		wantErr(t, err, os.ErrPermission, dir)
	})
}

func TestInside(t *testing.T) {
	for _, tt := range []struct {
		root, path string
		want       bool
	}{
		{"/data", "/data/a/b", true},
		{"/data", "/data", true},
		{"/data/", "/data/../data/a", true},
		{"/data", "/data/..a", true},
		{"/data", "/database", false},
		{"/data", "/data/../etc", false},
		{"/data", "/", false},
		{"/", "/etc", true},
		{"/data", "a", false},
		{"data", "data/a", true},
		{"", "data/a", false},
		{".", "data/a", true},
	} {
		if got := Inside(tt.root, tt.path); got != tt.want {
			t.Errorf("Inside(%q, %q) = %v, want %v", tt.root, tt.path, got, tt.want)
		}
	}
}
