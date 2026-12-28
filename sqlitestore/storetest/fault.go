package storetest

import (
	"errors"
	"testing"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/internal/testhook"
)

// RefuseSaves lets every save of db fail with err at its end: the function has
// run, and nothing is stored. It holds until undo is called or the test ends.
// For a statement inside a save that finds the disk full, set a small
// [sqlitestore.DB.Limit] instead.
func RefuseSaves(t testing.TB, db *sqlitestore.DB, err error) (undo func()) {
	return set(t, db, testhook.Hooks{Before: func() error { return err }})
}

// FailReads lets every read of db fail with err before its function runs, until
// undo is called or the test ends.
func FailReads(t testing.TB, db *sqlitestore.DB, err error) (undo func()) {
	return set(t, db, testhook.Hooks{Read: func() error { return err }})
}

// The two ways a save ends that nobody knows of.
const (
	Lost   = false
	Stored = true
)

var errPlanted = errors.New("storetest: the disk did not answer")

// LoseTrack lets the next save of db end so that nobody knows whether it is
// stored: Save returns [sqlitestore.ErrUnknown] and db stops, as after a failed
// sync. stored says what is in the file when it is opened again, [Stored] or
// [Lost]: an app has to do right in both cases.
func LoseTrack(t testing.TB, db *sqlitestore.DB, stored bool) {
	set(t, db, testhook.Hooks{Commit: func(commit func() error) error {
		if !stored {
			return errPlanted
		}
		return errors.Join(commit(), errPlanted)
	}})
}

// AtCommit calls before right before the next commits of db and after right
// after them, each where not nil. A program that is killed in before has not
// saved; one killed in after has. A test starts itself again as that program,
// lets it write a line and wait there, and kills it.
func AtCommit(t testing.TB, db *sqlitestore.DB, before, after func()) (undo func()) {
	var h testhook.Hooks
	if before != nil {
		h.Before = func() error { before(); return nil }
	}
	if after != nil {
		h.Commit = func(commit func() error) error {
			err := commit()
			if err == nil {
				after()
			}
			return err
		}
	}
	return set(t, db, h)
}

func set(t testing.TB, db *sqlitestore.DB, h testhook.Hooks) (undo func()) {
	undo = testhook.Set(db, h)
	t.Cleanup(undo)
	return undo
}
