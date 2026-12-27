package sqlitestore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Files are changed where they lie, after a copy. While the mark holds, a start
// puts the copies back. It is taken off by its first byte, which no power cut can
// tear, and synced before the file is deleted: a deletion whose sync failed can
// come back, and would undo what was saved since.
const (
	markName = "changing"
	nextName = "before.new"
	pastName = "before"
	listName = "files"

	holds, off = "+", "-" // the first byte of a list
)

// changed is one file of a change. A new one has no copy.
type changed struct {
	Name string `json:"name"`
	New  bool   `json:"new,omitempty"`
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
		if err := copyBoth(s.path(f.Name), s.in(nextName, f.Name+".db")); err != nil {
			return err
		}
	}
	list, err := json.Marshal(files)
	if err != nil {
		return err
	}
	list = append([]byte(holds), list...)
	// The mark appears whole or not at all, and only once every copy is safe.
	err = inOrder(
		func() error { return syncPath(s.in(nextName)) },
		func() error { return put(bytes.NewReader(list), s.in(markName+".new")) },
		func() error { return syncPath(s.c.Dir) },
		func() error { return rename(s.in(markName+".new"), s.in(markName)) },
		func() error { return syncPath(s.c.Dir) },
	)
	if err == nil {
		err = do()
	}
	if err == nil {
		err = syncPath(s.c.Dir)
	}
	if err != nil {
		return errors.Join(err, s.undo())
	}
	return inOrder(
		func() error { return put(bytes.NewReader(list), s.in(nextName, listName)) },
		func() error { return syncPath(s.in(nextName)) },
		s.disarm,
		s.keep,
	)
}

// copyBoth copies a file with its log. The log is empty, except beside a file
// that SQLite could not open.
func copyBoth(from, to string) error {
	if err := copyFile(from, to); err != nil {
		return err
	}
	err := copyFile(walOf(from), walOf(to))
	if errors.Is(err, fs.ErrNotExist) {
		return emptyLog(walOf(to))
	}
	return err
}

func (s *Set) disarm() error {
	return inOrder(
		func() error {
			f, err := os.OpenFile(s.in(markName), os.O_WRONLY, 0)
			if err != nil {
				return plain(err)
			}
			_, err = f.WriteAt([]byte(off), 0)
			return errors.Join(plain(err), plain(f.Sync()), plain(f.Close()))
		},
		func() error { return remove(s.in(markName)) },
		func() error { return syncPath(s.c.Dir) },
	)
}

// undo puts the copies back when a change was cut short. Doing it twice changes
// nothing.
func (s *Set) undo() error {
	files, err := readList(s.in(markName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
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
		func() error {
			if len(files) == 0 { // done, only the mark was left
				return nil
			}
			return remove(s.in(nextName, listName)) // these copies are no state to go back to
		},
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
		func() error { return copyBoth(s.in(from, f.Name+".db"), p) },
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
	if errors.Is(err, fs.ErrNotExist) || err == nil && (s.c.KeepOld == 0 || time.Since(st.ModTime()) < s.c.KeepOld) {
		return nil
	}
	if err != nil {
		return plain(err)
	}
	return removeAll(s.in(pastName))
}

func readList(p string) ([]changed, error) {
	b, err := os.ReadFile(p)
	if err != nil || bytes.HasPrefix(b, []byte(off)) {
		return nil, plain(err)
	}
	var files []changed
	if err := json.Unmarshal(bytes.TrimPrefix(b, []byte(holds)), &files); err != nil {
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
// brought is gone. The store is closed while Back runs. The state it leaves is
// kept in turn, so a second Back undoes the first.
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
	readable := map[string]bool{}
	for _, f := range past {
		here, ok, e := s.settled(ctx, f.Name)
		if e != nil {
			return e
		}
		readable[f.Name] = ok && !f.New
		files = append(files, changed{Name: f.Name, New: !here})
	}
	return s.change(files, func() error { return s.bring(ctx, past, readable) })
}

// bring puts the files of the state before in their places.
func (s *Set) bring(ctx context.Context, past []changed, readable map[string]bool) error {
	for _, f := range past {
		if err := s.place(pastName, f); err != nil {
			return err
		}
		if !readable[f.Name] {
			continue
		}
		if err := s.raiseFrom(ctx, f.Name); err != nil {
			return err
		}
	}
	return nil
}

// raiseFrom sees to it that no number given since the change is given again.
func (s *Set) raiseFrom(ctx context.Context, name string) error {
	return with(ctx, s.path(name), writing, func(c *conn) error {
		return inOrder(
			func() error {
				return with(ctx, s.in(nextName, name+".db"), reading, func(old *conn) error { return raise(ctx, c, old) })
			},
			func() error { return c.settle(ctx) },
		)
	})
}

// settled carries the log into a file, so that the file alone holds everything.
// It says whether the file is there and whether that was possible. A file SQLite
// cannot read stays as it is.
func (s *Set) settled(ctx context.Context, name string) (here, readable bool, err error) {
	d, err := s.open(ctx, File{Name: name}, false)
	switch {
	case errors.Is(err, ErrMissing):
		return false, false, nil
	case errors.Is(err, ErrDamaged), errors.Is(err, ErrLogMissing):
		return true, false, nil
	case err != nil:
		return true, false, err
	}
	return true, true, d.close(ctx)
}

// Confirm takes a file that was moved here after its app was cut off, and is
// [ErrCopied] for that. Only a person can know that it is no copy of a running
// app. The log has to have come along. The store is closed while Confirm runs.
func Confirm(ctx context.Context, c Config, name string) error {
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
	return d.close(ctx)
}
