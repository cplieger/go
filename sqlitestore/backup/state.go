package backup

import (
	"errors"
	"maps"
	"slices"
	"time"
)

// The codes of [State.Conditions].
const (
	// CondLate: the nightly backup is two hours late.
	CondLate = "backup_late"
	// CondFailed: the last try has failed.
	CondFailed = "backup_failed"
	// CondFolderGone: the folder a person has chosen is not there.
	CondFolderGone = "backup_folder_gone"
)

// Conditions are all codes there are, for a program that starts each at zero.
func Conditions() []string { return []string{CondLate, CondFailed, CondFolderGone} }

const late = 2 * time.Hour

// FileState is how the backups of one file stand.
type FileState struct {
	// LastGood is when the newest good one was made or found to be still right, and
	// Took how long that took.
	LastGood time.Time
	Took     time.Duration
	// LastFailed is later than LastGood while the last try has failed.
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
	Files      map[string]FileState
	Running    *Running // nil when none is
	Conditions []string
}

// State says how the backups stand.
func (b *Backups) State(now time.Time) State {
	_, err := b.folder(false)
	gone := errors.Is(err, ErrFolderGone)
	b.mu.Lock()
	defer b.mu.Unlock()
	s := State{Files: maps.Clone(b.files), Running: b.now}
	add := func(is bool, code string) {
		if is {
			s.Conditions = append(s.Conditions, code)
		}
	}
	failed := slices.ContainsFunc(slices.Collect(maps.Values(b.files)), func(x FileState) bool { return x.LastFailed.After(x.LastGood) })
	add(!b.due.IsZero() && now.After(b.due.Add(late)) && b.missing(b.due), CondLate)
	add(failed && !gone, CondFailed) // the folder is where to look, not the app
	add(gone, CondFolderGone)
	return s
}

func (b *Backups) running(r *Running) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.now = r
}

// note keeps how a try ended. Without a file it is one of all of them.
func (b *Backups) note(file string, start time.Time, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		b.failed = start
		b.c.Logger.Error("backup.failed", "file", file, "error", err)
	}
	for _, f := range b.c.Store.Files {
		if file != "" && f.Name != file {
			continue
		}
		s := b.files[f.Name]
		if err == nil {
			s.LastGood, s.Took = start, time.Since(start)
		} else {
			s.LastFailed = start
		}
		b.files[f.Name] = s
	}
}
