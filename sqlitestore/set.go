package sqlitestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/filesafe"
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
	// KeepOld is how long the files from before an update stay. The zero value
	// keeps them until the next one.
	KeepOld time.Duration
	// Logger takes warnings and the steps of an update. Nil is slog.Default().
	Logger *slog.Logger
}

// File is one SQLite file of an app.
type File struct {
	// Name makes the file: "subflux" is subflux.db.
	Name string
	// Parts are the owners of the tables in it, libraries first.
	Parts []Part
}

// Set is the open files of an app.
type Set struct {
	c     Config
	lease *filesafe.Lease
	fuse  bool
	moved string // a file a person says was moved here
	dbs   map[string]*DB
	errs  map[string]error

	closed bool
}

const lockWait = 5 * time.Second

// take checks the folder and locks it, and undoes a change that was cut short.
func take(ctx context.Context, c Config, birth bool) (*Set, error) {
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
	if err := c.valid(); err != nil {
		return nil, err
	}
	if birth {
		if err := os.MkdirAll(c.Dir, 0o700); err != nil {
			return nil, plain(err)
		}
	} else if here, err := exists(c.Dir); err != nil || !here {
		return nil, errors.Join(err, ErrMissing)
	}
	fuse, err := kind(c.Dir)
	if err != nil {
		return nil, err
	}
	reach, err := filesafe.CheckDataDir(c.Dir)
	if err != nil {
		return nil, plain(err)
	}
	if reach != nil {
		c.Logger.Warn("sqlitestore.folder.reach_wide", "reach", reach.String())
	}
	s := &Set{c: c, fuse: fuse, dbs: map[string]*DB{}, errs: map[string]error{}}
	wait, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	s.lease, err = filesafe.AcquireLease(wait, filepath.Join(c.Dir, "lock"))
	if errors.Is(err, filesafe.ErrLeaseHeld) {
		return nil, ErrLocked
	}
	if err != nil {
		return nil, plain(err)
	}
	if err := inOrder(s.undo, s.keep, s.expire); err != nil {
		s.release()
		return nil, err
	}
	return s, nil
}

// release gives the lock back. The kernel has it back in any case when the file
// is closed, so there is nothing to do about an error.
func (s *Set) release() {
	if err := s.lease.Close(); err != nil {
		s.c.Logger.Warn("sqlitestore.lock.close_failed", "error", plain(err))
	}
}

func (c *Config) valid() error {
	if !filepath.IsAbs(c.Dir) || len(c.Files) == 0 {
		return errors.New("sqlitestore: a store needs an absolute folder and at least one file")
	}
	for i, f := range c.Files {
		if f.Name == "" || filepath.Base(f.Name) != f.Name || slices.ContainsFunc(c.Files[:i], func(o File) bool { return o.Name == f.Name }) {
			return fmt.Errorf("sqlitestore: file %d has no name of its own", i+1)
		}
		for _, p := range f.Parts {
			if i := slices.IndexFunc(p.Secret, func(s string) bool { t, col, _ := strings.Cut(s, "."); return t == "" || col == "" }); i >= 0 {
				return fmt.Errorf("sqlitestore: a secret is named table.column, not %q", p.Secret[i])
			}
		}
	}
	return nil
}

// Create makes the files of a new store and opens them. A folder that holds
// one of them already is [ErrExists].
func Create(ctx context.Context, c Config) (*Set, error) {
	s, err := take(ctx, c, true)
	if err != nil {
		return nil, err
	}
	var files []changed
	for _, f := range c.Files {
		here, e := exists(s.path(f.Name))
		if here {
			e = ErrExists
		}
		if e != nil {
			s.release()
			return nil, e
		}
		files = append(files, changed{Name: f.Name, New: true})
	}
	err = s.change(files, func() error { return s.build(ctx, files) })
	if err == nil {
		// There is nothing to go back to before a birth.
		err = removeAll(s.in(pastName))
	}
	if err == nil {
		err = s.openAll(ctx)
	}
	return s.orClose(ctx, err)
}

// Open opens the files of a store, after an update when the app has new steps.
// Its error is one of the folder, the lock or the update. A single file that
// does not open leaves the others usable, and [Set.DB] says why. With no file
// there at all the error is [ErrMissing]: the app decides whether that is a
// first start.
func Open(ctx context.Context, c Config) (*Set, error) {
	s, err := take(ctx, c, false)
	if err != nil {
		return nil, err
	}
	if err = s.openAll(ctx); err == nil && !slices.ContainsFunc(c.Files, func(f File) bool { return !errors.Is(s.errs[f.Name], ErrMissing) }) {
		err = ErrMissing
	}
	if err == nil {
		err = s.update(ctx)
	}
	return s.orClose(ctx, err)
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
		d, err := s.open(ctx, f, true)
		if ctx.Err() != nil {
			return errors.Join(ctx.Err(), err)
		}
		delete(s.errs, f.Name)
		if err != nil {
			s.errs[f.Name] = err
			continue
		}
		s.dbs[f.Name] = d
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
		case errors.Is(s.errs[f.Name], ErrMissing) && !s.listed(f.Name):
			files = append(files, changed{Name: f.Name, New: true})
		}
	}
	if len(files) == 0 {
		return nil
	}
	s.c.Logger.Info("sqlitestore.update.start", "version", s.c.Version, "files", len(files))
	if err := inOrder(
		func() error { return s.makeRoom(ctx, files) },
		func() error { return s.change(files, func() error { return s.build(ctx, files) }) },
	); err != nil {
		return err
	}
	s.c.Logger.Info("sqlitestore.update.done", "version", s.c.Version)
	return s.openAll(ctx)
}

// makeRoom closes the files that will change and sees whether the disk holds
// their copies.
func (s *Set) makeRoom(ctx context.Context, files []changed) error {
	var need int64
	for _, f := range files {
		if f.New {
			continue
		}
		if err := s.dbs[f.Name].close(ctx); err != nil {
			return err
		}
		delete(s.dbs, f.Name)
		st, err := os.Stat(s.path(f.Name))
		if err != nil {
			return plain(err)
		}
		need += 2 * st.Size() // the copy, and the file written anew at worst
	}
	free, err := room(s.c.Dir)
	if err == nil && free < need {
		err = fmt.Errorf("%w: %d MB are missing", ErrNoRoom, (need-free)>>20+1)
	}
	return err
}

// listed says whether an open file knows of name, so that it was there before.
func (s *Set) listed(name string) bool {
	for _, d := range s.dbs {
		if slices.Contains(d.files, name) {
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
	return inOrder(
		func() error { return errors.Join(err, c.close()) },
		func() error { return syncPath(p) },
	)
}

// DB returns an open file, or why it did not open.
func (s *Set) DB(name string) (*DB, error) {
	if d := s.dbs[name]; d != nil {
		return d, nil
	}
	if err := s.errs[name]; err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("sqlitestore: no file %q in this store", name)
}

// Close lets nobody in, waits until every save and read has ended, and closes
// the files. When the context ends first it returns [ErrBusy], the folder stays
// locked, and Close may be called again.
func (s *Set) Close(ctx context.Context) error {
	if s.closed {
		return nil
	}
	var all error
	for name, d := range s.dbs {
		err := d.close(ctx)
		if errors.Is(err, ErrBusy) {
			return errors.Join(all, err)
		}
		delete(s.dbs, name)
		all = errors.Join(all, err)
	}
	s.closed = true
	s.release()
	return all
}
