package backupapi

import (
	"context"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/settingsapi"
)

type (
	// Hour is an hour of the day in the time zone of the container.
	Hour int
	// Kept is how many backups of a kind stay, 0 for none.
	Kept int
)

// Range is that of a clock.
func (Hour) Range() (lo, hi int64) { return 0, 23 }

// Range bounds the number.
func (Kept) Range() (lo, hi int64) { return 0, 1000 }

// Settings are what a person sets for the backups. Their folder is none of them:
// the store remembers it itself, so that it is still known when the store is lost.
type Settings struct {
	Hour Hour `json:"hour"`
	// Nightly, ByHand and ByKey say how many of each kind stay. With 0 none is made.
	Nightly Kept `json:"nightly"`
	ByHand  Kept `json:"by_hand"`
	ByKey   Kept `json:"by_key"`
}

// Section is the section "backups" for the app's settings. It belongs to the
// installation, so neither a backup nor a file of settings changes it.
func Section() *settings.Section[Settings] {
	return &settings.Section[Settings]{
		Name: "backups", Local: true,
		Default: func() Settings { return Settings{Hour: 2, Nightly: 7, ByHand: 7, ByKey: 3} },
	}
}

// Row is the calls of the section, for the Rows of the set that holds it. Who may
// bring a backup back may change it, in the same way.
func (c *Calls) Row() settingsapi.Row {
	return &settingsapi.Section[Settings, settingsapi.NoSecrets]{
		Section: c.c.Section, Title: "Backups", ReadRight: c.c.Restore.Scope, SaveAccess: c.c.Restore,
	}
}

// Apply takes over what is saved. Call it at the app's start once the store is
// open, and from the Landed of the settings' set. It does not look at the folder
// of the backups, so a share that is away holds nothing up.
func (c *Calls) Apply(ctx context.Context) error {
	set := c.c.Open()
	if set == nil {
		return sqlitestore.ErrClosed
	}
	db, err := set.DB(c.c.SettingsFile)
	if err != nil {
		return err
	}
	var now Settings
	err = db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		st, e := c.c.Section.Get(ctx, tx)
		now = st.Value
		return e
	})
	if err != nil {
		return err
	}
	number := func(n Kept) int {
		if n == 0 {
			return backup.None
		}
		return int(n)
	}
	keep := map[string]backup.Keep{}
	for _, f := range c.c.Store.Files {
		keep[f.Name] = backup.Keep{Nightly: number(now.Nightly), ByHand: number(now.ByHand), ByKey: number(now.ByKey)}
	}
	c.hour.Store(int64(now.Hour))
	return c.c.Backups.SetKeep(keep)
}

// Hour is the hour of the nightly backup, for [backup.Backups.Nights].
func (c *Calls) Hour() int { return int(c.hour.Load()) }
