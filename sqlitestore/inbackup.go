package sqlitestore

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/cplieger/go/sqlitestore/internal/silent"
)

// InBackup is one file of the store as a backup has it.
type InBackup struct {
	s    *Set
	d    *DB
	path string
	file File
}

// InBackup returns a file as a backup has it, to read a part of it while the app runs. The
// backup is not brought back, and nothing of today changes. WithoutToday means nothing here.
func (s *Set) InBackup(r Restoring) (*InBackup, error) {
	d, err := s.DB(r.File)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(s.c.Files, func(f File) bool { return f.Name == r.File })
	return &InBackup{s: s, d: d, path: r.Backup, file: s.c.Files[i]}, nil
}

// LeavesOut is [DB.LeavesOut].
func (b *InBackup) LeavesOut(table string) (rows bool, columns []string) { return b.d.LeavesOut(table) }

// Read runs do over a copy of the backup, as [DB.Read] does over the file. It copies all of
// it each time, so call it once. The copy goes through the steps that the backup lacks, and
// no [Part.Restored] runs. What [Restore] refuses is refused with the same error. No backup
// is made meanwhile, and the end of the store ends it.
func (b *InBackup) Read(ctx context.Context, do func(ctx context.Context, tx *Tx) error) (err error) {
	u, e := b.d.enter("look into a backup")
	if e != nil {
		return e
	}
	defer b.d.leave(u)
	ctx, ended := b.d.long(ctx)
	defer ended(&err)
	done, err := b.d.noBackup(ctx)
	if err != nil {
		return err
	}
	defer done()
	room := filepath.Join(b.d.dir, scratchName)
	if e := os.Mkdir(room, 0o700); e != nil && !errors.Is(e, fs.ErrExist) {
		return plain(e)
	}
	p := filepath.Join(room, rand.Text())
	defer func() { err = errors.Join(err, remove(p)) }()
	return inOrder(
		func() error { return b.fetch(ctx, room, p) },
		func() error { return with(ctx, p, scratch, func(c *conn) error { return b.catchUp(ctx, c) }) },
		func() error { return with(ctx, p, looking, func(c *conn) error { return c.runOver(ctx, do) }) },
	)
}

// runOver runs a function of the app over a file that is none of its own.
func (c *conn) runOver(ctx context.Context, do func(ctx context.Context, tx *Tx) error) error {
	tx := &Tx{c: c}
	c.app.Store(true)
	defer c.app.Store(false)
	err := do(ctx, tx)
	return cmp.Or(err, tx.end())
}

// fetch copies the backup, which can lie on a share that is gone.
func (b *InBackup) fetch(ctx context.Context, room, to string) error {
	f, err := silent.Call(ctx, silent.Look, func() (*os.File, error) { return os.Open(b.path) })
	if err != nil {
		return plain(err)
	}
	defer func() { go f.Close() }() // it was only read, and a share can hang here too
	need, err := silent.Call(ctx, silent.Look, func() (int64, error) {
		x := &incoming{backup: f, as: changed{New: true}}
		e := x.look("")
		return x.need, e
	})
	if err != nil {
		return err
	}
	return inOrder(
		func() error { return enough(room, need+spare) },
		func() error { return putFromShare(ctx, f, to) },
	)
}

// catchUp makes the copy one of this version.
func (b *InBackup) catchUp(ctx context.Context, c *conn) error {
	h, in, err := readParts(ctx, c)
	if err != nil {
		return err
	}
	if in.this != b.file.Name {
		return fmt.Errorf("%w: it is of %q", ErrOther, in.this)
	}
	if _, err := b.s.judge(h, in, b.file); err != nil {
		return err
	}
	return inOrder(
		func() error { return b.s.asMade(ctx, c, b.file, h, filepath.Join(b.d.dir, scratchName, rand.Text())) },
		func() error { return sound(ctx, c) },
		func() error {
			return c.inTx(ctx, func() error {
				return inOrder(
					func() error { return b.s.catchUp(ctx, c, b.file.Parts, h) },
					func() error { return known(b.s.noteParts(ctx, c, b.file)) },
					func() error { return links(ctx, c) },
				)
			})
		},
	)
}
