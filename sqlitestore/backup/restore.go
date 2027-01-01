package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/internal/silent"
)

// Choice is what a person wants back.
type Choice struct {
	// Names are of the list, one for each file that comes back. Those of one run
	// belong together.
	Names []string
	// WithoutToday are the files for which a person has agreed after
	// [sqlitestore.ErrToday] to lose what only the one of today has.
	// [sqlitestore.FileOf] names the file, and so does [Change.File].
	WithoutToday []string
	// Back is a state from [sqlitestore.Earlier] in place of backups, or [Newest].
	Back string
	// Who asks for it stands in [Change] afterwards.
	Who string
	// Wish is a name that the asker makes up, and stands in [Change] as well. The app
	// often ends before a page has heard the answer to [Backups.Ask], and by it the page
	// knows its own wish again and does not ask twice.
	Wish string
}

// Newest is the newest earlier state that this version of the app can open.
const Newest = "newest"

// Restore puts backups in the place of the store's files, all of them or none, or goes
// back to an earlier state. The store has to be closed. Its errors are those of
// [sqlitestore.Restore] and [sqlitestore.Back], and [ErrNotOurs].
// [Backups.Last] says afterwards that it was done. A refusal is only returned, and leaves
// what waits for the next start.
func (b *Backups) Restore(ctx context.Context, c Choice) error {
	return b.instead(ctx, func() error {
		now := time.Now()
		err := b.bringBack(ctx, c)
		if err == nil {
			b.end(ctx, &wish{Choice: c, Asked: now, Begun: now}, time.Now(), "", nil)
		}
		return err
	})
}

// instead changes the store in place of what waits for the next start. That is taken back
// before, or a power cut right after the change would let the next start undo it. When do
// fails it waits again.
func (b *Backups) instead(ctx context.Context, do func() error) error {
	return b.alone(ctx, func() error {
		w, waited, err := b.withdraw(ctx)
		if err != nil {
			return err
		}
		if err = do(); err != nil && waited {
			return errors.Join(err, b.write(context.WithoutCancel(ctx), w))
		}
		return err
	})
}

func (b *Backups) bringBack(ctx context.Context, c Choice) error {
	switch c.Back {
	case "":
	case Newest:
		return sqlitestore.Back(ctx, b.c.Store, "", c.WithoutToday...)
	default:
		return sqlitestore.Back(ctx, b.c.Store, c.Back, c.WithoutToday...)
	}
	all, err := b.chosen(ctx, c)
	if err != nil {
		return err
	}
	return sqlitestore.Restore(ctx, b.c.Store, all...)
}

// chosen looks the names up, and refuses what can be seen before the store is touched. It
// waits for no share that is gone.
func (b *Backups) chosen(ctx context.Context, c Choice) ([]sqlitestore.Restoring, error) {
	c.Names, c.WithoutToday = slices.Clone(c.Names), slices.Clone(c.WithoutToday) // the look can outlive the call
	return silent.Call(ctx, silent.Look, func() ([]sqlitestore.Restoring, error) { return b.lookUp(ctx, c) })
}

func (b *Backups) lookUp(ctx context.Context, c Choice) ([]sqlitestore.Restoring, error) {
	if len(c.Names) == 0 {
		return nil, ErrNotOurs
	}
	dir, err := b.folder(false)
	if err != nil {
		return nil, err
	}
	all := make([]sqlitestore.Restoring, len(c.Names))
	for i, name := range c.Names {
		x, err := b.find(ctx, dir, name)
		if err != nil {
			return nil, fmt.Errorf("backup: %q: %w", name, err)
		}
		if why := map[Fit]error{StoreDamaged: sqlitestore.ErrDamaged, StoreNoAccess: ErrNoAccess, StoreNewer: sqlitestore.ErrNewer, StoreOtherApp: sqlitestore.ErrOther}[x.Fits]; why != nil {
			return nil, fmt.Errorf("backup: %q: %w", name, why)
		}
		all[i] = sqlitestore.Restoring{File: x.File, Backup: filepath.Join(dir, name), WithoutToday: slices.Contains(c.WithoutToday, x.File)}
	}
	return all, nil
}

// find looks up a name of the list. No caller can hand in a path.
func (b *Backups) find(ctx context.Context, dir, name string) (Backup, error) {
	if name == "" || filepath.Base(name) != name {
		return Backup{}, ErrNotOurs
	}
	return b.look(ctx, dir, name)
}

// othersCanChange asks for the folder, all those above it and the file. In one like /tmp
// everybody keeps their own.
func othersCanChange(dir, name string) bool {
	var nobody filesafe.Trust
	return nobody.CheckCustody(dir, false) != nil || nobody.CheckCustodyEntry(filepath.Join(dir, name)) != nil
}

// othersCanRead asks for the folder and for the file: the one alone lets nobody in.
func othersCanRead(dir, name string) bool {
	f, err := os.Open(filepath.Join(dir, name)) //nolint:gosec,nolintlint // a name of the list
	if err != nil {
		return false
	}
	defer f.Close()
	file, e1 := filesafe.CheckDataFile(f)
	folder, e2 := filesafe.CheckDataDir(dir)
	return (file != nil || errors.Is(e1, filesafe.ErrNotOwned)) && (folder != nil || errors.Is(e2, filesafe.ErrNotOwned))
}

// Reset puts new, empty files in the place of these, as [sqlitestore.Reset] does, and takes
// back what waits for the next start, as [Backups.Withdraw] does: whoever begins anew does
// not want an old backup afterwards. The store has to be closed.
func (b *Backups) Reset(ctx context.Context, files ...string) error {
	if len(files) == 0 {
		return nil
	}
	return b.instead(ctx, func() error { return sqlitestore.Reset(ctx, b.c.Store, files...) })
}
