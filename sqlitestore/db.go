package sqlitestore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/sqlitestore/internal/testhook"
	"github.com/cplieger/go/sqlitestore/internal/tryfile"
	"golang.org/x/sys/unix"
	lib "modernc.org/sqlite/lib"
)

// DB is one open file: one save at a time, several reads beside it.
type DB struct {
	name, path, dir string
	log             func() *slog.Logger
	set             *Set // that has opened it

	turn    chan struct{} // held by the one that saves
	w       *conn
	refusal error      // what SQLite has said to the save under way
	readers chan *conn // those that are free
	unmade  chan *conn // those that no read has needed yet, and that are not open

	mu      sync.Mutex
	uses    map[*use]struct{}
	idle    chan struct{} // closed when the last user has left, once closing
	failed  error
	over    bool
	stopped chan struct{}
	closing chan struct{} // closed with the first try to close the file
	unsaid  []func()      // for the log
	n       counts
	trial   *time.Timer          // the store's own try, while the disk refuses saves
	tried   time.Time            // when the store has last written its small file
	max     int64                // the limit of the file
	soft    int64                // that of the app
	damaged time.Time            // since when, by the last check
	away    bool                 // the file was not in its place at the last look
	since   map[string]time.Time // of each condition that holds

	held map[string]fs.FileInfo // the file and its log as they were opened, by their paths
	made atomic.Int32           // how many readers were opened

	epoch     string
	listeners []*listener

	parts  []Part
	gone   []string // the parts given up
	behind bool     // lacks a step of the program
	in     members  // the files of its set, as it knows them

	backing chan struct{} // one backup at a time
}

const (
	readerCount = 4
	readLimit   = 30 * time.Second // the log cannot get shorter while a read is open
	longSave    = time.Second
)

// MemoryPerFile is what SQLite takes for one open file at most, in bytes. It is not Go's
// memory, so neither GOMEMLIMIT nor a heap profile knows of it: leave it free in a small
// container. Four readers and the writer took 4 MB each while they walked through a file of
// 287 MB, sorted it and changed every row, and a backup, a check or a rewrite 4 MB more. An
// idle file takes almost none.
const MemoryPerFile = (readerCount + 2) * 4 << 20

// open opens one file. judge is false for a file that is only made whole.
func (s *Set) open(ctx context.Context, f File, judge bool) (_ *DB, err error) {
	p := s.path(f.Name)
	defer func() { err = s.asked(p, err) }()
	if here, e := exists(p); e != nil {
		return nil, e
	} else if !here {
		return nil, gone(p)
	}
	mark, err := s.usable(f.Name, p)
	if err != nil {
		return nil, err
	}
	log := freshLog
	if mark == 0 {
		log = func(p string) error {
			return inOrder(func() error { return s.setAside(f.Name) }, func() error { return dropLog(p) })
		}
	}
	err = inOrder(
		func() error { return log(p) },
		func() error { return remove(shmOf(p)) },
		func() error { return syncPath(s.c.Dir) },
	)
	if err != nil {
		return nil, err
	}
	d := &DB{name: f.Name, set: s, path: p, dir: s.c.Dir, parts: f.Parts, gone: f.Gone, log: s.c.log, turn: make(chan struct{}, 1), backing: make(chan struct{}, 1), readers: make(chan *conn, readerCount), unmade: make(chan *conn, readerCount), stopped: make(chan struct{}), closing: make(chan struct{}), epoch: newEpoch(), since: map[string]time.Time{}, uses: map[*use]struct{}{}, tried: time.Now()}
	if d.w, err = openConn(ctx, p, writing); err != nil {
		return nil, err
	}
	err = inOrder(
		func() error {
			if s.moved != f.Name {
				return nil
			}
			return f.forget(ctx, d.w) // before its mark, or a crash in between would let the old rows count
		},
		func() error { return d.start(ctx, s, f, judge) },
	)
	if err != nil {
		return nil, errors.Join(err, d.shut(context.WithoutCancel(ctx)))
	}
	return d, nil
}

// asked says of an error what the disk itself has to say. For SQLite a full disk is an I/O error
// while it opens a file, and a person would take that for damage. Nor does it tell a file that
// belongs to another user, as after a copy made by root, from one that nobody can write to.
func (s *Set) asked(p string, err error) error {
	if errors.Is(err, ErrDamaged) || !slices.Contains([]int{lib.SQLITE_IOERR, lib.SQLITE_CANTOPEN, lib.SQLITE_READONLY}, code(err)) {
		return err
	}
	e := inOrder(
		func() error { return mayWrite(p) },
		func() error { return mayWrite(walOf(p)) },
		func() error { return tryfile.Write(s.in("open.try")) },
	)
	switch {
	case errors.Is(e, unix.ENOSPC), errors.Is(e, unix.EDQUOT):
		return fmt.Errorf("%w: %w", ErrFull, err)
	case errors.Is(e, unix.EROFS):
		return fmt.Errorf("%w: %w", unix.EROFS, err)
	case errors.Is(e, fs.ErrPermission):
		return fmt.Errorf("%w: %w", fs.ErrPermission, err)
	}
	return err
}

// mayWrite asks the system whether the app may read and write a file. One that is not there is no
// question of rights.
func mayWrite(p string) error {
	if err := unix.Faccessat(unix.AT_FDCWD, p, unix.R_OK|unix.W_OK, unix.AT_EACCESS); !absent(err) {
		return err
	}
	return nil
}

// gone says whether a missing file has left its log.
func gone(p string) error {
	st, err := os.Stat(walOf(p))
	if err == nil && st.Size() > 0 {
		return fmt.Errorf("%w: %w", ErrMissing, ErrLogAlone)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return plain(err)
	}
	return ErrMissing
}

// usable looks at the mark in the file before SQLite does.
func (s *Set) usable(name, p string) (mark int64, err error) {
	mark, err = readMark(p)
	if err != nil || mark == 0 {
		return mark, err
	}
	own, err := markOf(p)
	if err != nil {
		return mark, err
	}
	if mark != own && !s.fuse && s.moved != name {
		return mark, ErrCopied
	}
	log, err := os.Lstat(walOf(p))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return mark, plain(err)
	}
	if (err != nil || log.Size() == 0) && (s.moved != name || !s.logGone) {
		return mark, ErrLogMissing
	}
	return mark, nil
}

func (d *DB) start(ctx context.Context, s *Set, f File, judge bool) error {
	h, in, err := readParts(ctx, d.w)
	if err != nil {
		return err
	}
	if judge {
		if d.behind, err = s.judge(h, in, f); err == nil && !d.behind { // an update looks at it after its steps
			err = leavesOut(ctx, d.w, f)
		}
		if err != nil {
			return err
		}
	}
	d.in = in
	own, err := markOf(d.path)
	if err != nil {
		return err
	}
	// The mark has to be in the main file before the first save: that is where a
	// copy of the file alone will have it.
	if err := d.w.do(ctx, fmt.Sprint("pragma application_id=", own)); err != nil {
		return known(err)
	}
	if err := d.w.carry(ctx, "full"); err != nil {
		return err
	}
	if !judge { // it is only made whole
		return nil
	}
	if err := d.hold(); err != nil {
		return err
	}
	d.damaged = damagedSince(d.path, own)
	// The goroutine of each belongs to whoever opens the store. That of the first read can
	// be in a bubble of testing/synctest, which could not end then.
	for range readerCount {
		d.unmade <- newConn(d.path, reading)
	}
	return nil
}

// reader returns a free reading connection, which goes back into d.readers. It opens one
// only when none is free: each reads the whole schema and has memory of its own.
func (d *DB) reader(ctx context.Context) (*conn, error) {
	select {
	case r := <-d.readers:
		return r, nil
	default:
	}
	select {
	case r := <-d.readers:
		return r, nil
	case r := <-d.unmade:
		err := d.inPlace()
		if err != nil && d.made.Load() > 0 { // those that are open still have it
			d.unmade <- r
			select {
			case r = <-d.readers:
				return r, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if err == nil {
			err = r.open(ctx)
		}
		if err != nil {
			d.unmade <- r
			return nil, cmp.Or(ctx.Err(), err)
		}
		d.made.Add(1)
		return r, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (d *DB) enter(what string) (*use, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case d.failed != nil:
		return nil, d.failed
	case d.over:
		return nil, ErrClosed
	}
	u := &use{what: what, since: time.Now()}
	d.uses[u] = struct{}{}
	return u, nil
}

func (d *DB) leave(u *use) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.uses, u)
	if len(d.uses) == 0 && d.idle != nil {
		close(d.idle)
		d.idle = nil
	}
}

// use is one save, read or the like that has the file open.
type use struct {
	what  string
	since time.Time
}

// inUse names what has the file open, the oldest first, for the log of an app that stops.
func (d *DB) inUse() string {
	d.mu.Lock()
	all := slices.SortedFunc(maps.Keys(d.uses), func(a, b *use) int { return a.since.Compare(b.since) })
	d.mu.Unlock()
	var says []string
	for len(all) > 0 {
		first := all[0]
		n := len(all)
		all = slices.DeleteFunc(all, func(u *use) bool { return u.what == first.what })
		says = append(says, fmt.Sprintf("%d %s for %s", n-len(all), first.what, time.Since(first.since).Round(time.Millisecond)))
	}
	return strings.Join(says, ", ")
}

// say logs what has come up. The app's logger may use the store, or close it, so
// that is once the save has given everything back.
func (d *DB) say() {
	d.mu.Lock()
	all := d.unsaid
	d.unsaid = nil
	d.mu.Unlock()
	for _, log := range all {
		log()
	}
}

func (d *DB) failure() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.failed
}

// fail stops the file: from here on nobody knows what a save or a read would
// rest on.
func (d *DB) fail(cause error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failed == nil {
		d.failed = fmt.Errorf("%w: %w", ErrUnknown, cause)
		close(d.stopped)
		d.unsaid = append(d.unsaid, func() { d.log().Error("sqlitestore.save.unknown", "file", d.name, "error", cause) })
	}
	return d.failed
}

// Stopped is closed when nobody knows how a save ended. Every save and read is
// refused from then on. The app ends itself, or closes the set and opens it
// again.
func (d *DB) Stopped() <-chan struct{} { return d.stopped }

// saving and reading are in the context of a save's and a read's function.
type (
	saving  struct{}
	insideR struct{ d *DB }
)

// Save runs fn once, in a transaction that nobody else saves beside, and
// returns nil when it is on the disk. When fn returns an error, panics, or the
// context ends before the commit, nothing is saved. [ErrUnknown] means that
// nobody knows.
//
// Saves wait for each other, so fn does nothing slow: no network, no other
// file, no person. A save inside it, also of another file, and a read of the
// same file are [ErrNested]: two such saves could wait for each other for good,
// and the read would not see what this one has done.
func (d *DB) Save(ctx context.Context, fn func(context.Context, *Tx) error) error {
	return d.inTurn(ctx, func() (err error) {
		start, saved, before := time.Now(), false, d.written()
		defer func() { // counted after a panic too
			took, wrote := time.Since(start), d.written() > before
			d.count(func(n *counts) {
				n.took += took
				if n.ended(start, saved, wrote, d.refusal) {
					d.tryLater()
				}
				if took > longSave {
					n.long++
					d.unsaid = append(d.unsaid, func() { d.log().Warn("sqlitestore.save.long", "file", d.name, "seconds", took.Seconds()) })
				}
			})
		}()
		err = d.save(ctx, fn)
		saved = err == nil
		return err
	})
}

// written counts the rows that were ever changed, while saves fail. One that changes none
// never comes to the disk, so it does not show that the disk takes something again.
func (d *DB) written() (rows int64) {
	d.mu.Lock()
	fails := !d.n.failingSince.IsZero()
	d.mu.Unlock()
	if fails {
		_ = d.w.QueryRowContext(context.Background(), "select total_changes()").Scan(&rows) // without an answer nothing is shown
	}
	return rows
}

func (d *DB) save(ctx context.Context, fn func(context.Context, *Tx) error) error {
	tx, committing, hooks := &Tx{c: d.w, set: d.set, epoch: d.epoch, saves: true}, false, testhook.For(d)
	// Runs after a panic or runtime.Goexit in fn too, and the panic goes on.
	defer func() {
		if !committing {
			_ = tx.end()
			d.w.app.Store(false)
			_ = d.takeBack() // what it finds stops the file, and the save has failed anyway
		}
	}()
	if d.refusal = unsaved(d.w.do(ctx, "begin immediate")); d.refusal != nil {
		return d.refusal
	}
	d.w.app.Store(true)
	err := fn(context.WithValue(context.WithValue(ctx, saving{}, true), insideR{d}, tx), tx)
	d.refusal = tx.end() // the function can have an error of its own for it
	if err == nil {
		err = d.refusal
	}
	d.w.app.Store(false)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		d.refusal = d.mayEnd(hooks.Before)
		err = d.refusal
	}
	if err != nil {
		return err
	}
	committing = true
	// Never broken off: a commit that is interrupted could have ended either way.
	commit := func() error { return d.w.do(context.WithoutCancel(ctx), "commit") }
	if hooks.Commit != nil {
		err = hooks.Commit(commit)
	} else {
		err = commit()
	}
	switch code(err) {
	case 0:
		if err == nil {
			d.tell(tx.changes)
			d.refusal = d.inPlace() // it can have gone at this moment, and the save with it
			return d.refusal
		}
	case lib.SQLITE_BUSY, lib.SQLITE_FULL, lib.SQLITE_CONSTRAINT: // refused, nothing written
		if e := d.takeBack(); e != nil {
			d.refusal = e
			return e
		}
		d.refusal = known(err)
		return d.refusal
	}
	d.refusal = d.fail(err)
	return d.refusal
}

// mayEnd is the last look before a commit.
func (d *DB) mayEnd(before func() error) error {
	if before != nil {
		if err := before(); err != nil {
			return err
		}
	}
	return inOrder(d.inPlace, d.writable)
}

// writable is [ErrDisk] on a file system that can only be read by now: Linux turns one so after an
// error of the disk. SQLite finds it in the middle of a commit, and then nobody would know how
// that has ended.
func (d *DB) writable() error {
	var s unix.Statfs_t
	if testhook.ReadOnly.Load() || unix.Statfs(d.path, &s) == nil && s.Flags&unix.ST_RDONLY != 0 {
		return fmt.Errorf("%w: it can only be read now", ErrDisk)
	}
	return nil
}

// takeBack ends the transaction. SQLite has done so by itself after some errors.
func (d *DB) takeBack() error {
	err := d.w.do(context.Background(), "rollback")
	if err != nil && code(err) != lib.SQLITE_ERROR { // no transaction is active
		return d.fail(err)
	}
	return nil
}

// Read runs fn on one moment of the file: all its queries see the same state,
// whatever is saved meanwhile. It has at most 30 seconds. Read what is needed
// into memory and return; do not answer a request from inside.
func (d *DB) Read(ctx context.Context, fn func(context.Context, *Tx) error) error {
	if ctx.Value(insideR{d}) != nil {
		return ErrNested
	}
	u, err := d.enter("read")
	if err != nil {
		return err
	}
	defer d.leave(u)
	ctx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	r, err := d.reader(ctx)
	if err != nil {
		return err
	}
	tx := &Tx{c: r, set: d.set, epoch: d.epoch}
	defer func() {
		_ = tx.end()
		r.app.Store(false)
		if e := r.do(context.Background(), "rollback"); e != nil && code(e) != lib.SQLITE_ERROR {
			d.log().Warn("sqlitestore.read.end_failed", "file", d.name, "error", e)
		}
		d.readers <- r
	}()
	if h := testhook.For(d); h.Read != nil {
		if e := h.Read(); e != nil {
			return e
		}
	}
	if e := r.do(ctx, "begin"); e != nil {
		return known(e)
	}
	r.app.Store(true)
	err = fn(context.WithValue(ctx, insideR{d}, tx), tx)
	if e := tx.end(); err == nil {
		err = e
	}
	// What was read may rest on a save that is not there after a power cut.
	if e := d.failure(); e != nil {
		return e
	}
	return err
}

// long is the context for work that takes minutes in a large file. It ends as well when the
// file is being closed: the close waits for whoever is at work. The error is [ErrClosed]
// then.
func (d *DB) long(ctx context.Context) (_ context.Context, done func(err *error)) {
	ctx, cancel := context.WithCancelCause(ctx)
	finished := make(chan struct{})
	go func() {
		select {
		case <-d.closing:
			cancel(ErrClosed)
		case <-finished:
		}
	}()
	return ctx, func(err *error) {
		if errors.Is(context.Cause(ctx), ErrClosed) && (errors.Is(*err, context.Canceled) || code(*err) == lib.SQLITE_INTERRUPT) {
			*err = fmt.Errorf("%w: %w", ErrClosed, *err)
		}
		close(finished)
		cancel(nil)
	}
}

// lock lets nobody in any more, and ends the work of [DB.long].
func (d *DB) lock() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.over = true
	if d.trial != nil {
		d.trial.Stop()
	}
	select {
	case <-d.closing:
	default:
		close(d.closing)
	}
}

// close waits until nobody uses the file and closes it.
func (d *DB) close(ctx context.Context) error {
	d.lock()
	d.mu.Lock()
	var idle chan struct{}
	if len(d.uses) > 0 {
		if d.idle == nil {
			d.idle = make(chan struct{})
		}
		idle = d.idle
	}
	d.mu.Unlock()
	if idle != nil {
		select {
		case <-idle:
		case <-ctx.Done():
			if open := d.inUse(); open != "" { // else the last one has just left
				return fmt.Errorf("%w: %s still has %s: %w", ErrBusy, d.name, open, ctx.Err())
			}
		}
	}
	d.endListeners()
	// Nobody uses it any more, so this is short, and goes to its end.
	return d.shut(context.WithoutCancel(ctx))
}

// shut closes the connections. In good order the log is carried into the file
// and the mark is taken off. Otherwise, as after a save whose end nobody knows,
// the log stays as it is, for the next opening to write anew.
func (d *DB) shut(ctx context.Context) error {
	var errs []error
	for {
		select {
		case r := <-d.readers:
			errs = append(errs, r.close())
			continue
		case r := <-d.unmade:
			errs = append(errs, r.close())
			continue
		default:
		}
		break
	}
	whole := d.failure() == nil && len(d.in.all) > 0
	if whole {
		err := inOrder(
			func() error { return d.w.carry(ctx, "full") }, // before the mark says so
			func() error { return known(d.w.do(ctx, "pragma application_id=0")) },
			func() error { return d.w.settle(ctx) },
		)
		errs, whole = append(errs, err), err == nil
	}
	if !whole {
		out, err := keepOut(d.path)
		switch {
		case err == nil:
			defer out.Close()
		case !absent(err): // the connection stays, so the folder stays locked
			return errors.Join(append(errs, fmt.Errorf("%w: %w", ErrBusy, err))...)
		}
	}
	return errors.Join(append(errs, d.w.close())...)
}
