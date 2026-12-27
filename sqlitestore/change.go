package sqlitestore

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// Files are changed where they lie, after a copy. While the mark holds, a start
// puts the copies back. Its first byte says so, which no power cut can tear. It
// is set once the mark and the copies are certain in their folders, so that no
// file is touched before, and taken off and synced before the mark is deleted: a
// deletion whose sync failed can come back, and would undo what was saved since.
const (
	markName = "changing"
	nextName = "before.new"
	pastName = "before"
	listName = "files"

	pending, holds, off = "?", "+", "-" // the first byte of a mark
)

// changed is one file of a change. A new one has no copy. The copy of a bad one,
// which SQLite cannot read, is a second name of the same file: it may have places
// that nobody can read, and its mark holds only for the file it is in.
type changed struct {
	Name string `json:"name"`
	New  bool   `json:"new,omitempty"`
	Bad  bool   `json:"bad,omitempty"`
}

func (s *Set) in(names ...string) string {
	return filepath.Join(append([]string{s.c.Dir}, names...)...)
}

// change runs do, which changes files no connection has open. It leaves all of
// them changed or none, also through a power cut at any moment.
func (s *Set) change(files []changed, do func() error) error {
	if err := removeAll(s.in(nextName)); err != nil {
		return err
	}
	if err := os.Mkdir(s.in(nextName), 0o700); err != nil {
		return plain(err)
	}
	for _, f := range files {
		if f.New {
			continue
		}
		if err := f.copy(s.path(f.Name), s.in(nextName, f.Name+".db")); err != nil {
			return err
		}
	}
	list, err := json.Marshal(files)
	if err != nil {
		return err
	}
	list = append([]byte(pending), list...)
	// The mark appears whole or not at all.
	err = inOrder(
		func() error { return syncPath(s.in(nextName)) },
		func() error { return put(bytes.NewReader(list), s.in(markName+".new")) },
		func() error { return syncPath(s.c.Dir) },
		func() error { return rename(s.in(markName+".new"), s.in(markName)) },
		func() error { return syncPath(s.c.Dir) },
		func() error { return s.turn(holds) },
	)
	if err != nil { // no file was touched
		return errors.Join(err, s.disarm())
	}
	err = inOrder(
		do,
		func() error { return syncPath(s.c.Dir) },
		func() error { return put(bytes.NewReader(list[1:]), s.in(nextName, listName)) },
		func() error { return syncPath(s.in(nextName)) },
		func() error { return s.turn(off) },
	)
	if err != nil {
		return errors.Join(err, s.putBack(files))
	}
	// It is done, and the next start does what is left. An error here would have a
	// person do it again, and the copies would be of what is new.
	if err := inOrder(s.unmark, s.keep); err != nil {
		s.c.Logger.Warn("sqlitestore.before.not_kept_yet", "error", err)
	}
	return nil
}

// copy copies a file with its log. The log is empty, except beside a bad file.
// One that is missing stays missing: with an empty one in its place, a file that
// has lost saves would look whole.
func (f changed) copy(from, to string) error {
	both := func(do func(from, to string) error) error {
		return inOrder(
			func() error { return remove(to, walOf(to)) },
			func() error { return do(from, to) },
			func() error {
				err := do(walOf(from), walOf(to))
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			},
		)
	}
	if f.Bad && both(func(from, to string) error { return plain(os.Link(from, to)) }) == nil {
		return nil
	}
	return both(copyFile) // not every file system gives a file two names
}

// turn writes the first byte of the mark.
func (s *Set) turn(to string) error {
	f, err := os.OpenFile(s.in(markName), os.O_WRONLY, 0)
	if err != nil {
		return plain(err)
	}
	_, err = f.WriteAt([]byte(to), 0)
	return errors.Join(plain(err), plain(f.Sync()), plain(f.Close()))
}

func (s *Set) disarm() error {
	if here, err := exists(s.in(markName)); err != nil || !here {
		return err
	}
	return inOrder(func() error { return s.turn(off) }, s.unmark)
}

func (s *Set) unmark() error {
	return inOrder(func() error { return remove(s.in(markName)) }, func() error { return syncPath(s.c.Dir) })
}

// undo ends a change that was cut short.
func (s *Set) undo() error {
	files, err := readList(s.in(markName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(files) == 0 { // no file was touched, or all is done
		return s.disarm()
	}
	return s.putBack(files)
}

// putBack puts the copies in the place of the files. Doing it twice changes
// nothing.
func (s *Set) putBack(files []changed) error {
	// The system can show a mark whose sync has failed.
	if err := s.turn(holds); err != nil {
		return err
	}
	for _, f := range files { // all of them, before the first is touched
		if here, err := exists(s.in(nextName, f.Name+".db")); err != nil || !here && !f.New {
			return errors.Join(fmt.Errorf("sqlitestore: a change was cut short, and the copy of %q in the folder %q is gone", f.Name, nextName), err)
		}
	}
	for _, f := range files {
		if err := s.place(nextName, f); err != nil {
			return fmt.Errorf("sqlitestore: a change was cut short and cannot be undone yet: %w", err)
		}
	}
	return inOrder(
		func() error { return syncPath(s.c.Dir) },
		// These copies are no state to go back to, and must not become one when the
		// list comes back.
		func() error { return remove(s.in(nextName, listName)) },
		func() error { return syncPath(s.in(nextName)) },
		s.disarm,
	)
}

// place puts the copy of a file where the file belongs, or removes a file that
// has none.
func (s *Set) place(from string, f changed) error {
	p := s.path(f.Name)
	if f.New {
		return remove(p, walOf(p), shmOf(p))
	}
	return inOrder(
		func() error { return remove(shmOf(p)) },
		func() error { return f.copy(s.in(from, f.Name+".db"), p) },
	)
}

// keep makes the copies of a finished change the state to go back to. The older
// one goes only now. Copies without a list are of a change that never began or
// was undone.
func (s *Set) keep() error {
	done, err := exists(s.in(nextName, listName))
	if err != nil {
		return err
	}
	if !done {
		return removeAll(s.in(nextName))
	}
	return inOrder(
		func() error { return removeAll(s.in(pastName)) },
		func() error { return rename(s.in(nextName), s.in(pastName)) },
		func() error { return syncPath(s.c.Dir) },
	)
}

// expire removes the state before the newest change when it is older than the
// app wants to keep it.
func (s *Set) expire() error {
	st, err := os.Stat(s.in(pastName, listName))
	if errors.Is(err, fs.ErrNotExist) || err == nil && time.Since(st.ModTime()) < cmp.Or(s.c.KeepOld, keepOld) {
		return nil
	}
	if err != nil {
		return plain(err)
	}
	return removeAll(s.in(pastName))
}

// readList reads the files of a mark that holds, or of a finished change.
func readList(p string) ([]changed, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, plain(err)
	}
	list, is := bytes.CutPrefix(b, []byte(holds))
	if !is && filepath.Base(p) == markName {
		return nil, nil
	}
	var files []changed
	if err := json.Unmarshal(list, &files); err != nil {
		return nil, fmt.Errorf("sqlitestore: the list of a change cannot be read: %w", err)
	}
	return files, nil
}

// inOrder stops at the first error.
func inOrder(steps ...func() error) error {
	for _, f := range steps {
		if err := f(); err != nil {
			return err
		}
	}
	return nil
}

// Back returns to the state before the newest change, for the version of the
// app that wrote it. What was saved since is not in it, and a file the change
// brought is gone. Every [Part.WentBack] runs, and no number is given a second
// time. The store is closed while Back runs. The state it leaves is kept in turn
// until the next update, so a second Back undoes the first.
func Back(ctx context.Context, c Config) error {
	s, err := take(ctx, c, false)
	if err != nil {
		return err
	}
	defer s.release()
	past, err := readList(s.in(pastName, listName))
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNothingBefore
	}
	if err != nil {
		return err
	}
	files := make([]changed, 0, len(past))
	today := map[string]string{} // the files that can be read
	for _, f := range past {
		here, bad, e := s.settled(ctx, f.Name)
		if e != nil {
			return e
		}
		if here && bad == nil {
			today[f.Name] = s.in(nextName, f.Name+".db")
		}
		files = append(files, changed{Name: f.Name, New: !here, Bad: bad != nil})
	}
	return s.change(files, func() error { return s.bring(ctx, past, today) })
}

// bring puts the files of the state before in their places.
func (s *Set) bring(ctx context.Context, past []changed, today map[string]string) error {
	for _, f := range past {
		if err := s.place(pastName, f); err != nil {
			return err
		}
		if f.New || f.Bad { // a bad one was so before, and a person wants it back
			continue
		}
		i := slices.IndexFunc(s.c.Files, func(o File) bool { return o.Name == f.Name })
		if i < 0 {
			return ErrNewer
		}
		if err := s.bringOne(ctx, s.c.Files[i], today[f.Name]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Set) bringOne(ctx context.Context, f File, today string) error {
	p := s.path(f.Name)
	if ok, err := s.current(ctx, p, f); err != nil {
		return err
	} else if !ok {
		return ErrOlder
	}
	known := false
	if today != "" {
		known, _ = s.current(ctx, today, f)
	}
	before, err := s.numbers(ctx, today, false)
	if err != nil {
		return err
	}
	of := func(p Part) hook { return p.WentBack }
	return with(ctx, p, writing, func(c *conn) error {
		return inOrder(
			func() error { return raise(ctx, c, before) },
			func() error {
				err := s.hooks(ctx, c, f, today, known, of)
				if errors.Is(err, ErrToday) { // damaged further in
					err = s.hooks(ctx, c, f, "", false, of)
				}
				return err
			},
			func() error { return c.settle(ctx) },
		)
	})
}

// settled carries the log into a file, so that the file alone holds everything.
// It says whether the file is there, and what keeps SQLite from reading it. Such
// a file stays as it is.
func (s *Set) settled(ctx context.Context, name string) (here bool, bad, err error) {
	d, err := s.open(ctx, File{Name: name}, false)
	if errors.Is(err, ErrMissing) {
		return false, nil, nil
	}
	if e := ctx.Err(); err != nil && e != nil {
		return true, nil, errors.Join(e, err)
	}
	if err != nil {
		s.c.Logger.Warn("sqlitestore.file.unreadable", "file", name, "error", err)
		return true, err, nil
	}
	return true, nil, d.close(ctx)
}

// Confirm takes a file that is [ErrCopied] because it was moved here after its
// app was cut off, or [ErrLogMissing] because another program has carried its log
// into it. Only a person can know that it is no copy of a running app. A log has
// to come along when a file is moved. The store is closed while Confirm runs.
func Confirm(ctx context.Context, c Config, name string) error {
	if !slices.ContainsFunc(c.Files, func(f File) bool { return f.Name == name }) {
		return fmt.Errorf("sqlitestore: no file %q in this store", name)
	}
	s, err := take(ctx, c, false)
	if err != nil {
		return err
	}
	defer s.release()
	s.moved = name
	d, err := s.open(ctx, File{Name: name}, false)
	if err != nil {
		return err
	}
	if err := whole(ctx, d.path, reading); err != nil {
		d.in = members{} // it gets no clean end, and a mark that no file has
		return errors.Join(err, d.w.do(ctx, "pragma application_id=1"), d.w.carry(ctx, "full"), d.close(ctx))
	}
	return d.close(ctx)
}
