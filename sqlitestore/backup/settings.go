package backup

import (
	"context"
	"slices"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
)

// Settings returns the settings of a backup without its data, as the file that
// [settings.Settings.Import] takes. The app runs meanwhile, and nothing of today changes.
// name is the backup of the file that has the settings, and s and tables are as in
// [settings.Settings.Export]. What cannot be brought back is refused as by
// [Backups.CarryOut]: [ErrNotOurs], [ErrFolderGone], [sqlitestore.ErrNewer],
// [sqlitestore.ErrDamaged] and the others. Beside a run it is [ErrRunning]. No backup has a
// secret, so a person gives those again where today's do not fit.
func (b *Backups) Settings(ctx context.Context, name string, s *settings.Settings, tables map[string]settings.GiveRows) ([]byte, error) {
	// It needs as much room beside the store as a backup does.
	if err := b.take(ctx, ByHand); err != nil {
		return nil, err
	}
	defer func() { <-b.turn }()
	from, err := b.chosen(ctx, Choice{Names: []string{name}})
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(b.c.Store.Files, func(f sqlitestore.File) bool {
		return f.Name == from[0].File && slices.ContainsFunc(f.Parts, func(p sqlitestore.Part) bool { return p.Name == s.Part().Name })
	}) {
		return nil, ErrNotOurs // the backup of a file without settings
	}
	set := b.c.Open()
	if set == nil {
		return nil, sqlitestore.ErrClosed
	}
	file, err := set.InBackup(from[0])
	if err != nil {
		return nil, err
	}
	return s.Export(ctx, file, tables)
}
