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

// Files are changed where they lie, after a copy. While the mark is there, a
// start puts the copies back; when all is done the mark moves into the folder
// of the copies and becomes its list, which is the way back to the state before.
const (
	markName = "changing"
	nextName = "before.new"
	pastName = "before"
	listName = "files"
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
	if err := os.RemoveAll(s.in(nextName)); err != nil {
		return err
	}
	if err := os.Mkdir(s.in(nextName), 0o700); err != nil {
		return err
	}
	for _, f := range files {
		if f.New {
			continue
		}
		if err := copyFile(s.path(f.Name), s.in(nextName, f.Name+".db")); err != nil {
			return err
		}
	}
	list, err := json.Marshal(files)
	if err != nil {
		return err
	}
	// The mark appears whole or not at all, and only once every copy is safe.
	err = inOrder(
		func() error { return syncPath(s.in(nextName)) },
		func() error { return put(bytes.NewReader(list), s.in(markName+".new")) },
		func() error { return syncPath(s.c.Dir) },
		func() error { return os.Rename(s.in(markName+".new"), s.in(markName)) },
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
		func() error { return os.Rename(s.in(markName), s.in(nextName, listName)) },
		func() error { return syncPath(s.in(nextName)) },
		func() error { return syncPath(s.c.Dir) },
		s.keep,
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
	for _, f := range files {
		p := s.path(f.Name)
		if f.New {
			err = remove(p, walOf(p), shmOf(p), p+"-journal")
		} else {
			err = inOrder(
				func() error { return copyFile(s.in(nextName, f.Name+".db"), p) },
				func() error { return emptyLog(walOf(p)) },
				func() error { return remove(shmOf(p), p+"-journal") },
			)
		}
		if err != nil {
			return fmt.Errorf("sqlitestore: a change was cut short and cannot be undone yet: %w", err)
		}
	}
	return inOrder(
		func() error { return syncPath(s.c.Dir) },
		func() error { return remove(s.in(markName)) },
		func() error { return syncPath(s.c.Dir) },
		func() error { return os.RemoveAll(s.in(nextName)) },
	)
}

// keep makes the copies of a finished change the state to go back to. The older
// one goes only now. Copies without a list are of a change that never began.
func (s *Set) keep() error {
	done, err := exists(s.in(nextName, listName))
	if err != nil {
		return err
	}
	if !done {
		return os.RemoveAll(s.in(nextName))
	}
	return inOrder(
		func() error { return os.RemoveAll(s.in(pastName)) },
		func() error { return os.Rename(s.in(nextName), s.in(pastName)) },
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
		return err
	}
	return os.RemoveAll(s.in(pastName))
}

func readList(p string) ([]changed, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var files []changed
	if err := json.Unmarshal(b, &files); err != nil {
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
	defer s.lease.Close()
	past, err := readList(s.in(pastName, listName))
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNothingBefore
	}
	if err != nil {
		return err
	}
	var files []changed
	for _, f := range past {
		here, err := exists(s.path(f.Name))
		if err != nil {
			return err
		}
		if here {
			if err := s.whole(ctx, f.Name); err != nil {
				return err
			}
		}
		files = append(files, changed{Name: f.Name, New: !here})
	}
	return s.change(files, func() error {
		for _, f := range past {
			p := s.path(f.Name)
			err := remove(p, walOf(p), shmOf(p))
			if err == nil && !f.New {
				err = inOrder(
					func() error { return copyFile(s.in(pastName, f.Name+".db"), p) },
					func() error { return emptyLog(walOf(p)) },
				)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// whole carries the log into the file, so that the file alone holds everything.
// A file SQLite cannot read stays as it is.
func (s *Set) whole(ctx context.Context, name string) error {
	d, err := s.open(ctx, File{Name: name}, false)
	if errors.Is(err, ErrDamaged) || errors.Is(err, ErrLogMissing) {
		return nil
	}
	if err != nil {
		return err
	}
	return d.close(ctx)
}

// Confirm takes a file that was moved here after its app was cut off, and is
// [ErrCopied] for that. Only a person can know that it is no copy of a running
// app. The log has to have come along. The store is closed while Confirm runs.
func Confirm(ctx context.Context, c Config, name string) error {
	s, err := take(ctx, c, false)
	if err != nil {
		return err
	}
	defer s.lease.Close()
	s.moved = name
	d, err := s.open(ctx, File{Name: name}, false)
	if err != nil {
		return err
	}
	return d.close(ctx)
}
