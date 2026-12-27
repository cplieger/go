package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/cplieger/go/sqlitestore"
)

// ErrOthersCanChange says that somebody else than the app could have changed a
// backup, because of the rights of the file or its folder. A person decides whether
// to take it all the same.
var ErrOthersCanChange = errors.New("backup: others could have changed this backup")

// Choice is what a person wants back.
type Choice struct {
	// Names are of the list, one for each file that comes back. Those of one run
	// belong together.
	Names []string
	// Trusted goes on after [ErrOthersCanChange].
	Trusted bool
	// WithoutToday goes on after [sqlitestore.ErrToday], without what only a file of
	// today has that cannot be read. Of the others it is kept.
	WithoutToday bool
}

// Restore puts backups in the place of the store's files, all of them or none. The
// store has to be closed. Its errors are those of [sqlitestore.Restore],
// [ErrNotOurs] and [ErrOthersCanChange]. [sqlitestore.Back] returns to what was
// there before.
func (b *Backups) Restore(ctx context.Context, c Choice) error {
	dir, err := b.folder(false)
	if err != nil {
		return err
	}
	all := make([]sqlitestore.Restoring, len(c.Names))
	for i, name := range c.Names {
		x, err := b.find(ctx, dir, name)
		if err != nil {
			return fmt.Errorf("backup: %q: %w", name, err)
		}
		if x.Fits == StoreDamaged {
			return fmt.Errorf("backup: %q: %w", name, sqlitestore.ErrDamaged)
		}
		if x.OthersCanChange && !c.Trusted {
			return ErrOthersCanChange
		}
		all[i] = sqlitestore.Restoring{File: x.File, Backup: filepath.Join(dir, name), WithoutToday: c.WithoutToday}
	}
	return sqlitestore.Restore(ctx, b.c.Store, all...)
}

// find looks up a name of the list. No caller can hand in a path.
func (b *Backups) find(ctx context.Context, dir, name string) (Backup, error) {
	if name == "" || filepath.Base(name) != name {
		return Backup{}, ErrNotOurs
	}
	return b.look(ctx, dir, name)
}

// othersCanChange judges by the rights of the file and of its folder. In a folder
// that others can write to they can put another file in its place, unless it is
// one like /tmp, where everybody keeps their own.
func othersCanChange(dir string, st fs.FileInfo) bool {
	const others = 0o022
	folder, err := os.Stat(dir)
	if err != nil {
		return true
	}
	for _, x := range []fs.FileInfo{st, folder} {
		sys, is := x.Sys().(*syscall.Stat_t)
		if !is || sys.Uid != 0 && int(sys.Uid) != os.Geteuid() {
			return true
		}
	}
	return st.Mode()&others != 0 || folder.Mode()&others != 0 && folder.Mode()&fs.ModeSticky == 0
}
