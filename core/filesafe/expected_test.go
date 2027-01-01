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

// A write that names the file it replaces leaves every other one alone, also the same one
// with something new in it.
func TestWithExpected(t *testing.T) {
	const name = "key"
	then := time.Now().Add(-time.Hour).Truncate(time.Second)
	write := func(t *testing.T, path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for about, tt := range map[string]struct {
		there bool                            // a file, when the writer looks at it
		then  func(t *testing.T, path string) // before the write
		want  string                          // what lies there after it
		raced bool
	}{
		"the file is the same": {there: true, want: "new"},
		"nothing is there":     {want: "new"},
		"another one was moved in": {there: true, want: "right", raced: true, then: func(t *testing.T, path string) {
			write(t, path+".mv", "right")
			if err := os.Rename(path+".mv", path); err != nil {
				t.Fatal(err)
			}
		}},
		"another one as long and as old was moved in": {there: true, want: "two", raced: true, then: func(t *testing.T, path string) {
			write(t, path+".mv", "two")
			if err := errors.Join(os.Chtimes(path+".mv", then, then), os.Rename(path+".mv", path)); err != nil {
				t.Fatal(err)
			}
		}},
		"something else was written into it": {there: true, want: "right", raced: true, then: func(t *testing.T, path string) {
			write(t, path, "right")
			if err := os.Chtimes(path, then, then); err != nil {
				t.Fatal(err)
			}
		}},
		"as much as before was written into it, with the same time": {there: true, want: "two", raced: true, then: func(t *testing.T, path string) {
			write(t, path, "two")
			if err := os.Chtimes(path, then, then); err != nil {
				t.Fatal(err)
			}
		}},
		"it may be read by more people": {there: true, want: "one", raced: true, then: func(t *testing.T, path string) {
			if err := os.Chmod(path, 0o640); err != nil {
				t.Fatal(err)
			}
		}},
		"it went away": {there: true, raced: true, then: func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}},
		"one came": {want: "right", raced: true, then: func(t *testing.T, path string) { write(t, path, "right") }},
	} {
		t.Run(about, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, name)
			var seen os.FileInfo
			if tt.there {
				write(t, path, "one")
				err := os.Chtimes(path, then, then)
				if err == nil {
					seen, err = os.Stat(path)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if tt.then != nil {
				time.Sleep(20 * time.Millisecond) // the kernel keeps the time of a change in steps of some milliseconds
				tt.then(t, path)
			}
			_, err := filesafe.WriteFile(t.Context(), path, []byte("new"), filesafe.WithMode(0o600), filesafe.WithExpected(seen))
			if errors.Is(err, filesafe.ErrRaced) != tt.raced || !tt.raced && err != nil {
				t.Errorf("WriteFile = %v, want ErrRaced: %v", err, tt.raced)
			}
			got, err := os.ReadFile(path)
			if string(got) != tt.want || err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the path holds %q (%v), want %q", got, err, tt.want)
			}
			if left, err := os.ReadDir(dir); err != nil || len(left) > 1 {
				t.Errorf("the write leaves %v (%v)", left, err)
			}
		})
	}
}

// A PendingFile looks at its Commit, which can come long after it was begun.
func TestWithExpected_PendingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	p, err := filesafe.NewPendingFile(t.Context(), path, filesafe.WithExpected(nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Cleanup() }()
	if err := os.WriteFile(path, []byte("right"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Commit(t.Context()); !errors.Is(err, filesafe.ErrRaced) {
		t.Errorf("Commit = %v, want ErrRaced", err)
	}
	if got, err := os.ReadFile(path); string(got) != "right" {
		t.Errorf("the path holds %q (%v), want what came", got, err)
	}
}
