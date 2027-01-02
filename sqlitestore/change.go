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
	In    string    `json:"in"` // the folder with the copies
	// Behind is when the live files had been written, where that lay ahead of the clock.
	Behind time.Time `json:"behind,omitzero"`
}

const byBirth, byUpdate, byRestore, byBack, byLog = "birth", "update", "restore", "back", "log"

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
	var err error
	if x.In, err = s.nextPast(); err != nil {
		return err
	}
	for _, f := range x.Files {
		s.coming[f.Name] = !s.goes[f.Name]
	}
	s.behind(&x)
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
		if e := s.disarm(); e != nil { // the mark may hold on the disk, and then the copies are needed
			return errors.Join(err, e)
		}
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
			return fmt.Errorf("%w (undone because of: %v)", e, err) //nolint:errorlint // whoever could go on after err must not after this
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

// behind notes that the clock is behind the files, so that the days of a state begin once it is right.
func (s *Set) behind(x *change) {
	if s.wrote.After(time.Now()) {
		x.Behind = s.wrote
	}
}

// nextPast names the next folder for what is replaced, also after one of a change that has failed
// just now.
func (s *Set) nextPast() (string, error) {
	all, err := pasts(s.c.Dir)
	if err != nil {
		return "", err
	}
	if len(all) > 0 {
		return fmt.Sprint(pastName, numberOf(all[0])+1), nil
	}
	return fmt.Sprint(pastName, 1), nil
}

// setAside keeps a log that lies beside a closed file, which needs none, as long as what a change has
// replaced. It can have the newest saves of a file that is gone, and somebody has put an older copy
// beside it. The list comes first, and whole: without one the next start would remove the folder.
func (s *Set) setAside(name string) error {
	p := s.path(name)
	st, err := os.Stat(walOf(p))
	if errors.Is(err, fs.ErrNotExist) || err == nil && st.Size() == 0 {
		return nil
	}
	if err != nil {
		return plain(err)
	}
	x := change{By: byLog, Files: []changed{{Name: name, New: true}}}
	if x.In, err = s.nextPast(); err != nil {
		return err
	}
	s.behind(&x)
	list, err := json.Marshal(x)
	if err != nil {
		return err
	}
	to := s.in(x.In)
	all := filepath.Join(to, listName)
	err = inOrder(
		func() error { return plain(os.Mkdir(to, 0o700)) },
		func() error { return put(bytes.NewReader(list), all+".new") },
		func() error { return rename(all+".new", all) },
		func() error { return copyLostLog(p, filepath.Join(to, name+".db"), true) },
		func() error { return syncPath(to) },
		func() error { return syncPath(s.c.Dir) },
	)
	if err == nil {
		s.c.log().Warn("sqlitestore.log.set_aside", "file", name, "in", x.In, "bytes", st.Size())
	}
	return err
}

// copyAll copies the files into a new folder and makes it certain.
func (s *Set) copyAll(files []changed, to string) error {
	if err := os.Mkdir(to, 0o700); err != nil {
		return plain(err)
	}
	for _, f := range files {
		if f.New {
			if err := copyLostLog(s.path(f.Name), filepath.Join(to, f.Name+".db"), false); err != nil {
				return err
			}
			continue
		}
		if err := copyBoth(s.path(f.Name), filepath.Join(to, f.Name+".db"), f.Bad); err != nil {
			if e := readable(s.path(f.Name)); lost(e) {
				return &fileError{f.Name, e}
			}
			return err
		}
		if err := noteAlong(s.path(f.Name), filepath.Join(to, f.Name+".db")); err != nil {
			return err
		}
	}
	return syncPath(to)
}

// date begins the days of a state anew that was replaced under a clock behind the
// files, once the clock is right: a machine without a battery starts years ago.
func (s *Set) date(x state) error {
	now := time.Now()
	if !x.Behind.IsZero() && x.Behind.Before(now) && x.list.ModTime().Before(x.Behind) {
		return plain(os.Chtimes(s.in(x.name, listName), now, now))
	}
	return nil
}

// lastWrite finds the latest time anything here has seen, before a start writes, and
// gives it to the lock, which no other write takes back.
func (s *Set) lastWrite() error {
	lock := s.in(lockName)
	all, err := list(s.c.Dir, func(name string) bool {
		return name == lockName || strings.HasSuffix(name, ".db") || strings.HasSuffix(name, ".db-wal")
	})
	for _, p := range all {
		if st, e := os.Stat(p); e == nil && st.ModTime().After(s.wrote) {
			s.wrote = st.ModTime()
		}
	}
	latest := s.wrote
	if now := time.Now(); now.After(latest) {
		latest = now
	}
	if e := os.Chtimes(lock, latest, latest); e != nil { // the lock can be another user's
		s.c.log().Warn("sqlitestore.clock.not_kept", "error", plain(e))
	}
	return errors.Join(err, syncPath(lock))
}

// enough says whether the disk has room for a change. What is spare or too old makes room when
// that helps, the oldest first. The copies of the last update stay: the one that comes
// can fail.
func (s *Set) enough(need int64) error {
	short := enough(s.c.Dir, need)
	if !errors.Is(short, ErrNoRoom) {
		return short
	}
	free, err := room(s.c.Dir)
	if err != nil {
		return err
	}
	all, _ := s.c.states()
	all = slices.DeleteFunc(all, func(x state) bool { return !x.spare && (x.log || !s.c.old(x)) || s.needs(x) })
	var goes []string
	for _, x := range slices.Backward(all) {
		if free >= need {
			break
		}
		goes, free = append(goes, x.name), free+size(s.in(x.name))
	}
	if free < need {
		return short
	}
	for _, name := range goes {
		s.c.log().Warn("sqlitestore.before.removed_for_room", "name", name)
		if err := s.drop(name); err != nil {
			return errors.Join(short, err)
		}
	}
	return enough(s.c.Dir, need)
}

// size is what the files in a folder take.
func size(dir string) (n int64) {
	all, _ := list(dir, func(string) bool { return true })
	for _, p := range all {
		if st, err := os.Lstat(p); err == nil {
			n += min(st.Size(), taken(st)) // a file system can store it in less
		}
	}
	return n
}

// clean removes what nobody needs any more. What cannot be removed yet is no reason
// to stop an app.
func (s *Set) clean() { s.notClean(errors.Join(s.tidy(), removeAll(s.in(scratchName)))) }

func (s *Set) notClean(err error) {
	if err != nil {
		s.c.log().Warn("sqlitestore.folder.not_clean_yet", "error", err)
	}
}

// copyBoth copies a file with its log. The log is empty, except beside a bad file.
// One that is missing stays missing: with an empty one in its place, a file that
// has lost saves would look whole. With link the file gets a second name instead,
// where the file system has that: it needs no room and reads nothing.
func copyBoth(from, to string, link bool) error {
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
	if link && both(func(from, to string) error { return plain(os.Link(from, to)) }) == nil {
		return nil
	}
	return both(copyFile) // not every file system gives a file two names
}

// copyLostLog copies the log of a file that is not there, if it has one. It can be all
// that is left of the last saves, so it is there again after a change that has failed.
// [Back] leaves it with the copies: a log alone would close the way to go back once more. With link it gets a second name, as in copyBoth.
func copyLostLog(from, to string, link bool) error {
	if link && os.Link(walOf(from), walOf(to)) == nil {
		return nil
	}
	if err := copyFile(walOf(from), walOf(to)); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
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
		// A second name is enough, since the first goes with its folder. A disk that
		// is full by now could not take a copy.
		err := s.place(x.In, f, true)
		if err == nil && f.New {
			err = copyLostLog(s.in(x.In, f.Name+".db"), s.path(f.Name), true)
		}
		if err != nil {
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
func (s *Set) place(from string, f changed, link bool) error {
	p := s.path(f.Name)
	if err := remove(noteOf(p)); err != nil {
		return err
	}
	if f.New {
		return unlink(p, walOf(p), shmOf(p))
	}
	return inOrder(
		func() error { return remove(shmOf(p)) },
		func() error { return copyBoth(s.in(from, f.Name+".db"), p, link) },
		func() error { return noteAlong(s.in(from, f.Name+".db"), p) },
	)
}

// tidy removes copies without a list, and those of a change that has replaced nothing.
func (s *Set) tidy() error {
	all, failed := s.c.states()
	for _, x := range all {
		if x.list != nil && (!x.nothing || x.log) {
			failed = errors.Join(failed, s.date(x))
			continue
		}
		failed = errors.Join(failed, s.drop(x.name))
	}
	return failed
}

// dropOld removes what is older than the app wants to keep, once every file is open and none has
// failed its last check. Else one of them can be the last copy.
func (s *Set) dropOld() {
	for _, f := range s.c.Files {
		if d := s.dbs[f.Name]; d == nil || !d.damaged.IsZero() {
			return
		}
	}
	all, failed := s.c.states()
	for _, x := range all {
		if s.c.old(x) && !s.needs(x) {
			failed = errors.Join(failed, s.drop(x.name))
		}
	}
	s.notClean(failed)
}

func (c *Config) old(x state) bool { return x.list != nil && time.Until(c.until(x)) <= 0 }

// needs says that a file of a state is not in order today, so the state can have the last copy
// of it. That a backup is about to take its place is no reason to let go of it before.
func (s *Set) needs(x state) bool {
	return slices.ContainsFunc(x.Files, func(f changed) bool {
		here, err := exists(s.path(f.Name))
		return !f.New && (!here || errors.Join(err, s.errs[f.Name], s.left[f.Name]) != nil || !knownDamaged(s.path(f.Name)).IsZero())
	})
}

// drop removes a state, the list first: half of one must never look like a whole.
func (s *Set) drop(name string) error {
	p := s.in(name)
	return inOrder(
		func() error { return remove(filepath.Join(p, listName)) },
		func() error { return syncPath(p) },
		func() error { return removeAll(p) },
	)
}

// state is a folder with the files that one change has replaced.
type state struct {
	change
	name string
	list fs.FileInfo // nil when the change was undone or never came to its end
	// nothing was replaced, as by a birth.
	nothing bool
	// log says that the log of a lost file is in it, which can hold the newest saves. It
	// stays as long as any state, and is none to go back to.
	log bool
	// spare makes room when it has to: what an update before the last one has replaced.
	spare bool
}

// states reads all of them, the newest first. One that cannot be read is left out,
// in the error, and no reason to remove another.
func (c *Config) states() (all []state, failed error) {
	names, failed := pasts(c.Dir)
	updated := false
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
			x.nothing = x.By != byUpdate && !slices.ContainsFunc(x.Files, func(f changed) bool { return !f.New })
			x.log = slices.ContainsFunc(x.Files, func(f changed) bool {
				here, err := exists(walOf(filepath.Join(c.Dir, name, f.Name+".db")))
				return f.New && (here || err != nil)
			})
			x.spare = x.By == byUpdate && updated
			updated = updated || x.By == byUpdate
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

// until is when what a change has replaced goes. As long as its time is one of a clock
// that was behind, its days have not begun.
func (c *Config) until(x state) time.Time {
	from := x.list.ModTime()
	if from.Before(x.Behind) {
		from = time.Now()
	}
	return from.Add(cmp.Or(c.KeepOld, keepOld))
}

// Past is a state of some files that a change has replaced.
type Past struct {
	Name  string // for [Back], the same for as long as it is there
	By    string // "update", "restore", "back" or "reset"
	Files []string
	// At is when it was replaced. It goes at the first start after Until at which every
	// file opens; what an older update has replaced goes before when the room is needed.
	At, Until time.Time
	// Fits is nil when this version can go back to it. Otherwise it is what [Back] would
	// say: [ErrOlder] for the state before an update, to which only the version that wrote
	// it goes, or [ErrNewer]. With [ErrDamaged] a file in it was damaged when it was
	// replaced: Back brings that back as it was, and the app cannot read it. It is about the state alone: when a newer version has changed
	// a file since that the state has not, Back says so.
	Fits error
}

// Earlier lists what changes have replaced and [Back] can bring back, the newest
// first. The store may be open. One that cannot be read is left out, and the error
// says so.
func Earlier(ctx context.Context, c Config) (all []Past, err error) {
	states, err := c.states()
	// Without a start since a power cut, a change can still be undone.
	cut, _ := readList(filepath.Join(c.Dir, markName))
	for _, x := range states {
		if x.list == nil || x.nothing || x.name == cut.In { // the next start removes it
			continue
		}
		e := Past{Name: x.name, By: x.By, At: x.list.ModTime(), Until: c.until(x), Fits: c.fits(ctx, x.name, x.change)}
		for _, f := range x.Files {
			e.Files = append(e.Files, f.Name)
		}
		all = append(all, e)
	}
	return all, err
}

// fits opens no file of today, which the app may have open.
func (c *Config) fits(ctx context.Context, name string, x change) error {
	s := &Set{c: *c}
	var damaged error
	for _, f := range x.Files {
		if f.Bad {
			damaged = &fileError{f.Name, ErrDamaged}
		}
		if f.New || f.Bad {
			continue
		}
		if err := s.fitsOne(ctx, s.in(name, f.Name+".db"), f.Name, x.By == byUpdate); err != nil {
			return &fileError{f.Name, err}
		}
	}
	return damaged
}

func (s *Set) fitsOne(ctx context.Context, path, name string, updated bool) error {
	i := slices.IndexFunc(s.c.Files, func(o File) bool { return o.Name == name })
	if i < 0 {
		return ErrNewer
	}
	return with(ctx, path, looking, func(q *conn) error {
		h, in, err := readParts(ctx, q)
		if err != nil {
			return err
		}
		behind, err := s.judge(h, in, s.c.Files[i])
		if err == nil && behind && updated { // the next start would only update it again
			err = ErrOlder
		}
		return err
	})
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

// Back returns to a state that [Earlier] lists, or with an empty name to the newest
// that is of no newer version. A file in it that was damaged comes back as it was. What was saved since is not in it, and a file the change
// brought is gone. To the state before an update goes only the version that wrote it.
// Any other goes through the steps it lacks. Every [Part.WentBack] runs, and no number
// is given a second time. The store is closed while Back runs. The state it leaves is
// kept in turn, so a second Back undoes the first.
//
// It is [ErrToday] when a part with WentBack would not get the file of today, which is
// damaged or has gone through other steps of that part: what was removed since, such as a
// person or a key, would be there again. withoutToday names the files for which a person
// has agreed to that.
func Back(ctx context.Context, c Config, name string, withoutToday ...string) error {
	s, err := take(ctx, c, false)
	if err != nil {
		return err
	}
	defer s.release()
	all, failed := Earlier(ctx, s.c)
	name, past, err := s.choose(ctx, all, name)
	if err != nil {
		return errors.Join(err, failed)
	}
	x := change{By: byBack}
	for _, f := range past.Files {
		here, bad, err := s.settled(ctx, f.Name)
		agreed := slices.Contains(withoutToday, f.Name)
		switch {
		case errors.Is(err, ErrLogAlone) && agreed: // the log is set aside with the rest
			err = nil
		case errors.Is(err, ErrLogAlone):
			err = &fileError{f.Name, fmt.Errorf("%w: %w", ErrToday, err)}
		case err == nil && bad != nil && !agreed && s.c.watches(f.Name):
			err = &fileError{f.Name, fmt.Errorf("%w: %w", ErrToday, bad)}
		}
		if err != nil {
			return err
		}
		x.Files = append(x.Files, changed{Name: f.Name, New: !here, Bad: bad != nil})
		s.goes[f.Name] = f.New
	}
	return s.change(x, func(copies string) error { return s.bring(ctx, name, past, x, copies, withoutToday) })
}

// watches says whether a part of a file looks at what must not come back.
func (c *Config) watches(name string) bool {
	return slices.ContainsFunc(c.Files, func(f File) bool {
		return f.Name == name && slices.ContainsFunc(f.Parts, func(p Part) bool { return p.WentBack != nil })
	})
}

// choose finds the state of a name, or without one the newest that is of no newer
// version: that one cannot be what somebody wants who runs this one.
func (s *Set) choose(ctx context.Context, all []Past, name string) (string, change, error) {
	none := ErrNothingBefore
	for _, p := range all {
		if name != "" && name != p.Name {
			continue
		}
		if name == "" && errors.Is(p.Fits, ErrNewer) {
			none = p.Fits
			continue
		}
		if p.Fits != nil && !errors.Is(p.Fits, ErrDamaged) { // a person may want just that file back
			return p.Name, change{}, p.Fits
		}
		x, err := readList(s.in(p.Name, listName))
		if err == nil {
			err = s.othersFit(ctx, x.Files)
		}
		if name == "" && errors.Is(err, ErrNewer) {
			none = err
			continue
		}
		return p.Name, x, err
	}
	return "", change{}, none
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
		} else if lost(err) { // it holds nobody back
			continue
		}
		if err != nil {
			return &fileError{f.Name, err}
		}
	}
	return nil
}

// bring puts the files of the state before in their places. x has those of today in
// the same order.
func (s *Set) bring(ctx context.Context, from string, past, x change, copies string, agreed []string) error {
	for n, f := range past.Files {
		// The state stays as it is, so it shares no file with the app. Only what nobody
		// can read has to be shared.
		link := f.Bad && readable(s.in(from, f.Name+".db")) != nil
		// SQLite syncs the folder when it opens the file, and is silent when that fails.
		if err := inOrder(func() error { return s.place(from, f, link) }, func() error { return syncPath(s.c.Dir) }); err != nil {
			return err
		}
		if f.New || f.Bad { // a bad one was so before, and a person wants it back
			continue
		}
		i := slices.IndexFunc(s.c.Files, func(o File) bool { return o.Name == f.Name })
		if i < 0 {
			return ErrNewer
		}
		if err := s.bringOne(ctx, s.c.Files[i], x.Files[n].readable(copies), past.By == byUpdate, slices.Contains(agreed, f.Name)); err != nil {
			return &fileError{f.Name, err}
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

func (s *Set) bringOne(ctx context.Context, f File, today string, updated, agreed bool) error {
	p := s.path(f.Name)
	_, whole, err := s.current(ctx, p, f)
	if err != nil {
		return err
	}
	if !whole && updated { // the next start would only update it again
		return ErrOlder
	}
	before, err := s.numbers(ctx, today, false)
	if err != nil {
		return err
	}
	if err := s.witness(ctx, today); err != nil {
		return err
	}
	of := func(p Part) hook { return p.WentBack }
	return with(ctx, p, writing, func(c *conn) error {
		h, _, err := readParts(ctx, c)
		if err != nil {
			return err
		}
		return inOrder(
			func() error { return raise(ctx, c, before) }, // a step can add rows
			func() error { return s.run(ctx, c, f, h, false) },
			func() error { return raise(ctx, c, before) }, // and tables
			func() error { return carryKeys(ctx, c, today, f.Parts) },
			func() error { return f.forget(ctx, c) },
			func() error {
				err := s.hooks(ctx, c, f, today, of, !agreed)
				if agreed && errors.Is(err, ErrToday) { // damaged further in
					err = s.hooks(ctx, c, f, "", of, false)
				}
				return err
			},
			func() error { return c.settle(ctx) },
		)
	})
}

// forget empties the tables of [Part.NotBack], as far as the file has them.
func (f *File) forget(ctx context.Context, c *conn) error {
	for _, p := range f.Parts {
		for _, t := range p.NotBack {
			is, err := texts(ctx, c, "select name from sqlite_schema where type = 'table' and name = ?", t)
			if err == nil && len(is) > 0 {
				err = c.do(ctx, "delete from main."+quote(t))
			}
			if err != nil {
				return known(err)
			}
		}
	}
	return nil
}

// witness takes the names of the set's files from the file of today, which may be the
// only one that still knows of a lost one.
func (s *Set) witness(ctx context.Context, today string) error {
	if today == "" {
		return nil
	}
	err := with(ctx, today, reading, func(c *conn) error {
		_, in, err := readParts(ctx, c)
		for _, name := range in.all {
			s.coming[name] = !s.goes[name]
		}
		return err
	})
	if lost(err) { // it knows nothing
		return nil
	}
	return err
}

// settled carries the log into a file, so that the file alone holds everything, and
// reads all of it. It says whether the file is there, and what keeps SQLite or the
// disk from reading it. Such a file stays as it is. A missing one whose log is still
// there is an error: what takes its place would remove the log.
func (s *Set) settled(ctx context.Context, name string) (here bool, bad, err error) {
	d, err := s.open(ctx, File{Name: name}, false)
	if errors.Is(err, ErrLogAlone) {
		return false, nil, fmt.Errorf("%s: %w", name, err)
	}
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
	i := slices.IndexFunc(c.Files, func(f File) bool { return f.Name == name })
	if i < 0 {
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
			d, err := s.open(ctx, File{Name: name, Parts: c.Files[i].Parts}, false)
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
		func() error { return copyBoth(p, to, false) },
		func() error { return whole(ctx, to, scratch) },
	)
	return errors.Join(err, removeAll(room))
}
