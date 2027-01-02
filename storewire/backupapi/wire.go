package backupapi

import (
	"time"

	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/storewire/settingsapi"
)

type (
	// Number is a count, or a size in bytes.
	Number int64
	// Name is the name of a run, an attempt, a file or an earlier state, as an answer
	// gives it.
	Name string
	// Why is why a backup was made.
	Why string
	// Refused is the code that says why this version cannot take something back.
	Refused string
	// Outcome is why nothing was brought back.
	Outcome string
	// Condition is something that is wrong with the backups.
	Condition string
	// Trouble is why an attempt has failed.
	Trouble string
	// FolderName is a folder below [Config.Place], "." for the place itself, and empty
	// for the app's own folder.
	FolderName string
)

// Range is that of the integers JSON holds exactly.
func (Number) Range() (lo, hi int64) { return 0, 1<<53 - 1 }

// Bytes bounds a name.
func (Name) Bytes() (lo, hi int) { return 1, 255 }

// Wish is a name that a page makes up for what it asks, before it sends it. The app
// starts again right after its answer, so a page often never hears that: by its name
// it finds what became of it in the state, and what it sends again runs once.
type Wish string

// Bytes bounds a wish: a random name, and no number that two pages count up.
func (Wish) Bytes() (lo, hi int) { return 16, 64 }

// Bytes bounds a name.
func (FolderName) Bytes() (lo, hi int) { return 0, 255 }

// Values are the three reasons.
func (Why) Values() []string {
	return []string{string(backup.Nightly), string(backup.ByHand), string(backup.ByKey), string(unread)}
}

// unread is the Why of a backup that cannot be read.
const unread Why = "unknown"

// Values are the codes.
func (Refused) Values() []string {
	return []string{string(CodeNewer), string(CodeOlder), string(CodeDamaged), string(CodeOtherApp), string(CodeNoAccess)}
}

// Values are the refusals of the store.
func (Outcome) Values() (all []string) {
	for _, r := range []backup.Refusal{
		backup.RefusedLate, backup.RefusedCut, backup.RefusedUnknown, backup.RefusedNewer, backup.RefusedOlder, backup.RefusedDamaged,
		backup.RefusedForeign, backup.RefusedToday, backup.RefusedRoom, backup.RefusedFolderGone, backup.RefusedWithdrawn, backup.RefusedOther,
	} {
		all = append(all, string(r))
	}
	return all
}

// Values are the conditions of the store.
func (Condition) Values() []string { return backup.ConditionCodes().Names() }

// The troubles of an attempt.
const (
	TroubleRunning    Trouble = "running"     // another one was under way
	TroubleNotKept    Trouble = "not_kept"    // backups of this kind are switched off
	TroubleFolderGone Trouble = "folder_gone" // the chosen folder is not there
	TroubleNoRoom     Trouble = "no_room"
	TroubleDamaged    Trouble = "damaged" // the backup cannot be read, or somebody has changed it
	TroubleRefused    Trouble = "refused" // the app does not take these settings
	TroubleUnknown    Trouble = "unknown" // nobody knows whether these settings are saved
	// TroubleLost: the data was lost, and nobody has said yet how to go on. A backup of the
	// empty store would stand above those to choose from.
	TroubleLost   Trouble = "store_lost"
	TroubleFailed Trouble = "failed" // the log has it
)

// Values are the troubles.
func (Trouble) Values() []string {
	return []string{string(TroubleRunning), string(TroubleNotKept), string(TroubleFolderGone), string(TroubleNoRoom), string(TroubleDamaged), string(TroubleRefused), string(TroubleUnknown), string(TroubleLost), string(TroubleFailed)}
}

// Runs are the backups, the newest first.
type Runs struct {
	Runs []Run `json:"runs"`
	// SameDisk says that they lie on the disk of the data, so one broken disk takes
	// both.
	SameDisk bool `json:"same_disk"`
	// OthersCanChange and OthersCanRead say that somebody else than the app can do that
	// with one of them, or that this cannot be told. They stop nothing: who may do it is
	// the owner's choice.
	OthersCanChange bool `json:"others_can_change"`
	OthersCanRead   bool `json:"others_can_read"`
}

// Run is one backup of the app: the files that were made together.
type Run struct {
	// Made is when. Nothing has changed in it since UnchangedSince: the nights between
	// made the same one.
	Made           time.Time `json:"made"`
	UnchangedSince time.Time `json:"unchanged_since"`
	// Counts are how many of each thing are in it, by the app's own words.
	Counts map[string]Number `json:"counts"`
	Run    Name              `json:"run"`
	Why    Why               `json:"why"`
	// By is who made it, empty for a nightly one.
	By string `json:"by"`
	// Version is that of the app that made it.
	Version string `json:"version"`
	// Refused is left out when this version can take it back.
	Refused Refused `json:"refused,omitempty"`
	Files   []File  `json:"files"`
	// Without is what no backup holds, such as "sessions" or "connections.token".
	Without []string `json:"without"`
	// Missing are files of the app that this run does not have.
	Missing []string `json:"missing"`
	// Asks is what a person has to agree to before it is brought back. With other_store
	// in it, deleting it can take the backup of another server away. A today_unreadable
	// counts for a restore that takes its file, and for nothing else.
	Asks []Agreement `json:"asks"`
}

// File is one file of a run.
type File struct {
	// File is the file of the app, empty when the backup cannot be read, and Name what
	// it is called in the folder.
	File  string `json:"file"`
	Name  string `json:"name"`
	Bytes Number `json:"bytes"`
}

// Agreement is something a person has agreed to: other_store, that the backup is of
// another server with the same folder, or of a store that is gone; or
// today_unreadable:<file>, that what only the file of today has is lost, since it cannot be
// read. The asks of a run name each that a restore of it needs.
type Agreement string

// Bytes bounds one.
func (Agreement) Bytes() (lo, hi int) { return 1, 300 }

const (
	otherStore      = Agreement("other_store")
	todayUnreadable = "today_unreadable:"
)

// State is how the backups stand.
type State struct {
	// LastGood is when the last whole backup was made, and LastFailed when the last try
	// has failed. Each is left out when there was none.
	LastGood   *time.Time `json:"last_good,omitempty"`
	LastFailed *time.Time `json:"last_failed,omitempty"`
	// Running is when the backup began that is being made now, or the attempt that brings
	// the settings of one back.
	Running *time.Time `json:"running,omitempty"`
	// Change is what a person wanted back last, and how it went.
	Change *Change `json:"change,omitempty"`
	// Counts are how many of each thing there are now, by the words of a run's. One whose
	// file cannot be read is left out.
	Counts map[string]Number `json:"counts"`
	// Conditions are what is wrong, the one that says most first.
	Conditions []Condition `json:"conditions"`
	// RestartNote is the app's own sentence on what a restart cuts now.
	RestartNote string `json:"restart_note,omitempty"`
	// Settings are the hour and how many of each kind are to stay, as saved, for whoever may
	// see the backups and not the settings of the app. They are left out while they cannot
	// be read.
	Settings *Settings `json:"settings,omitempty"`
	// TimeZone is the one that the hour in the settings is in, such as Europe/Paris. It is
	// left out where the container's is used and has no name.
	TimeZone string `json:"time_zone,omitempty"`
}

// Change is what a person wanted back.
type Change struct {
	// Asked is when, and what the call answered. Ended is left out until it is over.
	Asked time.Time  `json:"asked"`
	Ended *time.Time `json:"ended,omitempty"`
	By    string     `json:"by"`
	// Run is the backup, while the list has it, and State the earlier state.
	Run   Name `json:"run,omitempty"`
	State Name `json:"state,omitempty"`
	// Refused is left out when it was done. Otherwise nothing has changed.
	Refused Outcome `json:"refused,omitempty"`
	// File is the file that a refusal is about, where it is about one.
	File string `json:"file,omitempty"`
	// Wish is the name that came with it, if one did.
	Wish Wish `json:"wish,omitempty"`
}

// Attempt is a backup that somebody has asked for, or the settings of one on their way
// back. The app knows the last twenty until it ends.
type Attempt struct {
	Began time.Time `json:"began"`
	// Ended is left out while it runs.
	Ended   *time.Time `json:"ended,omitempty"`
	Attempt Name       `json:"attempt"`
	// Run is what it made, and beside Failed it lacks a file. For settings it is the backup
	// they come from.
	Run    Name    `json:"run,omitempty"`
	Failed Trouble `json:"failed,omitempty"`
	// Settings is what came back. Beside Failed they are saved, but the app has not taken
	// over all of them. It does at its next start, or when somebody saves a setting.
	Settings *settingsapi.Imported `json:"settings,omitempty"`
	// Fields are what the app does not take of the settings, by section, such as mail.port.
	// Failed is then refused, and nothing is saved.
	Fields []settingsapi.Fault `json:"fields,omitempty"`
}

type attemptRef struct {
	Attempt Name `json:"attempt"`
}

type runRef struct {
	Run Name `json:"run"`
}

// Restore says what comes back.
type Restore struct {
	Run Name `json:"run"`
	// Files are the files of the app that come back, all of the run when it is left out.
	Files FileNames `json:"files,omitempty"`
	// Agreed is what the person has agreed to.
	Agreed []Agreement `json:"agreed,omitempty"`
	Wish   Wish        `json:"wish,omitempty"`
}

// SettingsOf says whose settings come back.
type SettingsOf struct {
	Run Name `json:"run"`
	// Agreed is what the person has agreed to.
	Agreed []Agreement `json:"agreed,omitempty"`
}

// FileNames are files of the app, at least one.
type FileNames []Name

// Count bounds the list: an empty one is not all of them.
func (FileNames) Count() (lo, hi int) { return 1, 100 }

// Back says to which earlier state the app goes back.
type Back struct {
	State  Name        `json:"state"`
	Agreed []Agreement `json:"agreed,omitempty"`
	Wish   Wish        `json:"wish,omitempty"`
}

// Withdraw names what is taken back, by the time that the call answered.
type Withdraw struct {
	Asked time.Time `json:"asked"`
}

// Asked is the answer to a wish. The app starts again now, and the change with
// this time in the state of the backups says how it went.
type Asked struct {
	Asked time.Time `json:"asked"`
}

// Replaced are the earlier states, the newest first.
type Replaced struct {
	States []Past `json:"states"`
	// Unread says that there is one more that cannot be read.
	Unread bool `json:"unread"`
}

// Past is what a change has replaced.
type Past struct {
	At time.Time `json:"at"`
	// Until is how long it is kept.
	Until time.Time `json:"until"`
	State Name      `json:"state"`
	// By is what has replaced it.
	By    Replacer `json:"by"`
	Files []string `json:"files"`
	// Refused is left out when this version can go back to it.
	Refused Refused `json:"refused,omitempty"`
}

// Replacer is what has replaced a state.
type Replacer string

// Values are an update, a restore, a way back and a reset.
func (Replacer) Values() []string { return []string{"update", "restore", "back", "reset"} }

// Folders are those a person can choose from.
type Folders struct {
	// Chosen is the one the backups go to. It is left out when it is none of them, or
	// did not answer.
	Chosen  *FolderName `json:"chosen,omitempty"`
	Folders []Folder    `json:"folders"`
	// Gone says that the chosen one is not there, or does not answer.
	Gone bool `json:"gone"`
}

// Move names the folder for the backups from now on.
type Move struct {
	Folder FolderName `json:"folder"`
}

// Folder is one of them.
type Folder struct {
	// Folder is its name, "." for the place itself.
	Folder FolderName `json:"folder"`
	// SameDisk says that it lies on the disk of the data.
	SameDisk bool `json:"same_disk"`
}
