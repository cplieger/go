package backup

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sqlitestore"
)

// The codes of [State.Conditions].
const (
	// CondLate: a nightly backup is two hours late.
	CondLate = "backup_late"
	// CondFailed: the last try has failed.
	CondFailed = "backup_failed"
	// CondFolderGone: the folder a person has chosen was not there at the last try.
	CondFolderGone = "backup_folder_gone"
	// CondOldStay: a backup that is too old could not be removed, so the folder grows.
	CondOldStay = "backup_old_stay"
)

// ConditionCodes are the codes of [State.Conditions], for the list of the app.
func ConditionCodes() health.Codes {
	good := []health.FactSpec{{Name: "last_good_at", Kind: health.FactInstant, Optional: true, Meaning: "When the last good backup was made, of the file for which that is longest ago. It is missing when a file has none."}}
	return health.Codes{
		{Name: CondFolderGone, Level: health.LevelProblem, Facts: good, Meaning: "The folder for the backups was not there at the last try."},
		{Name: CondFailed, Level: health.LevelProblem, Facts: good, Meaning: "The last try to make a backup has failed."},
		{Name: CondLate, Level: health.LevelProblem, Facts: good, Meaning: "A nightly backup is two hours late or more."},
		{Name: CondOldStay, Level: health.LevelWarning, Meaning: "A backup that is too old could not be removed, so the folder grows."},
	}
}

const late = 2 * time.Hour

// FileState is how the backups of one file stand.
type FileState struct {
	// LastGood is when the newest good one was made, of any kind, and Took how long
	// that took. LastNightly is when the last nightly one was.
	LastGood, LastNightly time.Time
	Took                  time.Duration
	// LastFailed is when the last try has failed, and zero when it has not.
	LastFailed time.Time
}

// Running is the file that is being saved. How far it is SQLite does not say:
// [FileState.Took] is how long the last one took.
type Running struct {
	File  string // empty before the first one, while [Config.Before] runs
	Since time.Time
}

// State is how the backups stand.
type State struct {
	Files   map[string]FileState
	Running *Running // nil when none is
	// Reach is who else can read the folder of the backups, as at the last look, and nil
	// when only the app can or nobody has looked. Of a folder that belongs to another user
	// nobody can say it. On a share it is often everybody, so the app decides whether to
	// say it.
	Reach *filesafe.Reach
	// Conditions are what is wrong, of [ConditionCodes], the one that says most first.
	Conditions []health.Condition
}

// State says how the backups stand. It reads no disk.
func (b *Backups) State(now time.Time) State {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := State{Files: maps.Clone(b.files), Running: b.now}
	if b.reach != nil {
		s.Reach = new(*b.reach)
	}
	s.Conditions = b.wrong(now)
	return s
}

// wrong are the conditions that hold now. b.mu is held.
func (b *Backups) wrong(now time.Time) (all []health.Condition) {
	failed := slices.ContainsFunc(slices.Collect(maps.Values(b.files)), func(x FileState) bool { return !x.LastFailed.IsZero() })
	b.red = b.red && failed
	is := map[string]bool{
		CondFolderGone: b.gone,
		CondFailed:     failed && !b.gone, // the folder is where to look, not the app
		CondOldStay:    len(b.stay) > 0,
	}
	if b.plan != nil && now.Sub(b.born) > late { // before its start the app could make none
		last, _ := b.plan(now.Add(-late))
		is[CondLate] = slices.ContainsFunc(b.c.Store.Files, func(f sqlitestore.File) bool { return b.lacks(f.Name, last) && now.Sub(b.on[f.Name]) > late })
	}
	for _, code := range ConditionCodes() {
		if !is[code.Name] {
			delete(b.since, code.Name)
			continue
		}
		b.since[code.Name] = cmp.Or(b.since[code.Name], now)
		c := health.Condition{Code: code.Name, Level: code.Level, Since: b.since[code.Name].UTC().Truncate(time.Second)}
		// A folder that a look has not found can be a NAS that sleeps. One that took no backup is a
		// fault, until it takes something again.
		c.Unhealthy = b.red && (code.Name == CondFailed || code.Name == CondFolderGone)
		if good := b.lastGood(); len(code.Facts) > 0 && !good.IsZero() {
			c.Facts.SetInstant("last_good_at", good)
		}
		all = append(all, c)
	}
	return all
}

// lastGood is when the last good backup was made of the file for which that is longest ago,
// of those that keep any, and zero when one has none. b.mu is held.
func (b *Backups) lastGood() (t time.Time) {
	first := true
	for _, f := range b.c.Store.Files {
		if !b.keep[f.Name].any() {
			continue
		}
		if x := b.files[f.Name].LastGood; first || x.Before(t) {
			t, first = x, false
		}
	}
	return t
}

// refresh works out from the folder when the last good backups were made. A person
// can have removed some, or brought others.
func (b *Backups) refresh(ctx context.Context) error {
	s, err := b.see(ctx, false, true)
	b.learn(&s, err)
	return err
}

// learn takes over what a look has found, unless a person has chosen another folder since.
func (b *Backups) learn(s *seen, err error) {
	b.learning.Lock()
	defer b.learning.Unlock()
	b.mu.Lock()
	old := b.looks != s.by
	b.mu.Unlock()
	if old {
		return
	}
	if err == nil {
		b.stand(s.Backups)
	}
	b.mu.Lock()
	b.dir, b.gone, b.reach = s.Dir, errors.Is(err, ErrFolderGone), s.reach
	b.red = b.red && (err != nil || !s.takes.Equal(b.failed)) // one can have failed since
	for _, name := range s.removed {
		delete(b.stay, name)
	}
	first := err == nil && !b.looked
	b.looked = b.looked || first
	b.wrong(time.Now())
	b.mu.Unlock()
	if first && s.reach != nil {
		b.c.log().Warn("backup.folder.reach_wide", "reach", s.reach.String())
	}
}

// stand takes over how the files stand, and keeps when the last try has failed.
func (b *Backups) stand(all []Backup) {
	files := b.standing(all)
	b.mu.Lock()
	defer b.mu.Unlock()
	for name, s := range b.files {
		x := files[name]
		x.LastFailed = s.LastFailed
		files[name] = x
	}
	b.files = files
	if b.plan == nil {
		return
	}
	last, _ := b.plan(time.Now())
	for name := range b.night {
		if !b.lacks(name, last) { // the share was away by day, and the night was good
			s := b.files[name]
			s.LastFailed = time.Time{}
			b.files[name] = s
			delete(b.night, name)
		}
	}
}

// standing is how each file stands by the backups of its own store.
func (b *Backups) standing(all []Backup) map[string]FileState {
	files := map[string]FileState{}
	for _, x := range inOrder(all) { // the newest first
		if x.Fits != "" || x.ahead() || b.strange(x) {
			continue
		}
		s := files[x.File]
		if s.LastGood.IsZero() {
			s.LastGood, s.Took = x.Made, x.Took
		}
		if s.LastNightly.IsZero() && x.Why == Nightly {
			s.LastNightly = x.Made
		}
		files[x.File] = s
	}
	return files
}

// strange says that a backup is of another machine, or of a store that is lost.
func (b *Backups) strange(x Backup) bool {
	db, err := b.db(x.File)
	return err == nil && db.Identity() != x.Store
}

func (b *Backups) running(r *Running) {
	defer b.changed()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.now = r
}

// note keeps how a try of these files ended. A person who has stopped it needs no word
// about a failure.
func (b *Backups) note(ctx context.Context, why Reason, files []string, made Backup, err error) {
	defer b.changed()
	if err != nil && ctx.Err() != nil {
		return
	}
	switch {
	case errors.Is(err, sqlitestore.ErrClosed): // the next try comes within the hour, or at the next start
		b.c.log().Warn("backup.ended_by_close", "file", strings.Join(files, ", "), "error", err)
	case err != nil:
		b.c.log().Error("backup.failed", "file", strings.Join(files, ", "), "error", err)
	default:
		b.c.log().Info("backup.made", "name", made.Name, "why", made.Why, "bytes", made.Bytes, "seconds", made.Took.Seconds())
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	b.gone = errors.Is(err, ErrFolderGone)
	if err != nil {
		b.failed, b.red = now, true
	}
	for _, name := range files {
		s := b.files[name]
		if err != nil && why == Nightly { // one by hand that fails after it makes nothing good
			b.night[name] = true
		}
		if err != nil {
			s.LastFailed = now
			b.fails[name]++
		} else {
			delete(b.night, name)
			s.LastGood, s.LastFailed, s.Took = now, time.Time{}, made.Took
		}
		if err == nil && made.Why == Nightly {
			s.LastNightly = now
		}
		b.files[name] = s
	}
	b.wrong(now) // so that each has the time of its beginning, and not of the next look
}
