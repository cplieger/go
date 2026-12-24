package filesafe

import (
	"cmp"
	"errors"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Older versions made these names too, so Sweep finds what they left.
const (
	tempPrefix = ".atomicfile-"
	tempSuffix = ".tmp"
)

// IsTemp reports whether name, without a folder, is that of a temporary file
// of this package.
func IsTemp(name string) bool {
	digits, ok := strings.CutPrefix(name, tempPrefix)
	if !ok {
		return false
	}
	digits, ok = strings.CutSuffix(digits, tempSuffix)
	return ok && digits != "" && strings.Trim(digits, "0123456789") == ""
}

// temp makes an empty file that only this user can open. It is in the same
// folder as the file it becomes, since a rename cannot cross disks. final are
// the rights it will get.
func (d *Dir) temp(final fs.FileMode) (*os.File, string, error) {
	name := tempPrefix + strconv.FormatUint(rand.Uint64(), 10) + tempSuffix //nolint:gosec // a name, not a secret: O_EXCL is the guard
	// O_EXCL also keeps the open from following a link somebody guessed.
	f, err := d.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, "", err
	}
	if err := setRights(f, 0o600, final); err != nil {
		f.Close()
		_ = d.root.Remove(name)
		return nil, "", err
	}
	return f, name, nil
}

// Sweep removes temporary files that a killed process left in this folder, not
// in those below it. A file that is being written looks the same, so olderThan
// must be longer than any writer pauses: an hour is a good value. Sweep goes on
// after a file it cannot remove and returns the first error.
func (d *Dir) Sweep(olderThan time.Duration) error {
	if olderThan <= 0 { // a setting nobody made must not remove files in use
		return pathError("sweep", d.path, fs.ErrInvalid)
	}
	folder, err := d.root.Open(".")
	if err != nil {
		return pathError("sweep", d.path, err)
	}
	names, err := folder.Readdirnames(-1)
	folder.Close()
	failed := pathError("sweep", d.path, err)
	limit := time.Now().Add(-olderThan)
	for _, name := range names {
		if !IsTemp(name) {
			continue
		}
		info, err := d.root.Lstat(name)
		if err == nil && info.Mode().IsRegular() && info.ModTime().Before(limit) {
			err = d.root.Remove(name)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			failed = cmp.Or(failed, pathError("sweep", filepath.Join(d.path, name), err))
		}
	}
	return failed
}
