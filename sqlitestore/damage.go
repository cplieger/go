package sqlitestore

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// What a check has found has to outlive the app: the next check comes in the night, and
// until then nobody would know. It stands in a small file beside the damaged one, with the
// number of that file. Whatever puts another file in its place removes the note as well,
// since a disk gives the number of a file that is gone to the next one.

func noteOf(path string) string { return path + "-damaged" }

func damagedSince(path string, mark int64) (since time.Time) {
	text, err := os.ReadFile(noteOf(path))
	var of, ms int64
	if err != nil {
		return since
	}
	if n, _ := fmt.Sscan(string(text), &of, &ms); n == 2 && of == mark {
		since = time.UnixMilli(ms)
	}
	return since
}

// knownDamaged is since when a closed file is known to be damaged, or zero.
func knownDamaged(path string) (since time.Time) {
	mark, err := markOf(path)
	if err != nil {
		return since
	}
	return damagedSince(path, mark)
}

// noteAlong takes what is known of a file over to its copy, which has the same damage.
func noteAlong(from, to string) error {
	since := knownDamaged(from)
	if since.IsZero() {
		return nil
	}
	mark, err := markOf(to)
	if err != nil {
		return plain(err)
	}
	return put(strings.NewReader(fmt.Sprintln(mark, since.UnixMilli())), noteOf(to))
}

// found keeps what a check has found.
func (d *DB) found(problems []string) {
	d.mu.Lock()
	before := d.damaged
	switch {
	case len(problems) == 0:
		d.damaged = time.Time{}
	case before.IsZero():
		d.damaged = time.Now()
	}
	since := d.damaged
	d.mu.Unlock()
	if len(problems) == 0 {
		if err := remove(noteOf(d.path)); err != nil {
			d.log().Warn("sqlitestore.damage.note_stays", "file", d.name, "error", err)
		}
		if !before.IsZero() {
			d.log().Info("sqlitestore.damage.gone", "file", d.name)
		}
		return
	}
	// What SQLite says names pages, indexes and rows by their numbers, and no value.
	d.log().Error("sqlitestore.damage.found", "file", d.name, "since", since, "problems", strings.Join(problems, "; "))
	if !before.IsZero() {
		return
	}
	mark, err := markOf(d.path)
	if err == nil {
		err = put(strings.NewReader(fmt.Sprintln(mark, since.UnixMilli())), noteOf(d.path))
	}
	if err != nil {
		d.log().Warn("sqlitestore.damage.not_noted", "file", d.name, "error", plain(err))
	}
}
