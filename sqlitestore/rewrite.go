package sqlitestore

import (
	"context"
	"errors"
	"fmt"

	lib "modernc.org/sqlite/lib"
)

// Rewrite writes the file anew while it is open and empties its log. It gives the room of
// deleted rows back to the disk, and nothing that was deleted before is left in either.
// Saves wait for it, 2 or 3 seconds for 100 MB, and reads only for a moment at its end. So
// call it when nobody saves, and only when something was deleted that has to go: for the
// room alone the nightly run of the package backup calls it. It waits for a backup under
// way, so give ctx a limit: one to a share that has gone silent never ends. It needs room for the file
// twice more, else the error is [ErrNoRoom]. After an error the file is as good as before,
// but what was deleted can still be in it. The files that a change has replaced keep
// theirs, for as long as [Earlier] lists them.
func (d *DB) Rewrite(ctx context.Context) (err error) {
	if ctx.Value(insideR{d}) != nil {
		return ErrNested
	}
	u, e := d.enter("rewrite") // until the end: a close waits for both turns
	if e != nil {
		return e
	}
	defer d.leave(u)
	ctx, ended := d.long(ctx)
	defer ended(&err)
	done, err := d.noBackup(ctx) // one reads the log
	if err != nil {
		return err
	}
	defer done()
	err = d.atTurn(ctx, func() error {
		var n int64
		return inOrder(
			func() error { return d.words(ctx) },
			func() (err error) { n, err = used(ctx, d.w); return known(err) },
			func() error { return enough(d.dir, 2*n+spare) },
			func() error { return d.vacuum(ctx) },
			func() error { return d.w.carry(ctx, "passive") }, // most of it while reads go on
		)
	})
	if err != nil {
		return err
	}
	return d.logAnew(ctx)
}

// words takes those of deleted rows out of every search table, at once.
func (d *DB) words(ctx context.Context) error {
	return d.save(ctx, func(ctx context.Context, tx *Tx) error {
		return tx.own(func() error {
			search, err := searchTables(ctx, tx.c)
			for _, t := range search {
				if err == nil {
					err = tx.c.do(ctx, tell(t.name, "optimize"))
				}
			}
			return err
		})
	})
}

func (d *DB) vacuum(ctx context.Context) error {
	err := d.w.do(ctx, "vacuum")
	switch code(err) {
	case 0:
		if err == nil || ctx.Err() != nil {
			return err
		}
	case lib.SQLITE_BUSY, lib.SQLITE_FULL, lib.SQLITE_INTERRUPT, lib.SQLITE_CORRUPT: // nothing written
		return known(err)
	}
	if cannotRead(err) {
		return err
	}
	return d.fail(err)
}

// logAnew empties the log of the open file. Beside a file that is marked as open an
// empty log means a loss, so for that moment the file is marked as it is after an
// orderly close. It waits for the reads before its turn: one can wait for a save of its own.
func (d *DB) logAnew(ctx context.Context) error {
	var all, unmade []*conn
	defer func() {
		for _, r := range all {
			d.readers <- r
		}
		for _, r := range unmade {
			d.unmade <- r
		}
	}()
	for range readerCount { // nobody reads, and nobody begins to
		select {
		case r := <-d.readers:
			all = append(all, r)
		case r := <-d.unmade:
			unmade = append(unmade, r)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return d.atTurn(ctx, func() error { return d.logAnewAlone(ctx) })
}

func (d *DB) logAnewAlone(ctx context.Context) error {
	own, err := markOf(d.path)
	if err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx) // it is short, and half of it would leave the wrong mark
	mark := func(n int64) error { return known(d.w.do(ctx, fmt.Sprint("pragma application_id=", n))) }
	full := func() error { return d.w.carry(ctx, "full") }
	if e := full(); e != nil { // before the mark says so
		return e
	}
	err = inOrder(func() error { return mark(0) }, func() error { return d.w.settle(ctx) })
	if e := inOrder(func() error { return mark(own) }, full); e != nil {
		return d.fail(errors.Join(e, err))
	}
	return err
}
