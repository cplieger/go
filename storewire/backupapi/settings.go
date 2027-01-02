package backupapi

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/settingsapi"
)

type (
	// Hour is an hour of the day in the time zone that the state names.
	Hour int
	// Kept is how many backups of a kind stay, 0 for none.
	Kept int
)

// Range is that of a clock.
func (Hour) Range() (lo, hi int64) { return 0, 23 }

// Range bounds the number.
func (Kept) Range() (lo, hi int64) { return 0, mostKept }

const mostKept = 1000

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

// keepFewer is the action that a person is asked for by a save of fewer kept backups.
const keepFewer = "keep_fewer_backups"

// removes says that a run removes old backups of a kind after this change. While none is
// made the old ones stay, however many there are, and the first run after that leaves only
// as many as it is told.
func removes(was, now Kept) bool { return now < was || was <= 0 && now > 0 }

// Row is the calls of the section, for the Rows of the set that holds it. Who may save
// the app's settings may save it, an API key among them. A save after which the next run
// removes old backups asks for the right of Restore, and a person for its sign-in: whoever may
// only save the settings could have spoilt data push out every good backup. These are fewer
// kept ones, and a kind that is switched off or on again. By the row backups.settings knows
// the set as well.
func (c *Calls) Row() settingsapi.Row {
	return &settingsapi.Section[Settings, settingsapi.NoSecrets]{
		Section: c.c.Section, Title: "Backups", Importer: &c.settings,
		RemoveRight: c.c.Restore.Scope, RemoveAction: keepFewer, RemoveByKey: !c.c.Restore.PersonOnly,
		Effects: []settingsapi.SectionEffect{{Effect: settingsapi.Deletes, Fields: []string{"nightly", "by_hand", "by_key"}}},
		Removes: func(was, now Settings) (fields []string) {
			for _, k := range []struct {
				field    string
				was, now Kept
			}{{"nightly", was.Nightly, now.Nightly}, {"by_hand", was.ByHand, now.ByHand}, {"by_key", was.ByKey, now.ByKey}} {
				if removes(k.was, k.now) {
					fields = append(fields, k.field)
				}
			}
			return fields
		},
	}
}

// bringSettings begins to bring the settings of a backup back. The data of today stays, and
// nothing starts again.
func (c *Calls) bringSettings(ctx context.Context, call httpwire.Call[httpwire.None, httpwire.None, SettingsOf, httpwire.None]) (Attempt, error) {
	end, err := c.alone()
	if err != nil {
		return Attempt{}, err
	}
	defer end()
	if e := c.settings.May(ctx); e != nil {
		return Attempt{}, e
	}
	if e := c.free(ctx); e != nil {
		return Attempt{}, e
	}
	p, err := c.part(ctx, call.Body.Run)
	if err != nil {
		return Attempt{}, err
	}
	i := slices.IndexFunc(p.all, func(b backup.Backup) bool { return b.File == c.c.SettingsFile })
	switch {
	case i < 0 && p.Refused == "":
		return Attempt{}, &httpwire.Error{
			Code: httpwire.CodeInvalidBody, Message: "this backup has no settings",
			Fields: []errcode.Field{{Path: "run", Code: errcode.FieldUnknown}},
		}
	case i < 0:
		return Attempt{}, &httpwire.Error{Code: errcode.Code(p.Refused)}
	case refusedOf(p.all[i].Fits) != "":
		return Attempt{}, &httpwire.Error{Code: errcode.Code(refusedOf(p.all[i].Fits))}
	}
	if e := p.agreed(call.Body.Agreed); e != nil {
		return Attempt{}, e
	}
	if e := c.before(ctx, Act{Does: DeedSettings, Run: p.Run.Run}); e != nil {
		return Attempt{}, e
	}
	a := Attempt{Began: time.Now(), Attempt: Name(rand.Text()), Run: p.Run.Run}
	c.mu.Lock()
	err = c.begin(a)
	c.mu.Unlock()
	if err != nil {
		return Attempt{}, err
	}
	c.Changed()
	go c.takeSettings(httpwire.Detached(ctx), a, p.all[i].Name) // the end of the store ends it
	return a, nil
}

func (c *Calls) takeSettings(ctx context.Context, a Attempt, name string) {
	var unread error
	in, err := c.settings.Import(ctx, func(ctx context.Context, s *settings.Settings, tables map[string]settings.GiveRows) (b []byte, err error) {
		b, err = c.c.Backups.Settings(ctx, name, s, tables)
		unread = err
		return b, err
	})
	if in.Sections != nil {
		a.Settings = &in
	}
	a.Failed = settingsTrouble(unread, err)
	if no, is := errors.AsType[*settingsapi.RefusedError](err); is {
		a.Fields = no.Fields
	}
	if err != nil {
		attrs := []slog.Attr{slog.String("run", string(a.Run)), slog.Bool("saved", a.Settings != nil), slog.Any("error", err)}
		if p, is := errors.AsType[*settingsapi.PanicError](err); is {
			attrs = append(attrs, p.Attrs...)
		}
		c.log().LogAttrs(ctx, slog.LevelWarn, "backup.settings_not_brought_back", attrs...)
	}
	c.end(a, func() {})
}

// settingsTrouble is what err is for a page. unread is the error of the backup: the same one
// from a function of the app is about something else.
func settingsTrouble(unread, err error) Trouble {
	_, refused := errors.AsType[*settingsapi.RefusedError](err)
	switch {
	case err == nil:
		return ""
	case refused:
		return TroubleRefused
	case unread == nil && errors.Is(err, sqlitestore.ErrUnknown):
		return TroubleUnknown
	case errors.Is(unread, sqlitestore.ErrDamaged), errors.Is(unread, sqlitestore.ErrForeign):
		return TroubleDamaged
	case unread != nil:
		return troubleOf(unread)
	case errors.Is(err, sqlitestore.ErrFull), errors.Is(err, sqlitestore.ErrNoRoom):
		return TroubleNoRoom
	default:
		return TroubleFailed
	}
}

func (c *Calls) log() *slog.Logger { return cmp.Or(c.c.Logger, slog.Default()) }

// Apply takes over what is saved. Call it at the app's start once the store is
// open, and from the Landed of the settings' set. It does not look at the folder
// of the backups, so a share that is away holds nothing up. While a number is saved that this
// version cannot read, no backup of its kind is removed, and before Apply has gone well once
// none at all. The same holds until somebody has confirmed the settings: the backups can be
// older than these ([settingsapi.Set.Begin]), and for a day after a save of fewer or that yes, which the
// first start after it gives once more ([settingsapi.SparedBefore]).
func (c *Calls) Apply(ctx context.Context) error {
	// Whoever reads the numbers last hands them over last, also beside the timer of again.
	c.applying.Lock()
	defer c.applying.Unlock()
	set := c.c.Open()
	if set == nil {
		return sqlitestore.ErrClosed
	}
	db, err := set.DB(c.c.SettingsFile)
	if err != nil {
		return err
	}
	var st settings.Stored[Settings]
	var confirmed bool
	var spared time.Time
	err = db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		if st, err = c.c.Section.Stored(ctx, tx); err != nil {
			return err
		}
		if spared, err = settingsapi.SparedBefore(ctx, tx, c.c.Section.Name); err != nil {
			return err
		}
		confirmed, err = settingsapi.Confirmed(ctx, tx, settingsapi.Deletes)
		return err
	})
	if err != nil {
		return err
	}
	if len(st.Invalid) > 0 {
		c.log().WarnContext(ctx, "backup.settings_unreadable", "fields", len(st.Invalid))
	}
	number := func(field string, n Kept) int {
		// Nobody knows how many somebody wanted, so none is removed. "body" is all of it.
		unread := n < 0 || slices.ContainsFunc(st.Invalid, func(f errcode.Field) bool { return f.Path == field || f.Path == "body" })
		switch {
		case !unread && n == 0: // no start value says so, and a kind that is off removes none
			return backup.None
		case unread || !confirmed || !spared.IsZero():
			return mostKept
		}
		return int(n)
	}
	now := st.Value
	c.hour.Store(int64(now.Hour))
	c.saved.Store(readable(st))
	keep := backup.Keep{Nightly: number("nightly", now.Nightly), ByHand: number("by_hand", now.ByHand), ByKey: number("by_key", now.ByKey)}
	c.again(spared)
	if err = c.c.Backups.SetKeep(keepEach(&c.c, keep)); err == nil {
		c.Changed() // the state names the time zone, which can be another one now
	}
	return err
}

// again calls Apply once more when the day is over for which a save of fewer spares all.
func (c *Calls) again(spared time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dayOver != nil {
		c.dayOver.Stop()
	}
	if spared.IsZero() {
		return
	}
	wait := time.Until(spared.Add(settingsapi.SpareTime)) + time.Second
	if wait <= time.Second { // it is the second day, which began with a start of the app
		wait = time.Hour
	}
	c.dayOver = time.AfterFunc(wait, func() {
		if err := c.Apply(context.Background()); err != nil && !errors.Is(err, sqlitestore.ErrClosed) {
			c.log().Warn("backup.fewer_not_kept", "error", err) // all stay until the next start or save
		}
	})
}

func keepEach(c *Config, k backup.Keep) map[string]backup.Keep {
	all := map[string]backup.Keep{}
	for _, f := range c.Store.Files {
		all[f.Name] = k
	}
	return all
}

// readable is what was saved, and nil where a part of it says nothing.
func readable(st settings.Stored[Settings]) *Settings {
	if len(st.Invalid) > 0 {
		return nil
	}
	return &st.Value
}

// Night is the hour of the nightly backup and the time zone it is in, for
// [backup.Backups.Nights].
func (c *Calls) Night() (hour int, zone *time.Location) { return int(c.hour.Load()), c.zone() }

// zone is never nil.
func (c *Calls) zone() *time.Location {
	if c.c.Zone == nil {
		return time.Local //nolint:gosmopolitan // that of the container
	}
	return cmp.Or(c.c.Zone(), time.Local) //nolint:gosmopolitan // see above
}
