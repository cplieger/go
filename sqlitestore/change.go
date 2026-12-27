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
	"strings"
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
	pastName = "before" // what the newest change has replaced; an older one has its time behind it
	listName = "files"

	pending, holds, off = "?", "+", "-" // the first byte of a mark
)

// change is what a mark says, and the list beside the files a change has replaced.
type change struct {
	By    string    `json:"by"`
	Files []changed `json:"files"`
	From  string    `json:"from,omitempty"` // the folder of the state that comes back
}

const byBirth, byUpdate, byRestore, byBack, byReset = "birth", "update", "restore", "back", "reset"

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
func (s *Set) change(x change, do func() error) error {
	if err := removeAll(s.in(nextName)); err != nil {
		return err
	}
	if err := os.Mkdir(s.in(nextName), 0o700); err != nil {
		return plain(err)
	}
	for _, f := range x.Files {
		if f.New {
			continue
		}
		if err := f.copy(s.path(f.Name), s.in(nextName, f.Name+".db")); err != nil {
			return err
		}
	}
	list, err := json.Marshal(x)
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
		return errors.Join(err, s.putBack(x.Files))
	}
	// It is done, and the next start does what is left. An error here would have a
	// person do it again, and the copies would be of what is new.
	if err := inOrder(s.unmark, s.keep); err != nil {
		s.c.log().Warn("sqlitestore.before.not_kept_yet", "error", err)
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
	x, err := readList(s.in(markName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(x.Files) == 0 { // no file was touched, or all is done
		return s.disarm()
	}
	return s.putBack(x.Files)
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
// one makes room only now. Copies without a list are of a change that never began
// or was undone.
func (s *Set) keep() error {
	x, err := readList(s.in(nextName, listName))
	if errors.Is(err, fs.ErrNotExist) || err == nil && x.By == byBirth { // there was nothing before
		return removeAll(s.in(nextName))
	}
	if err != nil {
		return err
	}
	return inOrder(
		func() error { return s.setAside(x.From) },
		func() error { return s.move(nextName, pastName) },
	)
}

// move gives a folder another name for certain. When the sync fails the old name
// comes back, so that the next try does it once more: no later sync proves this one,
// and what then takes the old name would take the place of what still has it on the
// disk.
func (s *Set) move(from, to string) error {
	if err := rename(s.in(from), s.in(to)); err != nil {
		return err
	}
	if err := syncPath(s.c.Dir); err != nil {
		return errors.Join(err, rename(s.in(to), s.in(from)))
	}
	return nil
}

// setAside makes room in the folder "before". What an update has replaced lives on
// in the files, and so does a state that came back. But what was saved in a state a
// person has replaced is nowhere else: it stays for its time under another name.
func (s *Set) setAside(from string) error {
	if from != "" {
		if err := removeAll(s.in(from)); err != nil {
			return err
		}
	}
	p := s.in(pastName)
	x, err := readList(filepath.Join(p, listName))
	if errors.Is(err, fs.ErrNotExist) || err == nil && x.By == byUpdate {
		return removeAll(p)
	}
	at := time.Now()
	if st, err := os.Stat(filepath.Join(p, listName)); err == nil {
		at = st.ModTime()
	}
	name := pastName + at.UTC().Format(pastTime)
	for n, to := 2, name; ; n++ {
		here, err := exists(s.in(to))
		if err != nil {
			return err
		}
		if !here && to != from { // done once more after a power cut, this would remove it
			return s.move(pastName, to)
		}
		to = fmt.Sprint(name, "-", n)
	}
}

const pastTime = "-20060102T150405Z"

func isPast(name string) bool {
	at, is := strings.CutPrefix(name, pastName)
	if _, err := time.Parse(pastTime, at[:min(len(at), len(pastTime))]); err != nil {
		return is && at == ""
	}
	return is
}

// expire removes what changes have replaced when it is older than the app wants to
// keep it, and what is left of one that was removed only in part.
func (s *Set) expire() error {
	all, err := list(s.c.Dir, isPast)
	if err != nil {
		return err
	}
	for _, p := range all {
		st, err := os.Stat(filepath.Join(p, listName))
		if err == nil && time.Until(s.c.until(st)) > 0 {
			continue
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return plain(err)
		}
		if err := removeAll(p); err != nil {
			return err
		}
	}
	return nil
}

// until is when what a change has replaced goes.
func (c *Config) until(list fs.FileInfo) time.Time {
	return list.ModTime().Add(cmp.Or(c.KeepOld, keepOld))
}

// Past is a state of some files that a change has replaced.
type Past struct {
	Name  string // for [Back]
	By    string // "update", "restore", "back" or "reset"
	Files []string
	// At is when it was replaced, and Until when it goes at the latest: what an
	// update has replaced goes with the next change.
	At, Until time.Time
}

// Earlier lists what changes have replaced and [Back] can bring back, the newest
// first. The store may be open.
func Earlier(c Config) ([]Past, error) {
	dirs, err := list(c.Dir, isPast)
	if err != nil {
		return nil, err
	}
	var all []Past
	for _, dir := range dirs {
		p := filepath.Join(dir, listName)
		st, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) || err == nil && time.Until(c.until(st)) <= 0 { // the next start removes it
			continue
		}
		if err != nil {
			return nil, plain(err)
		}
		x, err := readList(p)
		if err != nil {
			return nil, err
		}
		e := Past{Name: filepath.Base(dir), By: x.By, At: st.ModTime(), Until: c.until(st)}
		for _, f := range x.Files {
			e.Files = append(e.Files, f.Name)
		}
		all = append(all, e)
	}
	slices.SortFunc(all, func(x, y Past) int { return y.At.Compare(x.At) })
	return all, nil
}

// readList reads a mark that holds, or the list of a finished change.
func readList(p string) (x change, err error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return x, plain(err)
	}
	b, is := bytes.CutPrefix(b, []byte(holds))
	if !is && filepath.Base(p) == markName {
		return x, nil
	}
	if err := json.Unmarshal(b, &x); err != nil {
		return x, fmt.Errorf("sqlitestore: the list of a change cannot be read: %w", err)
	}
	return x, nil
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

// Back returns to a state that [Earlier] lists, or with an empty name to the one
// before the newest change. The version of the app that wrote it calls it. What was
// saved since is not in it, and a file the change brought is gone. Every
// [Part.WentBack] runs, and no number is given a second time. The store is closed
// while Back runs. The state it leaves is kept in turn, so a second Back undoes the
// first.
func Back(ctx context.Context, c Config, name string) error {
	s, err := take(ctx, c, false)
	if err != nil {
		return err
	}
	defer s.release()
	name = cmp.Or(name, pastName)
	past := change{}
	if err = fs.ErrNotExist; isPast(name) && filepath.Base(name) == name {
		past, err = readList(s.in(name, listName))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNothingBefore
	}
	if err != nil {
		return err
	}
	x := change{By: byBack, From: name}
	today := map[string]string{} // the files that can be read
	for _, f := range past.Files {
		here, bad, e := s.settled(ctx, f.Name)
		if e != nil {
			return e
		}
		if here && bad == nil {
			today[f.Name] = s.in(nextName, f.Name+".db")
		}
		x.Files = append(x.Files, changed{Name: f.Name, New: !here, Bad: bad != nil})
	}
	return s.change(x, func() error { return s.bring(ctx, name, past.Files, today) })
}

// bring puts the files of the state before in their places.
func (s *Set) bring(ctx context.Context, from string, past []changed, today map[string]string) error {
	for _, f := range past {
		if err := s.place(from, f); err != nil {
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
	before, err := s.numbers(ctx, today, false)
	if err != nil {
		return err
	}
	of := func(p Part) hook { return p.WentBack }
	return with(ctx, p, writing, func(c *conn) error {
		return inOrder(
			func() error { return raise(ctx, c, before) },
			func() error {
				err := s.hooks(ctx, c, f, today, of)
				if errors.Is(err, ErrToday) { // damaged further in
					err = s.hooks(ctx, c, f, "", of)
				}
				return err
			},
			func() error { return c.settle(ctx) },
		)
	})
}

// settled carries the log into a file, so that the file alone holds everything, and
// reads all of it. It says whether the file is there, and what keeps SQLite or the
// disk from reading it. Such a file stays as it is.
func (s *Set) settled(ctx context.Context, name string) (here bool, bad, err error) {
	d, err := s.open(ctx, File{Name: name}, false)
	if errors.Is(err, ErrMissing) {
		return false, nil, nil
	}
	if err == nil {
		if e := d.close(ctx); e != nil {
			return true, nil, e
		}
		if err = readable(s.path(name)); err == nil {
			return true, nil, nil
		}
	}
	if e := ctx.Err(); e != nil {
		return true, nil, errors.Join(e, err)
	}
	for _, is := range []error{ErrDamaged, ErrCopied, ErrLogMissing, ErrNewer} {
		if errors.Is(err, is) || cannotRead(err) {
			s.c.log().Warn("sqlitestore.file.unreadable", "file", name, "error", err)
			return true, err, nil
		}
	}
	return true, nil, err // a full disk, missing rights or a failed sync say nothing about the file
}

// Confirm takes a file that is [ErrCopied] because it was moved here after its app
// was cut off. Only a person can know that it is no copy of a running app. Its log
// has to come along. withoutLog takes a file that is [ErrLogMissing] because
// another program has carried the log into it, and that too only a person can know.
// The store is closed while Confirm runs.
func Confirm(ctx context.Context, c Config, name string, withoutLog bool) error {
	if !slices.ContainsFunc(c.Files, func(f File) bool { return f.Name == name }) {
		return fmt.Errorf("sqlitestore: no file %q in this store", name)
	}
	s, err := take(ctx, c, false)
	if err != nil {
		return err
	}
	defer s.release()
	s.moved, s.logGone = name, withoutLog
	return inOrder(
		func() error { return s.tryCopy(ctx, name) },
		func() error {
			d, err := s.open(ctx, File{Name: name}, false)
			if err != nil {
				return err
			}
			return d.close(ctx)
		},
	)
}

// tryCopy looks at a copy of a moved file first: once the file itself has its mark,
// every start takes it.
func (s *Set) tryCopy(ctx context.Context, name string) error {
	p, room := s.path(name), s.in(scratchName)
	if here, err := exists(p); err != nil || !here {
		return cmp.Or(err, ErrMissing)
	}
	if _, err := s.usable(name, p); err != nil {
		return err
	}
	there := []string{p}
	if here, err := exists(walOf(p)); err != nil {
		return err
	} else if here {
		there = append(there, walOf(p))
	}
	to := filepath.Join(room, name+".db")
	err := inOrder(
		func() error { return enoughFor(s.c.Dir, there...) },
		func() error { return plain(os.Mkdir(room, 0o700)) },
		func() error { return changed{Name: name}.copy(p, to) },
		func() error { return whole(ctx, to, scratch) },
	)
	return errors.Join(err, removeAll(room))
}
