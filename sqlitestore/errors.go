package sqlitestore

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cplieger/go/sqlitestore/internal/silent"
	"golang.org/x/sys/unix"
	"modernc.org/sqlite"
	lib "modernc.org/sqlite/lib"
)

// Errors of opening a store. No text of this package holds a stored value or a path, but
// that of [ErrNotMounted], for a person has to know which folder to mount.
var (
	// ErrConfig: the program names its files, parts or secrets in a way that cannot
	// work. No person can help there.
	ErrConfig = errors.New("sqlitestore: the configuration is wrong")
	// ErrLocked: another program has the store open.
	ErrLocked = errors.New("sqlitestore: another program has this store open")
	// ErrNotMounted: a new store would lie in the container itself, and be gone with that at
	// the next update. No store was made.
	ErrNotMounted = errors.New("sqlitestore: the data folder is not mounted")
	// ErrSilent: the folder of a backup no longer answers, as a network share that is gone.
	// Nothing has changed.
	ErrSilent = silent.Err
	// ErrNetworkFolder: the folder lies on NFS or SMB, where SQLite's log does
	// not work.
	ErrNetworkFolder = errors.New("sqlitestore: the folder is on a network share, move it to a local disk")
	// ErrLost: there is no store, and a backup or a key beside it says that there was one.
	ErrLost = errors.New("sqlitestore: the data is gone, and a backup or a key of it is still there")
	// ErrExists: Create found files of a store.
	ErrExists = errors.New("sqlitestore: there is a store already")
	// ErrMissing: a file that has to be there is not. It is never a first start.
	ErrMissing = errors.New("sqlitestore: the file is missing")
	// ErrLogAlone comes with [ErrMissing]: the log of the file is still there. When
	// the file comes back beside it, nothing is lost.
	ErrLogAlone = errors.New("sqlitestore: its log is still there and can hold the newest saves")
	// ErrCopied: the file was copied or moved while an app had it open. [Confirm]
	// takes it when a person says that it was moved.
	ErrCopied = errors.New("sqlitestore: this is a copy of a running app's file, use a backup the app made")
	// ErrLogMissing: the app was cut off and nothing is in the log beside the
	// file, or a copy of a running app's file was put here. The newest saves are
	// lost, unless another program has carried the log into the file: [Confirm]
	// takes it without its log when a person says so.
	ErrLogMissing = errors.New("sqlitestore: the log beside the file is missing or empty, so its newest saves are lost, or it is a copy of a running app's file")
	// ErrDamaged: the file is no SQLite file, or SQLite cannot read it.
	ErrDamaged = errors.New("sqlitestore: the file is damaged")
	// ErrNewer: a newer version of the app has changed the file.
	ErrNewer = errors.New("sqlitestore: a newer version of the app wrote this file")
	// ErrOlder: this is the state before an update, and the version of the app that
	// wrote it goes back to it.
	ErrOlder = errors.New("sqlitestore: an older version of the app wrote the earlier state, and only that one can go back to it")
	// ErrEdited: a step the file has gone through reads differently now.
	ErrEdited = errors.New("sqlitestore: a step this file has gone through was changed afterwards")
	// ErrRule: stored data breaks a rule of a new step. Nothing was changed.
	ErrRule = errors.New("sqlitestore: stored data breaks a rule of this version")
	// ErrNoRoom: a disk has no room for the copies an update or a backup needs.
	// Its text says how much is missing.
	ErrNoRoom = errors.New("sqlitestore: not enough room on the disk")
	// ErrNothingBefore: there is no earlier state to go back to.
	ErrNothingBefore = errors.New("sqlitestore: there is no earlier state")
)

// Errors of a save or a read.
var (
	// ErrClosed: the store is closed.
	ErrClosed = errors.New("sqlitestore: the store is closed")
	// ErrBusy: something else holds the file or a read is still open.
	ErrBusy = errors.New("sqlitestore: the store is busy")
	// ErrFull: the disk or the file's limit is full. Nothing was saved.
	ErrFull = errors.New("sqlitestore: no room to save")
	// ErrDisk: the disk or the system refuses a save, as a disk that has turned read-only or is
	// failing. Nothing was saved. No read ends with it.
	ErrDisk = errors.New("sqlitestore: the disk does not take it")
	// ErrGone: the file or its log was deleted or replaced while it was open, or the disk
	// below it has gone, so what is saved now would be lost. Nothing was saved, or it has gone with
	// the file at this moment. Reads go on over what is open, and saves as soon as the same
	// file is back in its place.
	ErrGone = errors.New("sqlitestore: the file is no longer in its place, so nothing can be saved")
	// ErrNested: a save inside a save, or a read or a rewrite inside a save or a read of the
	// same file. They would wait for each other.
	ErrNested = errors.New("sqlitestore: a save or a read inside another, use its transaction")
	// ErrUnknown: nobody knows whether the save is on the disk. The store takes
	// no more work until it is opened again.
	ErrUnknown = errors.New("sqlitestore: nobody knows whether this was saved")
)

// Conflict reports that err comes from a unique, foreign key, check or not null
// rule, and names the columns or the rule when SQLite does.
func Conflict(err error) (name string, ok bool) {
	e, is := errors.AsType[*sqlite.Error](err)
	if !is || e.Code()&0xff != lib.SQLITE_CONSTRAINT {
		return "", false
	}
	_, name, _ = strings.Cut(e.Error(), "constraint failed: ")
	if _, n, found := strings.Cut(name, "constraint failed: "); found {
		name = n
	} else if strings.Contains(name, "constraint failed") {
		return "", true
	}
	name, _, _ = strings.Cut(name, " (")
	return name, true
}

// code is SQLite's primary code of an error, 0 when it has none.
func code(err error) int {
	if e, ok := errors.AsType[*sqlite.Error](err); ok {
		return e.Code() & 0xff
	}
	return 0
}

// known puts this package's error in front of SQLite's, where there is one.
func known(err error) error {
	switch code(err) {
	case lib.SQLITE_FULL:
		return fmt.Errorf("%w: %w", ErrFull, err)
	case lib.SQLITE_BUSY, lib.SQLITE_LOCKED:
		return fmt.Errorf("%w: %w", ErrBusy, err)
	case lib.SQLITE_AUTH:
		return fmt.Errorf("sqlitestore: BEGIN, COMMIT, ATTACH, PRAGMA and the like, and the store's own tables, are not for a save or a read: %w", err)
	case lib.SQLITE_CORRUPT, lib.SQLITE_NOTADB:
		return fmt.Errorf("%w: %w", ErrDamaged, err)
	}
	if cannotRead(err) {
		return fmt.Errorf("%w: the disk cannot give back a part of it: %w", ErrDamaged, err)
	}
	return err
}

// unsaved is known for an error of a save. A read never ends with [ErrDisk]: its page would
// speak of what cannot be written.
func unsaved(err error) error {
	err = known(err)
	if !errors.Is(err, ErrDamaged) && slices.Contains([]int{lib.SQLITE_IOERR, lib.SQLITE_CANTOPEN, lib.SQLITE_READONLY}, code(err)) {
		return fmt.Errorf("%w: %w", ErrDisk, err)
	}
	return err
}

// refused says that a save has failed because of SQLite or the disk.
func refused(err error) bool {
	for _, is := range []error{ErrFull, ErrBusy, ErrDisk, ErrDamaged, ErrUnknown, ErrGone} {
		if errors.Is(err, is) {
			return true
		}
	}
	return slices.Contains([]int{lib.SQLITE_IOERR, lib.SQLITE_CANTOPEN, lib.SQLITE_READONLY, lib.SQLITE_NOMEM, lib.SQLITE_PROTOCOL}, code(err))
}

// cannotRead says that the disk did not give back a part of a file.
func cannotRead(err error) bool {
	e, is := errors.AsType[*sqlite.Error](err)
	return is && slices.Contains([]int{lib.SQLITE_IOERR_READ, lib.SQLITE_IOERR_SHORT_READ, lib.SQLITE_IOERR_CORRUPTFS, lib.SQLITE_IOERR_DATA}, e.Code())
}

// asDamage makes damage of a read that failed because of the disk.
func asDamage(err error) error {
	if errors.Is(err, unix.EIO) {
		return fmt.Errorf("%w: the disk cannot give back a part of it: %w", ErrDamaged, err)
	}
	return err
}
