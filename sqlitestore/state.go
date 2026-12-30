package sqlitestore

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"time"
)

// The codes of [State.Conditions], for the app's health, metrics and pages.
const (
	// CondUnknown: nobody knows how a save ended, and the file takes no more.
	CondUnknown = "store_end_unknown"
	// CondDamaged: the last [DB.Check] has found damage. A backup brings the data back.
	CondDamaged = "store_damaged"
	// CondFailing: for two minutes SQLite or the disk has refused every save.
	CondFailing = "store_saves_failing"
	// CondFull: the file has reached its limit.
	CondFull = "store_limit_reached"
	// CondNearFull: the file holds more than four fifths of its limit.
	CondNearFull = "store_limit_near"
	// CondDiskLow: the disk has less room than the file is large, so an update
	// or a backup may not fit.
	CondDiskLow = "store_disk_low"
	// CondLogLong: the log is longer than 64 MB, because a read stays open or
	// the disk is slow.
	CondLogLong = "store_log_long"
)

// Conditions are all codes there are, for a program that starts each at zero.
func Conditions() []string {
	return []string{CondUnknown, CondDamaged, CondFailing, CondFull, CondNearFull, CondDiskLow, CondLogLong}
}

const (
	longLog = 64 << 20
	lowDisk = 256 << 20 // enough for any small file
	failing = 2 * time.Minute
)

// State is how a file is. The counts are those since it was opened.
type State struct {
	// Bytes is the size of the data with what is still in the log, FreeBytes what
	// of it is unused and will be used again, LogBytes the size of the log.
	Bytes, FreeBytes, LogBytes int64
	// MaxBytes is the limit, or [NoLimit].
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
	// and FailingSince is zero again once that is on the disk.
	Failed       uint64
	FailingSince time.Time
	// Waiting is how many saves wait for their turn.
	Waiting int
	// Unknown is set after a save whose end nobody knows.
	Unknown bool
	// DamagedSince is when [DB.Check] has first found the damage that the last one found
	// too, also before a restart, and zero without any.
	DamagedSince time.Time
}

type counts struct {
	saves, notSaved, long, failed uint64
	failingSince                  time.Time
	took                          time.Duration
	waiting                       int
}

// ended counts a save, and says whether SQLite or the disk has refused it. Only one that
// has written shows that the disk takes something again.
func (n *counts) ended(start time.Time, saved, wrote bool, refusal error) (byDisk bool) {
	if saved {
		n.saves++
		if wrote {
			n.failingSince = time.Time{}
		}
		return false
	}
	n.notSaved++
	if refused(refusal) {
		n.failed++
		n.failingSince = cmp.Or(n.failingSince, start)
		return true
	}
	return false
}

// quiet is for how long nobody has been refused when the store tries the disk itself.
const quiet = time.Minute

// tryLater has the store try the disk after a while. In a file with few saves one refusal
// would otherwise say for days that the disk takes nothing. d.mu is held.
func (d *DB) tryLater() {
	if d.trial != nil {
		d.trial.Stop()
	}
	if !d.over && d.failed == nil {
		d.trial = time.AfterFunc(quiet, d.tryDisk)
	}
}

func (d *DB) tryDisk() {
	ctx, cancel := context.WithTimeout(context.Background(), quiet)
	defer cancel()
	s, err := d.State(ctx)
	if err == nil && s.FailingSince.IsZero() { // somebody has saved meanwhile
		return
	}
	// Where the room is short, something small would fit and what the app saves would not.
	if err == nil && s.short() {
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

// short says that a save may not find room.
func (s State) short() bool {
	return slices.ContainsFunc(s.Conditions(), func(c string) bool { return c == CondFull || c == CondNearFull || c == CondDiskLow })
}

// Conditions are the codes that hold now.
func (s State) Conditions() []string {
	var all []string
	add := func(is bool, code string) {
		if is {
			all = append(all, code)
		}
	}
	used := s.Bytes - s.FreeBytes
	add(s.Unknown, CondUnknown)
	add(!s.DamagedSince.IsZero(), CondDamaged)
	add(!s.FailingSince.IsZero() && time.Since(s.FailingSince) >= failing, CondFailing)
	add(s.MaxBytes > 0 && used >= s.MaxBytes-s.MaxBytes/100, CondFull)
	add(s.MaxBytes > 0 && used >= s.MaxBytes/5*4 && used < s.MaxBytes-s.MaxBytes/100, CondNearFull)
	add(s.DiskBytes < max(s.Bytes, lowDisk), CondDiskLow)
	add(s.LogBytes > longLog, CondLogLong)
	return all
}

// State reads how the file is. It asks SQLite for two numbers and is cheap.
func (d *DB) State(ctx context.Context) (State, error) {
	d.mu.Lock()
	s := State{Saves: d.n.saves, NotSaved: d.n.notSaved, Failed: d.n.failed, FailingSince: d.n.failingSince, Long: d.n.long, SaveTime: d.n.took, Waiting: d.n.waiting, Unknown: d.failed != nil, MaxBytes: d.max, DamagedSince: d.damaged}
	d.mu.Unlock()
	err := inOrder(
		func() (err error) { s.DiskBytes, err = room(d.dir); return err },
		func() error {
			st, err := os.Stat(walOf(d.path))
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return plain(err)
			}
			s.LogBytes = st.Size()
			return nil
		},
	)
	if err != nil || s.Unknown {
		return s, err
	}
	err = d.asStore(ctx, func(q asks) error {
		return q.QueryRowContext(ctx, "select page_count * page_size, freelist_count * page_size from pragma_page_count, pragma_freelist_count, pragma_page_size").Scan(&s.Bytes, &s.FreeBytes)
	})
	return s, err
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
	if err := d.enter(); err != nil {
		return err
	}
	defer d.leave()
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

// inTurn runs do where a save would run, outside a transaction.
func (d *DB) inTurn(ctx context.Context, do func() error) error {
	if ctx.Value(saving{}) != nil {
		return ErrNested
	}
	if err := d.enter(); err != nil {
		return err
	}
	defer d.say() // after the two below
	defer d.leave()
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
