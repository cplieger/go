package sqlitestore

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sqlitestore/internal/testhook"
	"golang.org/x/sys/unix"
)

const (
	longLog = 64 << 20
	lowDisk = 256 << 20 // enough for any small file
	failing = 2 * time.Minute
)

// State is how a file is. The counts are those since it was opened.
type State struct {
	// Bytes is the size of the data with what is still in the log, FreeBytes what
	// of it is unused and will be used again, LogBytes the size of the log. While Why is set
	// one of these or DiskBytes can be 0 because nobody could ask, so show none then.
	Bytes, FreeBytes, LogBytes int64
	// MaxBytes is the limit, the smaller one of [DB.Limit] and [DB.SoftLimit], or [NoLimit].
	MaxBytes int64
	// DiskBytes is the room left on the disk.
	DiskBytes int64
	// Saves that are on the disk, those that were not saved, those that took
	// longer than a second, and the time all of them took.
	Saves, NotSaved, Long uint64
	SaveTime              time.Duration
	// Failed are those of NotSaved that SQLite or the disk has refused, and FailingSince is
	// when the first of them was since the last save that has changed a row on the disk, or
	// zero. What the app itself refuses, a rule of a table or a caller who gives up is none.
	// When nobody saves after a refusal, the store tries a small write itself every minute,
	// and FailingSince is zero again once that is on the disk. Once an hour, while somebody asks
	// for the state, it also writes a small file beside the store, and a disk that refuses that
	// counts too.
	Failed       uint64
	FailingSince time.Time
	// Waiting is how many saves wait for their turn.
	Waiting int
	// Unknown is set after a save whose end nobody knows.
	Unknown bool
	// Gone is set while the file or its log is not in its place, and saves are [ErrGone].
	Gone bool
	// DamagedSince is when [DB.Check] has first found the damage that the last one found
	// too, also before a restart, and zero without any.
	DamagedSince time.Time
	// Conditions are what is wrong, of [ConditionCodes], the one that says most first.
	Conditions []health.Condition
	// Unasked are the codes of which nobody can tell now, such as the room on a disk that has
	// gone, and Why is what kept the store from asking, for the log.
	Unasked []string
	Why     error
}

type counts struct {
	saves, notSaved, long, failed uint64
	failingSince                  time.Time
	byTry                         bool // no save has failed since then, only the small file
	took                          time.Duration
	waiting                       int
}

// ended counts a save, and says whether SQLite or the disk has refused it. Only one that
// has written shows that the disk takes something again.
func (n *counts) ended(start time.Time, saved, wrote bool, refusal error) (byDisk bool) {
	if saved {
		n.saves++
		if wrote {
			n.failingSince, n.byTry = time.Time{}, false
		}
		return false
	}
	n.notSaved++
	if refused(refusal) {
		n.failed++
		n.failingSince, n.byTry = cmp.Or(n.failingSince, start), false
		return true
	}
	return false
}

// quiet is for how long nobody has been refused when the store tries the disk itself.
const quiet = time.Minute

// hourly is how often the store looks whether the disk takes anything. More often would keep a
// disk awake that is meant to sleep.
const hourly = time.Hour

// tryHourly writes a small file beside the store once an hour. Else an app that saves seldom
// would learn of a full disk, or of one that turned read-only, from the person whose save it
// refuses. It is no save: one that fails at its last step would stop the store.
func (d *DB) tryHourly() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.over || d.failed != nil || !d.n.failingSince.IsZero() || time.Since(d.tried) < hourly {
		return
	}
	d.tried = time.Now()
	d.trial = time.AfterFunc(0, d.trySmall)
}

// trySmall has the verdict of the disk about a small file, and tries again in a minute while
// that is the only thing that has failed.
func (d *DB) trySmall() {
	u, err := d.enter("try of the disk")
	if err != nil {
		return
	}
	defer d.leave(u)
	if d.inPlace() != nil { // that is told as it is
		return
	}
	err = writeSmall(d.path + ".try")
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case noDisk(err):
		if d.n.failingSince.IsZero() {
			d.n.failingSince, d.n.byTry = time.Now(), true
		}
		d.tryLater()
	case d.n.byTry:
		d.n.failingSince, d.n.byTry = time.Time{}, false
	}
}

// writeSmall writes a file to the disk and takes it away again.
func writeSmall(p string) error {
	if h := testhook.SmallFile.Load(); h != nil {
		return (*h)()
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec,nolintlint // beside the app's own file
	if err != nil {
		return err
	}
	_, err = f.WriteString(strings.Repeat("try ", 4096)) // too much for a file system that keeps small ones with their names
	return errors.Join(err, f.Sync(), f.Close(), os.Remove(p))
}

// noDisk says that the disk takes nothing. Any other error, such as too many open files, says
// nothing about it.
func noDisk(err error) bool {
	return slices.ContainsFunc([]error{unix.ENOSPC, unix.EDQUOT, unix.EROFS, unix.EIO}, func(is error) bool { return errors.Is(err, is) })
}

// tryLater has the store try the disk after a while. In a file with few saves one refusal
// would otherwise say for days that the disk takes nothing. d.mu is held.
func (d *DB) tryLater() {
	if d.trial != nil {
		d.trial.Stop()
	}
	if !d.over && d.failed == nil {
		try := d.tryDisk
		if d.n.byTry {
			try = d.trySmall
		}
		d.trial = time.AfterFunc(quiet, try)
	}
}

func (d *DB) tryDisk() {
	ctx, cancel := context.WithTimeout(context.Background(), quiet)
	defer cancel()
	s, err := d.State(ctx)
	err = errors.Join(err, s.Why)
	if err == nil && s.FailingSince.IsZero() { // somebody has saved meanwhile
		return
	}
	// Where the room is short, something small would fit and what the app saves would not.
	if err == nil && d.short(&s) {
		err = ErrFull
	}
	if err == nil {
		err = d.inTurn(ctx, func() error {
			e := d.save(ctx, func(ctx context.Context, tx *Tx) error {
				// SQLite writes no row that stays the same, but one that changes and comes back.
				return tx.own(func() error {
					return inOrder(
						func() error { return d.w.do(ctx, "update sqlitestore_store set id = id || '.'") },
						func() error { return d.w.do(ctx, "update sqlitestore_store set id = rtrim(id, '.')") },
					)
				})
			})
			if e == nil { // before another save can be refused
				d.count(func(n *counts) { n.failingSince = time.Time{} })
			}
			return e
		})
	}
	if err != nil {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.tryLater()
	}
}

// State reads how the file is. It asks SQLite for two numbers and is cheap. What cannot be
// asked is no error, since the rest is needed most then: [State.Unasked] names it. An error
// means that the store is closed or the context has ended.
func (d *DB) State(ctx context.Context) (State, error) {
	d.mu.Lock()
	s := State{Saves: d.n.saves, NotSaved: d.n.notSaved, Failed: d.n.failed, FailingSince: d.n.failingSince, Long: d.n.long, SaveTime: d.n.took, Waiting: d.n.waiting, Unknown: d.failed != nil, MaxBytes: d.limit(), DamagedSince: d.damaged}
	over := d.over
	d.mu.Unlock()
	s.Gone = d.inPlace() != nil
	if ctx.Value(saving{}) == nil { // the logger of the app can use the store
		defer d.say()
	}
	var noRoom, noSize error
	s.DiskBytes, noRoom = room(d.dir)
	if !s.Unknown && !s.Gone { // else it answers nothing, or only once a read has ended
		noSize = d.asStore(ctx, func(q asks) error {
			return q.QueryRowContext(ctx, "select page_count * page_size, freelist_count * page_size from pragma_page_count, pragma_freelist_count, pragma_page_size").Scan(&s.Bytes, &s.FreeBytes)
		})
	}
	unsized := s.Unknown || s.Gone || noSize != nil
	if unsized {
		s.Unasked = append(s.Unasked, CondFull, CondNearFull)
	}
	if noRoom != nil || unsized && s.DiskBytes >= lowDisk { // a large file needs more
		s.Unasked = append(s.Unasked, CondDiskLow)
	}
	st, noLog := os.Stat(walOf(d.path))
	if noLog == nil {
		s.LogBytes = st.Size()
	} else {
		s.Unasked = append(s.Unasked, CondLogLong)
	}
	d.wrong(&s)
	s.Why = errors.Join(noRoom, noSize, plain(noLog))
	d.tryHourly()
	if over || errors.Is(noSize, ErrClosed) {
		return s, ErrClosed
	}
	return s, ctx.Err()
}

// short says that the disk or SQLite may refuse a save for want of room. The limit of the app
// refuses nothing here.
func (d *DB) short(s *State) bool {
	d.mu.Lock()
	most := d.max
	d.mu.Unlock()
	return s.DiskBytes < max(s.Bytes, lowDisk) || most > 0 && s.Bytes-s.FreeBytes >= most/5*4
}

// asks is a connection or a transaction.
type asks interface {
	Queryer
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// asStore runs do on a reading connection, for the store itself.
// Inside a read or a save it is one of its queries: a rewrite can hold all others, and wait
// for this one.
func (d *DB) asStore(ctx context.Context, do func(asks) error) error {
	if tx, in := ctx.Value(insideR{d}).(*Tx); in {
		if err := ctx.Err(); err != nil { // as an error of a query it would end the save
			return err
		}
		return do(tx)
	}
	u, err := d.enter("look of the store")
	if err != nil {
		return err
	}
	defer d.leave(u)
	r, err := d.reader(ctx)
	if err != nil {
		return err
	}
	defer func() { d.readers <- r }()
	return known(do(r))
}

// NoLimit lets a file grow as far as the disk does, for [DB.Limit].
const NoLimit = 0

// Limit sets how large the file may grow, or [NoLimit]. A save beyond it is
// [ErrFull] and saves nothing. The file keeps no limit, so the app sets it after
// every opening. One below the present size stops growth where it is.
func (d *DB) Limit(ctx context.Context, bytes int64) error {
	return d.inTurn(ctx, func() error {
		pages := int64(0xfffffffe) // SQLite's own
		if bytes > 0 {
			var size int64
			if err := d.w.QueryRowContext(ctx, "pragma page_size").Scan(&size); err != nil {
				return known(err)
			}
			pages = max(1, bytes/size)
		}
		if err := d.w.do(ctx, fmt.Sprint("pragma max_page_count=", pages)); err != nil {
			return known(err)
		}
		d.mu.Lock()
		d.max = bytes
		d.mu.Unlock()
		return nil
	})
}

// saveOwn is a save of the store itself.
func (d *DB) saveOwn(ctx context.Context, do func(*conn) error) error {
	return d.inTurn(ctx, func() error {
		return d.save(ctx, func(_ context.Context, tx *Tx) error { return tx.own(func() error { return do(tx.c) }) })
	})
}

// SoftLimit names the size from which on the app itself takes nothing new, for an app whose
// file still has to take what makes room, such as a deletion. Nothing holds it here: only
// [State.MaxBytes], the conditions and the figures go by it, where it is below that of
// [DB.Limit]. [NoLimit] takes it back.
func (d *DB) SoftLimit(bytes int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.soft = bytes
}

// limit is the smaller of the two limits, or [NoLimit]. d.mu is held.
func (d *DB) limit() int64 {
	if d.max > 0 && d.soft > 0 {
		return min(d.max, d.soft)
	}
	return max(d.max, d.soft)
}

// inTurn runs do where a save would run, outside a transaction.
func (d *DB) inTurn(ctx context.Context, do func() error) error {
	if ctx.Value(saving{}) != nil {
		return ErrNested
	}
	u, err := d.enter("save")
	if err != nil {
		return err
	}
	defer d.say() // after the two below
	defer d.leave(u)
	return d.atTurn(ctx, do)
}

// atTurn is inTurn for somebody who has entered.
func (d *DB) atTurn(ctx context.Context, do func() error) error {
	d.count(func(n *counts) { n.waiting++ })
	select {
	case d.turn <- struct{}{}:
		d.count(func(n *counts) { n.waiting-- })
	case <-ctx.Done():
		d.count(func(n *counts) { n.waiting-- })
		return ctx.Err()
	}
	defer func() { <-d.turn }()
	if err := errors.Join(d.failure(), ctx.Err()); err != nil {
		return err
	}
	return do()
}

func (d *DB) count(do func(*counts)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	do(&d.n)
}
