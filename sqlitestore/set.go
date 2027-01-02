package sqlitestore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/sqlitestore/internal/silent"
)

// Config names the files of an app and what is in them.
type Config struct {
	// Dir is the folder of the live files, absolute, and holds nothing else. A
	// backup tool leaves it out.
	Dir string
	// Version is the app's own, named when a file is refused.
	Version string
	// Files are changed together or not at all by an update.
	Files []File
	// KeepOld is how long the files stay that an update, a restore, [Back] or a reset
	// has replaced, with everything that was deleted since. They go at the first start
	// after that at which every file opens. Those of an older update go before when the
	// room is needed. The zero value is 30 days.
	KeepOld time.Duration
	// Signs are what only an app that has run before leaves behind, absolute: the file with
	// its key, and its backups where they are not in "backups" beside the live folder. For
	// these name the folder, or their names in it when another app can have its own there:
	// "/backups/notes-*.db". A folder can be a star too, for each folder that is mounted there:
	// "/backups/*/notes-*.db". With one of them there and no store, [Create] is [ErrLost].
	Signs []string
	// Logger takes warnings and the steps of an update. Nil is what slog.Default()
	// is at that moment.
	Logger *slog.Logger
}

func (c *Config) log() *slog.Logger { return cmp.Or(c.Logger, slog.Default()) }

// File is one SQLite file of an app.
type File struct {
	// Name makes the file: "notes" is notes.db. It has lower case letters, digits, - and _.
	Name string
	// Parts are the owners of the tables in it, libraries first.
	Parts []Part
	// Gone names parts this version has given up, such as that of a library the
	// app no longer uses. The store forgets them. A step of the app takes their
	// tables away, and the names stay in this list.
	Gone []string
}

// Set is the open files of an app.
type Set struct {
	c     Config
	lease *filesafe.Lease
	fuse  bool
	moved string // a file a person says was moved here
	// logGone says that another program has carried its log into it.
	logGone bool
	coming  map[string]bool  // the files that are there after the change under way, or were lost before
	goes    map[string]bool  // those it takes away
	left    map[string]error // the files an update had to leave out, and why
	wrote   time.Time        // the newest write to the live files, by whatever clock
	taken   time.Time        // when it was opened
	lost    atomic.Int64     // since when that is so and nobody has chosen how to go on, or 0
	wrong   sync.Map         // the names of the keys that nothing may be sealed with, by the last look at each

	mu      sync.Mutex
	dbs     map[string]*DB
	errs    map[string]error
	closing bool

	one  sync.Mutex // one Close at a time
	gone bool
}

const (
	lockName = "lock"
	lockWait = 5 * time.Second
	keepOld  = 30 * 24 * time.Hour
)

// take checks the folder and locks it, and undoes a change that was cut short.
func take(ctx context.Context, c Config, birth bool) (*Set, error) {
	if err := c.valid(); err != nil {
		return nil, err
	}
	if birth {
		if err := inOrder(func() error { return mounted(c.Dir) }, func() error { return makeDir(c.Dir) }); err != nil {
			return nil, err
		}
	} else if here, err := exists(c.Dir); err != nil {
		return nil, orNotMounted(c.Dir, err)
	} else if !here {
		return nil, orNotMounted(c.Dir, ErrMissing)
	}
	fuse, err := c.judgeDir()
	if err != nil {
		return nil, orNotMounted(c.Dir, err)
	}
	tempDir.take(c.Dir)
	s := &Set{c: c, fuse: fuse, taken: time.Now(), dbs: map[string]*DB{}, errs: map[string]error{}, left: map[string]error{}, coming: map[string]bool{}, goes: map[string]bool{}}
	wait, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	s.lease, err = filesafe.AcquireLease(wait, filepath.Join(c.Dir, lockName))
	if errors.Is(err, filesafe.ErrLeaseHeld) {
		return nil, ErrLocked
	}
	if err != nil {
		return nil, plain(err)
	}
	if err := inOrder(s.lastWrite, s.undo); err != nil {
		s.release()
		return nil, err
	}
	s.clean()
	return s, nil
}

// Left names what an app that ran here before has left: the folder "backups" beside the live
// one and a folder in it that a person has put backups into, and the files and folders of
// [Config.Signs]. It is for the log after [ErrLost], and for a
// setup that offers the backups while [Set.Lost] says so. An error says what could not be read,
// with its name for [PlaceOf], and the rest is named with it too.
func Left(ctx context.Context, c Config) (at []string, err error) {
	own := filepath.Join(filepath.Dir(filepath.Clean(c.Dir)), "backups")
	for _, sign := range append([]string{own, filepath.Join(own, "*", "*.db")}, c.Signs...) {
		all, e := silent.Call(ctx, silent.Look, func() ([]string, error) { return starred(sign) })
		err = errors.Join(err, placed(sign, e))
		for _, p := range all {
			is, e := silent.Call(ctx, silent.Look, func() (bool, error) { return leftAt(p, p != sign) })
			err = errors.Join(err, placed(p, e))
			if dir, names := filepath.Split(p); strings.Contains(names, "*") {
				p = filepath.Clean(dir)
			}
			if is {
				at = append(at, p)
			}
		}
	}
	return at, err
}

// lost looks for what a store that is gone has left. What cannot be read is no sign that
// nothing is there.
func (c *Config) lost(ctx context.Context) error {
	at, err := Left(ctx, *c)
	if len(at) > 0 {
		return ErrLost
	}
	return err
}

// starred puts each folder that is there in the place of a star.
func starred(sign string) ([]string, error) {
	above, below, is := strings.Cut(sign, "/*/")
	if !is {
		return []string{sign}, nil
	}
	dirs, err := os.ReadDir(above)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var all []string
	for _, d := range dirs {
		if d.Name() != "lost+found" && !d.Type().IsRegular() {
			all = append(all, filepath.Join(above, d.Name(), below))
		}
	}
	return all, plain(err)
}

// leftAt reports a file, or a folder that has backups or names the one that does. Other
// things can lie in an empty folder of a NAS or a new disk. shared is a folder that can be another
// app's: then it may be closed to this one, and can name the folder of that one.
func leftAt(p string, shared bool) (is bool, err error) {
	ours := func(name string) bool { return filepath.Ext(name) == ".db" }
	if dir, names := filepath.Split(p); strings.Contains(names, "*") {
		p, ours = dir, func(name string) bool { is, _ := filepath.Match(names, name); return is }
	}
	st, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) { // a link to a disk that is away is left, too
		_, err = os.Lstat(p)
		return err == nil, nil
	}
	if err == nil && !st.IsDir() {
		return true, nil
	}
	var all []fs.DirEntry
	if err == nil {
		all, err = os.ReadDir(p)
	}
	if shared && errors.Is(err, fs.ErrPermission) {
		return false, nil
	}
	for _, e := range all {
		one := !shared && e.Name() == "elsewhere"
		if ours(e.Name()) && !e.IsDir() {
			var failed error
			one, failed = isSQLite(filepath.Join(p, e.Name()))
			err = errors.Join(err, failed)
		}
		if one {
			return true, nil
		}
	}
	return false, plain(err)
}

// isSQLite tells a file of SQLite from one of another database, which an app can have used
// before.
func isSQLite(p string) (bool, error) {
	f, err := os.Open(p)
	if err != nil {
		return false, err
	}
	defer f.Close()
	b := make([]byte, len(sqliteMagic))
	n, err := io.ReadFull(f, b)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return n == 0, nil // an empty one can be what a full disk has left of a backup
	}
	return string(b) == sqliteMagic, err
}

// storeIn lists what a folder holds of a store.
func storeIn(dir string) ([]string, error) {
	return list(dir, func(name string) bool {
		return numberOf(name) > 0 || strings.HasSuffix(name, ".db") || strings.HasSuffix(name, ".db-wal") || strings.HasSuffix(name, ".db-shm")
	})
}

// judgeDir finds where the folder really is, and says in the log who else can read it or
// can change a link to it. fuse is as [kind] says.
func (c *Config) judgeDir() (fuse bool, err error) {
	dir, err := filepath.EvalSymlinks(c.Dir) // a person may have put it on another disk
	if err != nil {
		return false, plain(err)
	}
	if e := linksOf(c.Dir); e != nil {
		c.log().Warn("sqlitestore.folder.link_not_safe", "error", e)
	}
	c.Dir = dir
	if fuse, err = kind(dir); err != nil {
		return false, err
	}
	reach, err := filesafe.CheckDataDir(dir)
	if err != nil {
		return false, plain(err)
	}
	if reach != nil {
		c.log().Warn("sqlitestore.folder.reach_wide", "reach", reach.String())
	}
	return fuse, nil
}

// linksOf says why somebody else could change a link on the way to a folder. What the link
// leads to is another question: others may well write beside the data on a large disk.
func linksOf(dir string) error {
	var nobody filesafe.Trust
	for p := filepath.Clean(dir); p != filepath.Dir(p); p = filepath.Dir(p) {
		st, err := os.Lstat(p)
		if err == nil && st.Mode()&fs.ModeSymlink != 0 {
			err = nobody.CheckCustody(filepath.Dir(p), false)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// release gives the lock back. The kernel has it back in any case when the file
// is closed, so there is nothing to do about an error.
func (s *Set) release() {
	if err := s.lease.Close(); err != nil {
		s.c.log().Warn("sqlitestore.lock.close_failed", "error", plain(err))
	}
}

func (c *Config) valid() error {
	if !filepath.IsAbs(c.Dir) || len(c.Files) == 0 {
		return fmt.Errorf("%w: a store needs an absolute folder and at least one file", ErrConfig)
	}
	for i, f := range c.Files {
		if f.Name == "" || strings.Trim(f.Name, "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" || slices.ContainsFunc(c.Files[:i], func(o File) bool { return o.Name == f.Name }) {
			return fmt.Errorf("%w: file %d has no name of its own, of lower case letters, digits, - and _", ErrConfig, i+1)
		}
		if err := f.valid(); err != nil {
			return err
		}
	}
	return nil
}

func (f *File) valid() error {
	for i, p := range f.Parts {
		if p.Name == "" || slices.Contains(f.Gone, p.Name) || slices.ContainsFunc(f.Parts[:i], func(o Part) bool { return o.Name == p.Name }) {
			return fmt.Errorf("%w: part %d of %q has no name of its own", ErrConfig, i+1, f.Name)
		}
		if i := slices.IndexFunc(p.Secret, func(s string) bool { t, col, _ := strings.Cut(s, "."); return t == "" || col == "" }); i >= 0 {
			return fmt.Errorf("%w: a secret is named table.column, not %q", ErrConfig, p.Secret[i])
		}
		if i := slices.IndexFunc(p.NotBack, func(t string) bool { return !slices.Contains(p.NoBackup, t) }); i >= 0 {
			return fmt.Errorf("%w: NotBack of %q names %q, which a restore would bring back: name it in NoBackup too", ErrConfig, p.Name, p.NotBack[i])
		}
	}
	return nil
}

// Create makes the files of a new store and opens them. A folder that holds
// anything of a store already is [ErrExists]: a file, a log whose file is lost, a
// file from before an update. Where only a backup or a key says that there was one it is
// [ErrLost], since an empty app beside them would look like a new one to everybody. In a
// folder that is gone with its container it is [ErrNotMounted], and so are [Restore] and
// [Reset] where no store is yet.
func Create(ctx context.Context, c Config) (*Set, error) { return create(ctx, c, false) }

// CreateAnew is [Create] beside a backup or a key of a store that is gone: for an app whose
// setup shows the backups first to whoever sets it up. [Set.Lost] says so then, until that
// person has chosen.
func CreateAnew(ctx context.Context, c Config) (*Set, error) { return create(ctx, c, true) }

func create(ctx context.Context, c Config, anew bool) (*Set, error) {
	s, err := take(ctx, c, true)
	if err != nil {
		return nil, err
	}
	left, err := storeIn(c.Dir)
	if err != nil || len(left) > 0 {
		s.release()
		return nil, cmp.Or(err, ErrExists)
	}
	if err = c.lost(ctx); err != nil && !anew { // take has undone what a power cut left of a restore
		s.release()
		return nil, err
	}
	if err != nil { // also when a sign cannot be read
		s.lost.Store(time.Now().UnixMilli())
	}
	files := make([]changed, len(c.Files))
	for i, f := range c.Files {
		files[i] = changed{Name: f.Name, New: true}
	}
	err = s.change(change{By: byBirth, Files: files}, func(string) error { return s.build(ctx, files) })
	if err == nil {
		err = s.openAll(ctx)
	}
	if err == nil {
		err = s.learnLost(ctx)
	}
	return s.orClose(ctx, err)
}

// Open opens the files of a store, after an update when the app has new steps.
// Its error is one of the folder, the lock or the update. A single file that
// does not open leaves the others usable, and [Set.DB] says why. With no file
// there at all the error is [ErrMissing]: the app decides whether that is a
// first start. In a folder of the container, or one that the app cannot enter there, it is
// [ErrNotMounted].
func Open(ctx context.Context, c Config) (*Set, error) {
	s, err := take(ctx, c, false)
	if err != nil {
		return nil, err
	}
	if err = s.openAll(ctx); err == nil {
		err = orNotMounted(c.Dir, s.nothing())
	}
	if err == nil {
		err = s.learnLost(ctx)
	}
	if err == nil {
		err = s.update(ctx)
	}
	if err == nil {
		err = s.learnLost(ctx)
	}
	if err == nil {
		s.dropOld()
	}
	return s.orClose(ctx, err)
}

// nothing says whether every file is missing.
func (s *Set) nothing() error {
	none := ErrMissing
	for _, f := range s.c.Files {
		err := s.errs[f.Name]
		if !errors.Is(err, ErrMissing) {
			return nil
		}
		if errors.Is(err, ErrLogAlone) {
			none = fmt.Errorf("sqlitestore: %s: %w", f.Name, err)
		}
	}
	return none
}

func (s *Set) orClose(ctx context.Context, err error) (*Set, error) {
	if err != nil {
		return nil, errors.Join(err, s.Close(context.WithoutCancel(ctx)))
	}
	return s, nil
}

func (s *Set) openAll(ctx context.Context) error {
	for _, f := range s.c.Files {
		if s.dbs[f.Name] != nil {
			continue
		}
		if err := s.left[f.Name]; err != nil {
			s.errs[f.Name] = err
			continue
		}
		d, err := s.open(ctx, f, true)
		delete(s.errs, f.Name)
		if err != nil {
			s.errs[f.Name] = err
		} else {
			s.dbs[f.Name] = d
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

// update takes the open files that lack a step through it, and makes a file
// that is new in this version.
func (s *Set) update(ctx context.Context) error {
	var files []changed
	for _, f := range s.c.Files {
		d := s.dbs[f.Name]
		switch {
		case d != nil && d.behind:
			files = append(files, changed{Name: f.Name})
		case errors.Is(s.errs[f.Name], ErrMissing) && !errors.Is(s.errs[f.Name], ErrLogAlone) && !s.listed(f.Name):
			files = append(files, changed{Name: f.Name, New: true})
		}
	}
	if len(files) == 0 {
		return nil
	}
	if err := s.together(); err != nil {
		return err
	}
	s.c.log().Info("sqlitestore.update.start", "version", s.c.Version, "files", len(files))
	if err := s.carryOut(ctx, files); err != nil {
		return err
	}
	s.c.log().Info("sqlitestore.update.done", "version", s.c.Version)
	err := s.openAll(ctx)
	for name, d := range s.dbs { // one that could not be read a moment ago has missed the update
		if d.behind {
			delete(s.dbs, name)
			s.errs[name] = errors.Join(errMissed, d.close(ctx))
		}
	}
	return err
}

// together says whether every file can have its part in an update. Without one of
// another version, one that opens a moment later, or one that a person can still
// confirm or put back, there would be no way back for all of them.
func (s *Set) together() error {
	for name, err := range s.errs {
		if !lost(err) || errors.Is(err, ErrCopied) || errors.Is(err, ErrLogMissing) || errors.Is(err, ErrLogAlone) {
			return fmt.Errorf("sqlitestore: nothing is updated because of %q: %w", name, err)
		}
	}
	for _, d := range s.dbs {
		for _, name := range d.in.all { // one of them may know of a lost file, and the others learn of it
			s.coming[name] = true
		}
	}
	return nil
}

// lost says whether a file is gone or damaged. With any other error it can open a
// moment later.
func lost(err error) bool {
	return slices.ContainsFunc([]error{ErrMissing, ErrDamaged, ErrCopied, ErrLogMissing}, func(is error) bool { return errors.Is(err, is) }) || cannotRead(err)
}

// carryOut updates the files, all of them or none. One whose damage shows only now
// holds the others back no more than one that does not open.
func (s *Set) carryOut(ctx context.Context, files []changed) error {
	for len(files) > 0 {
		err := inOrder(
			func() error { return s.makeRoom(ctx, files) },
			func() error {
				return s.change(change{By: byUpdate, Files: files}, func(string) error { return s.build(ctx, files) })
			},
		)
		if err == nil {
			return nil
		}
		bad, is := errors.AsType[*fileError](err)
		if !is {
			return err
		}
		s.c.log().Warn("sqlitestore.update.file_left_out", "file", bad.name, "error", bad.err)
		s.left[bad.name] = bad.err
		files = slices.DeleteFunc(files, func(f changed) bool { return f.Name == bad.name })
	}
	return nil
}

var errMissed = errors.New("sqlitestore: this file has still to go through the update, with the next start")

// makeRoom closes the files that will change and sees whether the disk holds
// their copies.
func (s *Set) makeRoom(ctx context.Context, files []changed) error {
	var need int64
	for _, f := range files {
		if f.New {
			continue
		}
		if d := s.dbs[f.Name]; d != nil {
			if err := d.close(ctx); err != nil {
				return err
			}
			delete(s.dbs, f.Name)
		}
		st, err := os.Stat(s.path(f.Name))
		if err != nil {
			return plain(err)
		}
		need += 2 * st.Size() // the copy, and the file written anew at worst
	}
	return s.enough(need)
}

// FileOf is the name of the file that an error of [Restore], [Back] or [Past.Fits] is
// about, and empty when it is about no single one.
func FileOf(err error) string {
	if e, is := errors.AsType[*fileError](err); is {
		return e.name
	}
	return ""
}

// PlaceOf is the folder or the file that [Left], and so [Create], could not look into, and empty
// for any other error. What was there before nobody can say then, so no store is made.
func PlaceOf(err error) string {
	if e, is := errors.AsType[*placeError](err); is {
		return e.place
	}
	return ""
}

type placeError struct {
	place string
	err   error
}

func (e *placeError) Error() string { return e.place + ": " + e.err.Error() }
func (e *placeError) Unwrap() error { return e.err }

// placed names what a sign stands for: the folder above the names of files, or above a star.
func placed(sign string, err error) error {
	if err == nil {
		return nil
	}
	for strings.Contains(sign, "*") {
		sign = filepath.Dir(sign)
	}
	return &placeError{sign, err}
}

// fileError is about one file, such as damage that shows only while it is changed as a whole.
type fileError struct {
	name string
	err  error
}

func (e *fileError) Error() string { return "sqlitestore: " + e.name + ": " + e.err.Error() }
func (e *fileError) Unwrap() error { return e.err }

// listed says whether an open file knows of name, so that it was there before.
// With no file open nobody can tell, and then it was.
func (s *Set) listed(name string) bool {
	if len(s.dbs) == 0 {
		return true
	}
	for _, d := range s.dbs {
		if slices.Contains(d.in.all, name) {
			return true
		}
	}
	return false
}

// build makes the new files among files and runs the steps the others lack.
func (s *Set) build(ctx context.Context, files []changed) error {
	for _, f := range s.c.Files {
		i := slices.IndexFunc(files, func(o changed) bool { return o.Name == f.Name })
		if i < 0 {
			continue
		}
		if err := s.buildOne(ctx, f, files[i].New); err != nil {
			return err
		}
	}
	return nil
}

func (s *Set) buildOne(ctx context.Context, f File, isNew bool) error {
	p := s.path(f.Name)
	if isNew {
		if err := inOrder(
			func() error { return remove(noteOf(p)) },
			func() error { return put(eof{}, p) },
			func() error { return emptyLog(walOf(p)) },
			func() error { return syncPath(s.c.Dir) },
		); err != nil {
			return err
		}
	}
	as := writing
	if isNew {
		as = making
	}
	c, err := openConn(ctx, p, as)
	if err != nil {
		return err
	}
	h := have{}
	if !isNew {
		h, _, err = readParts(ctx, c)
	}
	if err == nil {
		err = s.run(ctx, c, f, h, isNew)
	}
	if err == nil {
		err = c.settle(ctx)
	}
	err = errors.Join(err, c.close())
	if errors.Is(err, ErrDamaged) || cannotRead(err) {
		return &fileError{f.Name, err}
	}
	return inOrder(func() error { return err }, func() error { return syncPath(p) })
}

// DB returns an open file, or why it did not open.
func (s *Set) DB(name string) (*DB, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return nil, ErrClosed
	}
	if d := s.dbs[name]; d != nil {
		return d, nil
	}
	if err := s.errs[name]; err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("sqlitestore: no file %q in this store", name)
}

// Close lets nobody in, ends a backup, a check and a rewrite with [ErrClosed], waits until
// every save and read has ended, and closes the files. When the context ends first it
// returns [ErrBusy], the folder stays locked, no file takes a save or a read any more, and
// Close may be called again.
func (s *Set) Close(ctx context.Context) error {
	s.one.Lock()
	defer s.one.Unlock()
	if s.gone {
		return nil
	}
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	for _, d := range s.dbs { // one can wait for a save while a backup of the next goes on
		d.lock()
	}
	var all error
	for name, d := range s.dbs { // nobody else reads or changes it now
		err := d.close(ctx)
		if errors.Is(err, ErrBusy) {
			return errors.Join(all, err)
		}
		delete(s.dbs, name)
		all = errors.Join(all, err)
	}
	s.gone = true
	s.release()
	return all
}
