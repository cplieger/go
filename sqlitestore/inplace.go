package sqlitestore

import (
	"errors"
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

// inPlace is [ErrGone] when the file or its log is no longer where it was opened: deleted,
// replaced, or on a disk that has gone. SQLite does not look: it saves on into a file that
// nobody finds again, and a connection it opens then reads another one. What cannot be asked
// is no sign of that.
func (d *DB) inPlace() error {
	away := false
	for p, opened := range d.held {
		now, err := os.Lstat(p)
		// On FUSE the number of a file can change while it is open.
		away = away || absent(err) || err == nil && !d.set.fuse && !os.SameFile(now, opened)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if away != d.away {
		d.away = away
		d.unsaid = append(d.unsaid, func() {
			if away {
				d.log().Error("sqlitestore.file.not_in_place", "file", d.name)
			} else {
				d.log().Info("sqlitestore.file.back", "file", d.name)
			}
		})
	}
	if away {
		return ErrGone
	}
	return nil
}

// absent says that nothing is there, also where a file has taken the place of the folder.
func absent(err error) bool { return errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOTDIR) }

// hold remembers which file and which log are open.
func (d *DB) hold() error {
	d.held = map[string]fs.FileInfo{}
	for _, p := range []string{d.path, walOf(d.path)} {
		st, err := os.Lstat(p)
		if err != nil {
			return plain(err)
		}
		d.held[p] = st
	}
	return nil
}
