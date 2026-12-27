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
	"strconv"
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
	pastName = "before-" // with a number: the files one change has replaced, under this name from the first copy on
	listName = "files"   // beside them, once the change is done: without it they are of one that was undone

	pending, holds, off = "?", "+", "-" // the first byte of a mark
)

// change is what a mark says, and the list beside the files a change has replaced.
type change struct {
	By    string    `json:"by"`
	Files []changed `json:"files"`
	In    string    `json:"in"`             // the folder with the copies
	From  string    `json:"from,omitempty"` // that of the state that comes back
}

const byBirth, byUpdate, byRestore, byBack = "birth", "update", "restore", "back"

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

// change runs do, which changes files no connection has open, with the folder of
// their copies. It leaves all of them changed or none, also through a power cut at
// any moment.
func (s *Set) change(x change, do func(copies string) error) error {
	if len(x.Files) == 0 {
		return nil
	}
	all, err := pasts(s.c.Dir) // also of one that failed just now
	if err != nil {
		return err
	}
	x.In = fmt.Sprint(pastName, 1)
	if len(all) > 0 {
		x.In = fmt.Sprint(pastName, numberOf(all[0])+1)
	}
	copies := s.in(x.In)
	list, err := json.Marshal(x)
	if err == nil {
		err = s.copyAll(x.Files, copies)
	}
	if err != nil {
		s.clean()
		return err
	}
	list = append([]byte(pending), list...)
	// The mark appears whole or not at all.
	err = inOrder(
		func() error { return put(bytes.NewReader(list), s.in(markName+".new")) },
		func() error { return syncPath(s.c.Dir) },
		func() error { return rename(s.in(markName+".new"), s.in(markName)) },
		func() error { return syncPath(s.c.Dir) },
		func() error { return s.turn(holds) },
	)
	if err != nil { // no file was touched
		err = errors.Join(err, s.disarm())
		s.clean()
		return err
	}
	err = inOrder(
		func() error { return do(copies) },
		func() error { return syncPath(s.c.Dir) },
		func() error { return put(bytes.NewReader(list[1:]), filepath.Join(copies, listName)) },
		func() error { return syncPath(copies) },
		func() error { return s.turn(off) },
	)
	if err != nil {
		if e := s.putBack(x); e != nil {
			return errors.Join(err, e)
		}
		s.clean()
		return err
	}
	// It is done, and the next start does what is left. An error here would have a
	// person do it again.
	if err := s.unmark(); err != nil {
		s.c.log().Warn("sqlitestore.change.mark_left", "error", err)
	}
	s.clean()
	return nil
}

// copyAll copies the files into a new folder and makes it certain.
func (s *Set) copyAll(files []changed, to string) error {
	if err := os.Mkdir(to, 0o700); err != nil {
		return plain(err)
	}
	for _, f := range files {
		if f.New {
			continue
		}
		if err := f.copy(s.path(f.Name), filepath.Join(to, f.Name+".db")); err != nil {
			return err
		}
	}
	return syncPath(to)
}

// clean removes what nobody needs any more. What cannot be removed yet is no reason
// to stop an app.
func (s *Set) clean() {
	if err := errors.Join(s.tidy(), removeAll(s.in(scratchName))); err != nil {
		s.c.log().Warn("sqlitestore.folder.not_clean_yet", "error", err)
	}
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
	return s.putBack(x)
}

// putBack puts the copies in the place of the files. Doing it twice changes
// nothing.
func (s *Set) putBack(x change) error {
	// The system can show a mark whose sync has failed.
	if err := s.turn(holds); err != nil {
		return err
	}
	for _, f := range x.Files { // all of them, before the first is touched
		if here, err := exists(s.in(x.In, f.Name+".db")); err != nil || !here && !f.New {
			return errors.Join(fmt.Errorf("sqlitestore: a change was cut short, and the copy of %q in the folder %q is gone", f.Name, x.In), err)
		}
	}
	for _, f := range x.Files {
		if err := s.place(x.In, f); err != nil {
			return fmt.Errorf("sqlitestore: a change was cut short and cannot be undone yet: %w", err)
		}
	}
	return inOrder(
		func() error { return syncPath(s.c.Dir) },
		// These copies are no state to go back to, and must not become one when the
		// list comes back.
		func() error { return unlink(s.in(x.In, listName)) },
		func() error { return syncPath(s.in(x.In)) },
		s.disarm,
	)
}

// place puts the copy of a file where the file belongs, or removes a file that
// has none.
func (s *Set) place(from string, f changed) error {
	p := s.path(f.Name)
	if f.New {
		return unlink(p, walOf(p), shmOf(p))
	}
	return inOrder(
		func() error { return remove(shmOf(p)) },
		func() error { return f.copy(s.in(from, f.Name+".db"), p) },
	)
}

// tidy removes copies without a list, what lives on in the files, and what is older
// than the app wants to keep.
func (s *Set) tidy() error {
	all, failed := s.c.states()
	for _, x := range all {
		if x.list != nil && !x.lives && time.Until(s.c.until(x.list)) > 0 {
			continue
		}
		p := s.in(x.name)
		failed = errors.Join(failed, inOrder(
			// Without the list first: half of it must never look like a state.
			func() error { return remove(filepath.Join(p, listName)) },
			func() error { return syncPath(p) },
			func() error { return removeAll(p) },
		))
	}
	return failed
}

// state is a folder with the files that one change has replaced.
type state struct {
	change
	name string
	list fs.FileInfo // nil when the change was undone or never came to its end
	// lives says that its rows are in the files as well. What was saved in a state
	// that a person has replaced is nowhere else.
	lives bool
}

// states reads all of them, the newest first. One that cannot be read is left out,
// in the error, and no reason to remove another.
func (c *Config) states() (all []state, failed error) {
	names, failed := pasts(c.Dir)
	updated, back := false, map[string]bool{}
	for _, name := range names {
		x := state{name: name}
		p := filepath.Join(c.Dir, name, listName)
		st, err := os.Stat(p)
		if err == nil {
			x.list = st
			x.change, err = readList(p)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			failed = errors.Join(failed, plain(err))
			continue
		}
		if x.list != nil {
			nothing := !slices.ContainsFunc(x.Files, func(f changed) bool { return !f.New })
			x.lives = back[name] || x.By == byUpdate && updated || x.By != byUpdate && nothing
			updated, back[x.From] = updated || x.By == byUpdate, true
		}
		all = append(all, x)
	}
	return all, failed
}

// pasts are the folders with replaced files, the newest first.
func pasts(dir string) (names []string, err error) {
	all, err := list(dir, func(name string) bool { return numberOf(name) > 0 })
	for _, p := range all {
		names = append(names, filepath.Base(p))
	}
	slices.SortFunc(names, func(x, y string) int { return numberOf(y) - numberOf(x) })
	return names, err
}

// numberOf is 0 for whatever is no such folder.
func numberOf(name string) int {
	digits, is := strings.CutPrefix(name, pastName)
	n, err := strconv.Atoi(digits)
	if !is || err != nil || n < 1 || strconv.Itoa(n) != digits {
		return 0
	}
	return n
}

// until is when what a change has replaced goes.
func (c *Config) until(list fs.FileInfo) time.Time {
	return list.ModTime().Add(cmp.Or(c.KeepOld, keepOld))
}

// Past is a state of some files that a change has replaced.
type Past struct {
	Name  string // for [Back], the same for as long as it is there
	By    string // "update", "restore", "back" or "reset"
	Files []string
	// At is when it was replaced, and Until when it goes at the latest: what an
	// update has replaced goes with the next update.
	At, Until time.Time
}

// Earlier lists what changes have replaced and [Back] can bring back, the newest
// first. The store may be open. One that cannot be read is left out, and the error
// says so.
func Earlier(c Config) (all []Past, err error) {
	states, err := c.states()
	// Without a start since a power cut, a change can still be undone.
	cut, _ := readList(filepath.Join(c.Dir, markName))
	for _, x := range states {
		if x.list == nil || x.lives || x.name == cut.In || time.Until(c.until(x.list)) <= 0 { // the next start removes it
			continue
		}
		e := Past{Name: x.name, By: x.By, At: x.list.ModTime(), Until: c.until(x.list)}
		for _, f := range x.Files {
			e.Files = append(e.Files, f.Name)
		}
		all = append(all, e)
	}
	return all, err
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
	all, failed := Earlier(s.c)
	i := slices.IndexFunc(all, func(p Past) bool { return name == "" || p.Name == name })
	if i < 0 {
		return cmp.Or(failed, ErrNothingBefore)
	}
	past, err := readList(s.in(all[i].Name, listName))
	if err != nil {
		return err
	}
	if err := s.othersFit(ctx, past.Files); err != nil {
		return err
	}
	x := change{By: byBack, From: all[i].Name}
	for _, f := range past.Files {
		here, bad, err := s.settled(ctx, f.Name)
		if err != nil {
			return err
		}
		x.Files = append(x.Files, changed{Name: f.Name, New: !here, Bad: bad != nil})
	}
	return s.change(x, func(copies string) error { return s.bring(ctx, past.Files, x, copies) })
}

// othersFit looks at the files that stay as they are: with one of another version
// beside those that come back, no version could open the store.
func (s *Set) othersFit(ctx context.Context, come []changed) error {
	for _, f := range s.c.Files {
		if slices.ContainsFunc(come, func(o changed) bool { return o.Name == f.Name }) {
			continue
		}
		d, err := s.open(ctx, f, true)
		if err == nil {
			err = d.close(ctx)
		} else if !errors.Is(err, ErrNewer) && !errors.Is(err, ErrEdited) {
			continue // one that is damaged or gone holds nobody back
		}
		if err != nil {
			return fmt.Errorf("sqlitestore: %s: %w", f.Name, err)
		}
	}
	return nil
}

// bring puts the files of the state before in their places. x has those of today in
// the same order.
func (s *Set) bring(ctx context.Context, past []changed, x change, copies string) error {
	for n, f := range past {
		if err := s.place(x.From, f); err != nil {
			return err
		}
		if f.New || f.Bad { // a bad one was so before, and a person wants it back
			continue
		}
		i := slices.IndexFunc(s.c.Files, func(o File) bool { return o.Name == f.Name })
		if i < 0 {
			return ErrNewer
		}
		if err := s.bringOne(ctx, s.c.Files[i], x.Files[n].readable(copies)); err != nil {
			return err
		}
	}
	return nil
}

// readable is the copy of the file of today, or empty where nobody can read one.
func (f changed) readable(copies string) string {
	if f.New || f.Bad {
		return ""
	}
	return filepath.Join(copies, f.Name+".db")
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
// has to come along. allowMissingLog takes a file that is [ErrLogMissing] because
// another program has carried the log into it, and that too only a person can know.
// The store is closed while Confirm runs.
func Confirm(ctx context.Context, c Config, name string, allowMissingLog bool) error {
	if !slices.ContainsFunc(c.Files, func(f File) bool { return f.Name == name }) {
		return fmt.Errorf("sqlitestore: no file %q in this store", name)
	}
	s, err := take(ctx, c, false)
	if err != nil {
		return err
	}
	defer s.release()
	s.moved, s.logGone = name, allowMissingLog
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
