package backup

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/cplieger/go/filesafe"
)

// The codes of [State.Conditions].
const (
	// CondLate: a nightly backup is two hours late.
	CondLate = "backup_late"
	// CondFailed: the last try has failed.
	CondFailed = "backup_failed"
	// CondFolderGone: the folder a person has chosen was not there at the last try.
	CondFolderGone = "backup_folder_gone"
	// CondOldStay: the last run could not remove a backup that is too old, so the folder
	// grows.
	CondOldStay = "backup_old_stay"
)

// Conditions are all codes there are, for a program that starts each at zero.
func Conditions() []string { return []string{CondLate, CondFailed, CondFolderGone, CondOldStay} }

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
	File  string
	Since time.Time
}

// State is how the backups stand.
type State struct {
	Files   map[string]FileState
	Running *Running // nil when none is
	// Conditions are what is wrong, the one that says most first.
	Conditions []string
}

// State says how the backups stand. It reads no disk.
func (b *Backups) State(now time.Time) State {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := State{Files: maps.Clone(b.files), Running: b.now}
	add := func(is bool, code string) {
		if is {
			s.Conditions = append(s.Conditions, code)
		}
	}
	add(b.gone, CondFolderGone)
	failed := slices.ContainsFunc(slices.Collect(maps.Values(b.files)), func(x FileState) bool { return !x.LastFailed.IsZero() })
	add(failed && !b.gone, CondFailed)           // the folder is where to look, not the app
	if b.plan != nil && now.Sub(b.born) > late { // before its start the app could make none
		last, _ := b.plan(now.Add(-late))
		add(b.missing(last), CondLate)
	}
	add(slices.Contains(slices.Collect(maps.Values(b.stay)), true), CondOldStay)
	return s
}

// refresh works out from the folder when the last good backups were made. A person
// can have removed some, or brought others.
func (b *Backups) refresh(ctx context.Context) error {
	f, err := b.List(ctx)
	if err == nil {
		b.stand(f.Backups)
	}
	b.mu.Lock()
	b.gone = errors.Is(err, ErrFolderGone)
	first := err == nil && !b.looked
	b.looked = b.looked || first
	b.mu.Unlock()
	if first {
		if reach, e := filesafe.CheckDataDir(f.Dir); e == nil && reach != nil {
			b.c.log().Warn("backup.folder.reach_wide", "reach", reach.String())
		}
	}
	return err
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

// note keeps how a try ended. Without a file it is one of all of them. A person who
// has stopped it needs no word about a failure.
func (b *Backups) note(ctx context.Context, file string, made Backup, err error) {
	defer b.changed()
	if err != nil && ctx.Err() != nil {
		return
	}
	if err != nil {
		b.c.log().Error("backup.failed", "file", file, "error", err)
	} else {
		b.c.log().Info("backup.made", "name", made.Name, "why", made.Why, "bytes", made.Bytes, "seconds", made.Took.Seconds())
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	b.gone = errors.Is(err, ErrFolderGone)
	if err != nil {
		b.failed = now
	}
	for _, f := range b.c.Store.Files {
		if file != "" && f.Name != file {
			continue
		}
		s := b.files[f.Name]
		if err != nil {
			s.LastFailed = now
		} else {
			s.LastGood, s.LastFailed, s.Took = now, time.Time{}, made.Took
		}
		if err == nil && made.Why == Nightly {
			s.LastNightly = now
		}
		b.files[f.Name] = s
	}
}
