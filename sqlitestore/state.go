package sqlitestore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/cplieger/go/filesafe"
)

// The codes of [State.Conditions], for the app's health, metrics and pages.
const (
	// CondUnknown: nobody knows how a save ended, and the file takes no more.
	CondUnknown = "store_end_unknown"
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
	// CondReach: others can read the folder of the files.
	CondReach = "store_folder_open"
)

// Conditions are all codes there are, for a program that starts each at zero.
func Conditions() []string {
	return []string{CondUnknown, CondFull, CondNearFull, CondDiskLow, CondLogLong, CondReach}
}

const (
	longLog = 64 << 20
	lowDisk = 256 << 20 // enough for any small file
)

// State is how a file is. The counts are those since it was opened.
type State struct {
	// Bytes is the size of the data with what is still in the log, FreeBytes what
	// of it is unused and will be used again, LogBytes the size of the log.
	Bytes, FreeBytes, LogBytes int64
	// MaxBytes is the limit, 0 without one.
	MaxBytes int64
	// DiskBytes is the room left on the disk.
	DiskBytes int64
	// Saves that are on the disk, those that were not saved, those that took
	// longer than a second, and the time all of them took.
	Saves, NotSaved, Long uint64
	SaveTime              time.Duration
	// Waiting is how many saves wait for their turn.
	Waiting int
	// Reach says who else can read the folder, and is empty for nobody.
	Reach string
	// Unknown is set after a save whose end nobody knows.
	Unknown bool
}

type counts struct {
	saves, notSaved, long uint64
	took                  time.Duration
	waiting               int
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
	add(s.MaxBytes > 0 && used >= s.MaxBytes-s.MaxBytes/100, CondFull)
	add(s.MaxBytes > 0 && used >= s.MaxBytes/5*4 && used < s.MaxBytes-s.MaxBytes/100, CondNearFull)
	add(s.DiskBytes < max(s.Bytes, lowDisk), CondDiskLow)
	add(s.LogBytes > longLog, CondLogLong)
	add(s.Reach != "", CondReach)
	return all
}

// State reads how the file is. It asks SQLite for two numbers and is cheap.
func (d *DB) State(ctx context.Context) (State, error) {
	d.mu.Lock()
	s := State{Saves: d.n.saves, NotSaved: d.n.notSaved, Long: d.n.long, SaveTime: d.n.took, Waiting: d.n.waiting, Unknown: d.failed != nil, MaxBytes: d.max}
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
		func() error {
			r, err := filesafe.CheckDataDir(d.dir)
			if r != nil {
				s.Reach = r.String()
			}
			return plain(err)
		},
	)
	if err != nil || s.Unknown {
		return s, err
	}
	err = d.asStore(ctx, func(c *conn) error {
		return c.QueryRowContext(ctx, "select page_count * page_size, freelist_count * page_size from pragma_page_count, pragma_freelist_count, pragma_page_size").Scan(&s.Bytes, &s.FreeBytes)
	})
	return s, err
}

// asStore runs do on a reading connection, for the store itself.
func (d *DB) asStore(ctx context.Context, do func(*conn) error) error {
	if err := d.enter(); err != nil {
		return err
	}
	defer d.leave()
	select {
	case r := <-d.readers:
		defer func() { d.readers <- r }()
		return known(do(r))
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Limit sets how large the file may grow, 0 for no limit. A save beyond it is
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

// Shrink gives room of deleted rows back to the disk, in steps so small that no
// save waits long. SQLite uses that room again by itself, so this is for a file
// that will stay smaller.
func (d *DB) Shrink(ctx context.Context) error {
	for {
		var before, after int64
		err := d.inTurn(ctx, func() error {
			err := d.w.QueryRowContext(ctx, "pragma freelist_count").Scan(&before)
			if err == nil && before > 0 {
				err = errors.Join(d.w.do(ctx, "pragma incremental_vacuum(256)"), d.w.QueryRowContext(ctx, "pragma freelist_count").Scan(&after))
			}
			return known(err)
		})
		if err != nil || after == 0 || after >= before {
			return err
		}
	}
}

// inTurn runs do where a save would run, outside a transaction.
func (d *DB) inTurn(ctx context.Context, do func() error) error {
	if err := d.enter(); err != nil {
		return err
	}
	defer d.leave()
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
