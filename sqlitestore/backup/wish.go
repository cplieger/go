package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/sqlitestore"
)

// wishName is the file beside the live ones with what a person wants back, and with how
// it went. In the folder of the backups, which can be a share, somebody else could write
// one, and have the app bring back what no admin has asked for.
const wishName = "restore.json"

// wishCounts is how long. A server that was switched off must not replace its data by
// surprise, days later.
const wishCounts = time.Hour

// Refusal is why nothing was brought back. Nothing has changed then.
type Refusal string

// The refusals.
const (
	RefusedLate       Refusal = "too_late"         // nobody has carried it out within an hour
	RefusedCut        Refusal = "cut_short"        // the program or the machine has ended meanwhile
	RefusedUnknown    Refusal = "unknown"          // there is no such backup or earlier state
	RefusedNewer      Refusal = "newer"            // a newer version of the app made it
	RefusedOlder      Refusal = "older"            // it is from before an update, and only that version goes back to it
	RefusedDamaged    Refusal = "damaged"          // it cannot be read
	RefusedForeign    Refusal = "foreign"          // somebody has changed it, or it is of another app
	RefusedToday      Refusal = "today_unreadable" // a person has to say WithoutToday
	RefusedRoom       Refusal = "no_room"
	RefusedFolderGone Refusal = "folder_gone" // the folder of the backups is not there, or does not answer
	RefusedWithdrawn  Refusal = "withdrawn"   // a person has taken it back, or begun anew
	RefusedOther      Refusal = "failed"      // the log has it
)

func refusal(err error) Refusal {
	if err == nil {
		return ""
	}
	for _, x := range []struct {
		is  error
		why Refusal
	}{
		{sqlitestore.ErrToday, RefusedToday}, // it can hold others, about the file of today
		{ErrNotOurs, RefusedUnknown},
		{sqlitestore.ErrNothingBefore, RefusedUnknown},
		{sqlitestore.ErrNewer, RefusedNewer},
		{sqlitestore.ErrOlder, RefusedOlder},
		{sqlitestore.ErrForeign, RefusedForeign},
		{sqlitestore.ErrOther, RefusedForeign},
		{sqlitestore.ErrDamaged, RefusedDamaged},
		{sqlitestore.ErrNoRoom, RefusedRoom},
		{sqlitestore.ErrFull, RefusedRoom},
		{ErrFolderGone, RefusedFolderGone},
		{sqlitestore.ErrSilent, RefusedFolderGone},
		{context.Canceled, RefusedCut},
		{context.DeadlineExceeded, RefusedCut},
	} {
		if errors.Is(err, x.is) {
			return x.why
		}
	}
	return RefusedOther
}

// Change is what a person wanted back last, and how it went.
type Change struct {
	Choice
	// Asked is when, and Ended is zero until somebody has carried it out.
	Asked, Ended time.Time
	// Refused is empty when it was done, and before.
	Refused Refusal
	// File is the file of the store that the refusal is about, where it is about one.
	File string
}

// ErrAsked says that another wish waits for the next start already.
var ErrAsked = errors.New("backup: something is asked for already, and waits for the next start")

// ErrKeyGone says that the app holds a key whose file is gone. Somebody has to put the file back
// first: with a start now, no sealed secret would ever open again.
var ErrKeyGone = errors.New("backup: the file with the key is gone, and a start now would lose the key")

// wish is the file. Begun is set before the store is touched, and Had is when the newest
// restore before that was. Stopped says that a start was ended in the middle of it, and has
// put everything back.
type wish struct {
	Change
	Begun, Had time.Time
	Stopped    bool
}

// waits says that the next start will carry it out.
func (w *wish) waits() bool { return w.Ended.IsZero() && w.Begun.IsZero() && !w.late() }

// late says that it does not count any more. Of one from the future nobody can tell.
func (w *wish) late() bool {
	age := time.Since(w.Asked)
	return age < 0 || age > wishCounts
}

// Ask writes down what a person wants back, for the next start of the app to carry out
// with [Backups.CarryOut]. The app may run, and nothing has changed yet. What can be
// seen before is refused at once, with the errors of [Backups.Restore], and a second
// wish while one waits with [ErrAsked]. While [Config.KeyGone] says true it is [ErrKeyGone].
func (b *Backups) Ask(ctx context.Context, c Choice) error {
	if c.Back == "" {
		if _, err := b.chosen(ctx, c); err != nil {
			return err
		}
	} else if err := b.earlier(ctx, c.Back); err != nil {
		return err
	}
	return b.alone(ctx, func() error {
		if w, there, err := b.wish(); err == nil && there && w.waits() {
			return ErrAsked
		}
		if b.c.KeyGone != nil && b.c.KeyGone() { // as late as can be, for a look at a share can take a minute
			return ErrKeyGone
		}
		err := b.write(ctx, wish{Choice: c, Asked: time.Now()})
		if errors.Is(err, errUncertain) { // the person hears that it has failed, so no start may find it
			return errors.Join(err, forget(b.wishFile()))
		}
		return err
	})
}

// Withdraw takes back what waits for the next start, if anything does. [Backups.Last] says
// [RefusedWithdrawn] then.
func (b *Backups) Withdraw(ctx context.Context) error {
	if _, there, err := b.wish(); err == nil && !there {
		return nil
	}
	return b.alone(ctx, func() error {
		_, _, err := b.withdraw(ctx)
		return err
	})
}

// withdraw returns what has waited until now.
func (b *Backups) withdraw(ctx context.Context) (w wish, waited bool, err error) {
	w, there, err := b.wish()
	if err != nil { // no start could read it either
		return w, false, forget(b.wishFile())
	}
	if !there || !w.waits() {
		return w, false, nil
	}
	over := w
	over.Ended, over.Refused = time.Now(), RefusedWithdrawn
	if err = b.write(ctx, over); err == nil {
		b.c.log().Info("backup.withdrawn", "names", w.Names, "back", w.Back, "who", w.Who)
	}
	return w, true, err
}

// earlier says whether there is a state of this name that this version can go back to.
func (b *Backups) earlier(ctx context.Context, name string) error {
	all, err := sqlitestore.Earlier(ctx, b.c.Store)
	none := errors.Join(sqlitestore.ErrNothingBefore, err)
	for _, p := range all {
		switch {
		case name == Newest && errors.Is(p.Fits, sqlitestore.ErrNewer):
			none = p.Fits
		case name == Newest || name == p.Name:
			return p.Fits
		}
	}
	return none
}

// CarryOut brings back what a person has asked for, and writes down how it went. An app
// calls it at every start, before it opens its store, and opens it afterwards whatever
// this returns: without a wish nothing happens, and after a refusal nothing has changed.
// Where the disk did not even let everything be put back, opening the store does it, or
// says why it cannot. A wish counts for an hour, and one that was begun is never tried
// again by itself: it can have come to its end, and people have saved something since.
// Only when ctx ends in the middle and everything is back, the next start tries once more.
func (b *Backups) CarryOut(ctx context.Context) error {
	if w, there, err := b.wish(); err != nil || !there || !w.Begun.IsZero() || !w.Ended.IsZero() {
		return err
	}
	return b.alone(ctx, func() error {
		w, _, err := b.wish() // a second start can have done it meanwhile
		if err != nil || !w.Begun.IsZero() || !w.Ended.IsZero() {
			return err
		}
		if w.late() {
			b.end(ctx, &w, time.Now(), RefusedLate, nil)
			return nil
		}
		asked := w
		w.Begun = time.Now()
		w.Had, _ = b.restored(ctx)
		err = b.write(ctx, w)
		if err == nil { // without this a later start could do it again
			err = b.bringBack(ctx, w.Choice)
		}
		stopped := err != nil && ctx.Err() != nil && !asked.Stopped // once, or a start that has too little time tries for an hour
		if stopped || errors.Is(err, sqlitestore.ErrLocked) {       // the app still runs
			asked.Stopped = asked.Stopped || stopped
			return errors.Join(err, b.write(context.WithoutCancel(ctx), asked))
		}
		b.end(ctx, &w, time.Now(), refusal(err), err)
		return err
	})
}

// end writes down how it went, and says it in the log, which has err as well.
func (b *Backups) end(ctx context.Context, w *wish, at time.Time, why Refusal, err error) {
	w.Ended, w.Refused, w.File = at, why, sqlitestore.FileOf(err)
	if why != "" {
		b.c.log().Warn("backup.not_brought_back", "names", w.Names, "back", w.Back, "who", w.Who, "refused", why, "error", err)
	} else {
		b.c.log().Info("backup.brought_back", "names", w.Names, "back", w.Back, "who", w.Who)
	}
	if err = b.write(context.WithoutCancel(ctx), *w); err != nil { // the store itself shows whether it was done
		b.c.log().Warn("backup.outcome_not_kept", "error", err)
	}
}

// Last says what a person wanted back last, by [Backups.Ask] or by [Backups.Restore], and
// how it went. ok is false when nobody ever has. Ask when the store is open: after a power
// cut in the middle it is the store that shows what was done.
func (b *Backups) Last(ctx context.Context) (last Change, ok bool, err error) {
	w, ok, err := b.wish()
	if err != nil || !ok || !w.Ended.IsZero() || w.waits() {
		return w.Change, ok, err
	}
	err = b.alone(ctx, func() error {
		w, ok, err = b.settle(ctx)
		return err
	})
	return w.Change, ok, err
}

// settle ends a wish that is over, and that stays so when the clock goes back or the traces
// are gone. Another one can have been asked for meanwhile, and waits.
func (b *Backups) settle(ctx context.Context) (w wish, ok bool, err error) {
	w, ok, err = b.wish()
	if err != nil || !ok || !w.Ended.IsZero() || w.waits() {
		return w, ok, err
	}
	if w.Begun.IsZero() {
		b.end(ctx, &w, time.Now(), RefusedLate, nil)
		return w, ok, nil
	}
	why := RefusedCut
	done, err := b.wasDone(ctx, &w)
	if done {
		why = ""
	}
	if err == nil {
		b.end(ctx, &w, w.Begun, why, nil)
	}
	return w, ok, err
}

// restored is when a restore, or a way back, has last set something aside.
func (b *Backups) restored(ctx context.Context) (at time.Time, err error) {
	all, err := sqlitestore.Earlier(ctx, b.c.Store)
	for _, p := range all {
		if (p.By == "restore" || p.By == "back") && p.At.After(at) {
			at = p.At
		}
	}
	return at, err
}

// wasDone looks for what a change leaves behind, when the program has ended before it
// could say so: what was replaced, or, where nothing was, where the file came from.
func (b *Backups) wasDone(ctx context.Context, w *wish) (bool, error) {
	at, err := b.restored(ctx)
	if at.After(w.Had) && at.After(w.Begun.Add(-time.Second)) { // a file system's clock can be a little behind
		return true, nil
	}
	for _, f := range b.c.Store.Files {
		_, at, ok, e := b.Source(ctx, f.Name)
		if e == nil && ok && !at.Before(w.Begun.Truncate(time.Millisecond)) {
			return true, nil
		}
		if e != nil && !errors.Is(e, sqlitestore.ErrMissing) && !errors.Is(e, sqlitestore.ErrClosed) { // where no store is, none was made
			err = errors.Join(err, e)
		}
	}
	return false, err
}

// alone runs do while no other start, call or command works on the wish.
func (b *Backups) alone(ctx context.Context, do func() error) error {
	live := b.c.Store.Dir
	err := os.MkdirAll(live, 0o700)
	if err == nil {
		live, err = filepath.EvalSymlinks(live) // a person may have put it on another disk
	}
	if err == nil {
		_, err = filesafe.CheckDataDir(live) // another user would leave a file here that the app cannot open
	}
	if err != nil {
		return filesafe.ReduceOSError(err)
	}
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	l, err := filesafe.AcquireLease(wait, filepath.Join(live, "restore.lock"))
	if errors.Is(err, filesafe.ErrLeaseHeld) {
		return sqlitestore.ErrLocked
	}
	if err != nil {
		return filesafe.ReduceOSError(err)
	}
	defer l.Close()
	return do()
}

func (b *Backups) wishFile() string { return filepath.Join(b.c.Store.Dir, wishName) }

func (b *Backups) wish() (w wish, there bool, err error) {
	text, err := os.ReadFile(b.wishFile())
	if errors.Is(err, fs.ErrNotExist) {
		return w, false, nil
	}
	if err == nil {
		err = json.Unmarshal(text, &w)
	}
	if err != nil {
		return wish{}, false, fmt.Errorf("backup: what was asked for cannot be read: %w", filesafe.ReduceOSError(err))
	}
	return w, true, nil
}

func (b *Backups) write(ctx context.Context, w wish) error {
	text, err := json.Marshal(w)
	if err != nil {
		return err
	}
	return keep(ctx, b.wishFile(), text)
}
