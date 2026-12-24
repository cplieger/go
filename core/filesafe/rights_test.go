package filesafe

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckPrivate(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "x"), "x")
	must(t, os.Mkdir(filepath.Join(dir, "folder"), 0o700))
	must(t, os.Symlink("x", filepath.Join(dir, "link")))
	for _, c := range []struct {
		name  string
		mode  fs.FileMode
		want  error
		toAll bool
	}{
		{"x", 0o600, nil, false},
		{"x", 0o660, nil, false}, // whom the group lets in is not ours to judge
		{"x", 0o644, nil, true},
		{"x", 0o602, ErrOpenToWrite, false},
		{"x", 0o666 | fs.ModeSticky, ErrOpenToWrite, true}, // it means nothing on a file
		{"folder", 0o770, nil, false},
		{"folder", 0o755, nil, true},
		{"folder", 0o777, ErrOpenToWrite, true},
		{"folder", 0o777 | fs.ModeSticky, nil, true},
	} {
		path := filepath.Join(dir, c.name)
		must(t, os.Chmod(path, c.mode))
		info, err := os.Lstat(path)
		must(t, err)
		err = CheckPrivate(info)
		if c.want == nil && err != nil {
			t.Errorf("%s with %v: %v", c.name, c.mode, err)
		}
		if c.want != nil {
			wantErr(t, err, c.want, c.name)
		}
		if OpenToAll(info) != c.toAll {
			t.Errorf("%s with %v: OpenToAll %v", c.name, c.mode, !c.toAll)
		}
	}
	link, err := os.Lstat(filepath.Join(dir, "link"))
	must(t, err)
	wantErr(t, CheckPrivate(link), ErrLink, "link")

	needRoot(t)
	path := put(t, filepath.Join(dir, "foreign"), "x")
	must(t, os.Chown(path, stranger, stranger))
	info, err := os.Lstat(path)
	must(t, err)
	wantErr(t, CheckPrivate(info), ErrNotOurs, "foreign")
}

// No file system here refuses to store rights, so this is about the judgement
// alone: what it shows after a chmod that did nothing.
func TestRightsThatWereNotStored(t *testing.T) {
	for _, c := range []struct {
		stored, asked fs.FileMode
		want          error
	}{
		{0o600, 0o600, nil},
		{0o770, 0o600, nil}, // ZFS with access lists
		{0o755, 0o600, nil}, // SMB as mounted by default
		{0o777, 0o600, ErrOpenToWrite},
		{0o777, 0o640, ErrOpenToWrite},
		{0o777, 0o644, nil}, // nothing to hide
		{0o777 | fs.ModeDir, 0o700, ErrOpenToWrite},
	} {
		if err := checkStored(c.stored, c.asked); err != c.want {
			t.Errorf("asked %o, stored %o: %v, want %v", c.asked, c.stored, err, c.want)
		}
	}
}
