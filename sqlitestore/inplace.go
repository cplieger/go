package sqlitestore

import (
	"errors"
	"io/fs"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// inPlace is [ErrGone] when the file or its log is no longer where it was opened: deleted,
// replaced, or on a disk that has gone. SQLite does not look: it saves on into a file that
// nobody finds again, and a connection it opens then reads another one. What cannot be asked
// is no sign of that, nor that it is back.
func (d *DB) inPlace() error {
	away, doubt := false, false
	for p, opened := range d.held {
		now, err := os.Lstat(p)
		switch {
		case absent(err):
			away = true
		case err != nil:
			doubt = true
		case !d.set.fuse && !os.SameFile(now, opened): // on FUSE the number can change while it is open
			away = true
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	away = away || doubt && d.away
	if away != d.away {
		d.away = away
		if !d.n.failingSince.IsZero() {
			d.n.failingSince = time.Now()
		}
		d.tried = time.Time{} // the disk can take nothing now that it is back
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
