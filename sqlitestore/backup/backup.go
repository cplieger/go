// Package backup makes the backups of an app's store: every night, by a button and
// by an API key. It keeps the newest ones of each kind, says how it stands, and
// finds a backup for a restore.
//
// It has no clock of its own. The app's scheduler asks [Backups.Next] when the
// nightly one is due and calls [Backups.Run].
package backup

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/internal/silent"
	"github.com/cplieger/go/sqlitestore/settings"
)

// Reason is why a backup was made.
type Reason string

// The reasons. Each kind is counted for itself, so that none pushes out another.
const (
	Nightly Reason = "nightly"
	ByHand  Reason = "by_hand"
	ByKey   Reason = "by_key"
)

// Keep is how many backups of each kind stay. 0 is the default: 7 nightly ones, 7 by
// hand and 3 by an API key. [None] is none, and such a backup is not made.
type Keep struct {
	Nightly, ByHand, ByKey int
}

// None is for a kind of backup that is not made.
const None = -1

func (k Keep) of(why Reason) int {
	n := map[Reason]int{Nightly: k.Nightly, ByHand: k.ByHand, ByKey: k.ByKey}[why]
	return max(0, cmp.Or(n, map[Reason]int{Nightly: 7, ByHand: 7, ByKey: 3}[why]))
}

// any reports that some of these backups are made.
func (k Keep) any() bool { return k.of(Nightly) > 0 || k.of(ByHand) > 0 || k.of(ByKey) > 0 }

// Config is what an app says about its backups.
type Config struct {
	// Store is what the app opens its store with. Its folder is the live one.
	Store sqlitestore.Config
	// Open returns the store as it is open now, for an app can open it anew, or nil
	// while there is none, as before a first start or a restore.
	Open func() *sqlitestore.Set
	// App is how the names of the files begin, "notes".
	App string
	// Program is what a person types before "store" where that is not App: "notesd", or
	// "docker compose run --rm notes". The command names it in each command it tells of.
	Program string
	// Dir is the app's own folder for backups, "backups" beside the live one when it is
	// empty. It is made when it is missing.
	Dir string
	// Keep says how many stay, by the name of the file, where it is not the default. A
	// person can change it with [Backups.SetKeep].
	Keep map[string]Keep
	// KeepAll says that nobody could take back now what they have chosen, such as while the
	// accounts do not open. All backups stay then, and for 24
	// hours after that. [Backups.Nights] asks every minute and [Backups.Next] at each call, and
	// what they hear is written down beside the live files, so that it holds over a restart. An
	// app that stops them while nobody can sign in, or has not begun them, writes nothing down.
	// Nil is never.
	KeepAll func() bool
	// KeyGone says that the file with the key has gone while the app runs, so that the app alone
	// still has the key. [Backups.Ask] is [ErrKeyGone] then, since a start would lose it, and
	// all backups stay as with KeepAll. For the command of package storecmd, which has no key,
	// it says whether the file is missing. Nil is never.
	KeyGone func() bool
	// KeyID names the key that seals the app's secrets, and never is that key. It
	// is nil when the app seals nothing.
	KeyID func() string
	// Settings are those of the app, by the name of the file that has them: its own, and those of
	// its sign-in, which can lie in another file. The commands "restore" and "back" end with
	// them, for a person who brings something back that was switched off since.
	Settings map[string]*settings.Settings
	// Before is called before each run that has a backup to make, while the store is open,
	// for what the app puts into the store for it, such as a file that another program
	// writes. An error makes the run a failed one: such a backup would look like a whole
	// one. It must not call Run, which would wait for it.
	Before func(ctx context.Context) error
	// Changed is called when a run has changed what [Backups.State] says, for a page that
	// is open. It must not wait for anything. That a backup is late comes with time alone.
	Changed func()
	// Logger is what slog.Default() is at that moment when it is nil.
	Logger *slog.Logger
}

func (c *Config) log() *slog.Logger { return cmp.Or(c.Logger, slog.Default()) }

// Backups are the backups of one store.
type Backups struct {
	c    Config
	turn chan struct{} // held by the one run there can be
	born time.Time

	learning sync.Mutex // held while what a look has found is taken over
	noticing sync.Mutex // and while KeepAll is asked and written down

	mu     sync.Mutex
	gone   bool
	dir    string          // where the backups were at the last look
	looks  chan struct{}   // held by the one look into the folder there can be
	reach  *filesafe.Reach // who else can read the folder
	looked bool            // once, for the log to say it
	files  map[string]FileState
	night  map[string]bool      // the files whose last failed try was that of a night
	stay   map[string]bool      // the names of those that are too old and could not be removed
	since  map[string]time.Time // of each condition that holds
	fails  map[string]uint64    // tries of each file that have failed
	event  time.Time            // from when the next deadline counts
	ended  bool                 // a nightly run has ended then
	now    *Running
	plan   func(now time.Time) (last, next time.Time)
	failed time.Time
	held   *held
	red    bool // a try has failed, and the folder has taken nothing since
	keep   map[string]Keep
	on     map[string]time.Time // when the nightly ones of a file were switched on again
	lost   bool                 // nobody has said how to go on after a loss, so no night makes one
	checks map[string]time.Time // when a night has last read each live file
	roomed time.Time            // when a night has last looked for room to give back, or the start of the app
	behind bool                 // the disk does not have what held says

	from bool // the folder is c.Dir, whatever a person has chosen
}

func (b *Backups) changed() {
	if b.c.Changed != nil {
		b.c.Changed()
	}
}

// Errors of the backups.
var (
	// ErrRunning: another run is under way.
	ErrRunning = errors.New("backup: one is running")
	// ErrNotKept: no file of the store keeps backups of this kind.
	ErrNotKept = errors.New("backup: none of this kind is kept")
	// ErrConfig: the program describes its backups in a way that cannot work.
	ErrConfig = errors.New("backup: the configuration is wrong")
	// ErrFolderGone: the folder a person has chosen is not there, such as a share
	// that is not mounted. Nothing is written elsewhere in its place.
	ErrFolderGone = errors.New("backup: the folder for the backups is not there")
	// ErrNotOurs: there is no backup of this app with that name.
	ErrNotOurs = errors.New("backup: there is no such backup")
)

// New lists nothing yet, so a share that hangs keeps the app from starting for a minute at most.
func New(c Config) (*Backups, error) {
	keep, gone := c.KeepAll, c.KeyGone
	c.KeepAll = func() bool { return keep != nil && keep() || gone != nil && gone() }
	c.Dir = cmp.Or(c.Dir, filepath.Join(filepath.Dir(filepath.Clean(c.Store.Dir)), "backups"))
	if c.Open == nil || c.App == "" || strings.Trim(c.App, "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" || !filepath.IsAbs(c.Dir) {
		return nil, fmt.Errorf("%w: it needs the open store, the name of the app, of lower case letters, digits, - and _, and an absolute folder", ErrConfig)
	}
	// The live folder is on a local disk, so a share that does not answer lies in no part of it.
	_, err := silent.Call(context.Background(), silent.Look, func() (none struct{}, _ error) { return none, apart(c.Store.Dir, c.Dir) })
	if err != nil && !errors.Is(err, silent.Err) {
		return nil, fmt.Errorf("%w: %w", ErrConfig, err)
	}
	b := backupsOf(c, time.Now())
	if err := cmp.Or(b.SetKeep(c.Keep), c.settingsFit()); err != nil {
		return nil, err
	}
	b.readHeld()
	return b, nil
}

func (c *Config) settingsFit() error {
	for name, s := range c.Settings {
		has := func(p sqlitestore.Part) bool { return p.Name == s.Part().Name }
		if !slices.ContainsFunc(c.Store.Files, func(f sqlitestore.File) bool { return f.Name == name && slices.ContainsFunc(f.Parts, has) }) {
			return fmt.Errorf("%w: Settings names %q, which is no file with settings", ErrConfig, name)
		}
	}
	return nil
}

func backupsOf(c Config, born time.Time) *Backups {
	return &Backups{c: c, turn: make(chan struct{}, 1), born: born, files: map[string]FileState{}, night: map[string]bool{}, on: map[string]time.Time{}, checks: map[string]time.Time{}, roomed: born, stay: map[string]bool{}, since: map[string]time.Time{}, looks: make(chan struct{}, 1), fails: map[string]uint64{}, event: born}
}

// SetKeep says from now on how many stay, in place of [Config.Keep]. The app calls it at
// its start and when that setting changes. With [None] as Nightly for every file the
// nightly backups are switched off, and none is late. It removes nothing: too old ones go
// with the next backup of their kind.
func (b *Backups) SetKeep(keep map[string]Keep) error {
	for name, k := range keep {
		if !slices.ContainsFunc(b.c.Store.Files, func(f sqlitestore.File) bool { return f.Name == name }) || min(k.Nightly, k.ByHand, k.ByKey) < None {
			return fmt.Errorf("%w: Keep of %q is of no file of the store, or below None", ErrConfig, name)
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	before, had := b.keep, b.nightly()
	b.keep = maps.Clone(keep)
	if !had && before != nil {
		b.counts(time.Now(), false)
	}
	for _, f := range b.c.Store.Files {
		if before != nil && before[f.Name].of(Nightly) == 0 && b.keep[f.Name].of(Nightly) > 0 {
			b.on[f.Name] = time.Now()
		}
	}
	for name, s := range b.files {
		if b.keep[name].of(Nightly) == 0 { // nobody tries again
			s.LastFailed = time.Time{}
			b.files[name] = s
			delete(b.night, name)
		}
	}
	b.wrong(time.Now()) // what ends here begins anew the next time
	return nil
}

// keeps says how many stay of the files that keep some of this kind. A run asks once: with
// none of them from the middle on, it would remove all there are.
func (b *Backups) keeps(why Reason) map[string]int {
	b.mu.Lock()
	defer b.mu.Unlock()
	all := map[string]int{}
	for _, f := range b.c.Store.Files {
		if n := b.most(f.Name, why); n > 0 {
			all[f.Name] = n
		}
	}
	return all
}

// again is when a failed try is made once more. Most failures cost nothing, such as a share
// that is not there.
const again = 15 * time.Minute

// Next returns when the nightly backup is due: at the hour, in the zone of now. One
// that was missed is due at once, and after a failed try the next one is due a quarter of an
// hour later. With the nightly backups switched off a run is still due at the hour, for
// the room of deleted rows. Ask again at least once an hour, since a person can change the
// hour and a clock can be set.
func (b *Backups) Next(ctx context.Context, now time.Time, hour int) time.Time {
	b.learnLost()
	b.notice(ctx)
	b.setPlan(now, hour) // before a slow share is asked
	if err := b.refresh(ctx); err != nil {
		b.c.log().Warn("backup.folder.unreadable", "error", err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	last, next := b.plan(now)
	if !b.missing(last) && !b.roomed.Before(last) {
		return next
	}
	if soon := b.failed.Add(again); soon.After(now) {
		return soon
	}
	return now
}

// setPlan has the nights at this hour, in the zone of now.
func (b *Backups) setPlan(now time.Time, hour int) {
	zone := now.Location()
	plan := func(now time.Time) (last, next time.Time) {
		now = now.In(zone)
		at := func(day int) time.Time {
			return time.Date(now.Year(), now.Month(), now.Day()+day, hour, 0, 0, 0, zone)
		}
		if at(0).After(now) {
			return at(-1), at(0)
		}
		return at(0), at(1)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.plan != nil {
		_, was := b.plan(now)
		if _, is := plan(now); !is.Equal(was) {
			b.counts(now, false)
		}
	}
	b.plan = plan
}

// Nights makes the nightly backups until the context ends, for an app that has no
// schedule of its own. at is the hour and its time zone, nil for that of the container, and
// is asked again at least once an hour. [Backups.Run] logs what fails, [Backups.State] says
// it, and the next try is a quarter of an hour later. After one that somebody made by hand
// it is only tried whether the folder takes a small file.
func (b *Backups) Nights(ctx context.Context, at func() (hour int, zone *time.Location)) {
	for ctx.Err() == nil {
		hour, zone := at()
		wait := time.Until(b.Next(ctx, time.Now().In(cmp.Or(zone, time.Local)), hour)) //nolint:gosmopolitan // that of the container
		if wait <= 0 && ctx.Err() == nil {
			_, _ = b.Run(ctx, Nightly, "") // told already
			wait = time.Minute             // whatever Next says now
		}
		start := time.Now()
		left := func() time.Duration { return min(wait, b.asks()) - time.Since(start) } // one by hand can fail meanwhile
		for left() > 0 {
			t := time.NewTimer(min(left(), time.Minute))
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				return
			}
			b.notice(ctx)
		}
	}
}

// asks is how long [Backups.Next] can wait to be asked again. A person can change the hour, and
// a clock can be set.
func (b *Backups) asks() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.red {
		return again
	}
	return time.Hour
}

// missing says whether a file has no nightly backup since at.
func (b *Backups) missing(at time.Time) bool {
	return slices.ContainsFunc(b.c.Store.Files, func(f sqlitestore.File) bool { return b.lacks(f.Name, at) })
}

func (b *Backups) lacks(file string, at time.Time) bool {
	return b.most(file, Nightly) > 0 && b.files[file].LastNightly.Before(at)
}

// most is how many stay of a file. b.mu is held.
func (b *Backups) most(file string, why Reason) int {
	if why == Nightly && b.lost {
		return 0
	}
	return b.keep[file].of(why)
}

// learnLost asks the store whether a person still has to choose after a loss. Backups of an
// empty store would stand on top of those they have to choose from.
func (b *Backups) learnLost() (lost bool) {
	set := b.c.Open()
	lost = set != nil && set.Lost()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.lost && !lost { // the nights begin now
		b.counts(time.Now(), false)
		for _, f := range b.c.Store.Files {
			b.on[f.Name] = time.Now()
		}
	}
	b.lost = lost
	return lost
}

// record is what stands in a backup.
type record struct {
	App     string           `json:"app"`
	Run     time.Time        `json:"run"`
	RunID   string           `json:"run_id"`
	Since   time.Time        `json:"since"`
	Why     Reason           `json:"why"`
	Who     string           `json:"who"`
	Version string           `json:"version"`
	KeyID   string           `json:"key_id"`
	Digest  string           `json:"digest"`
	Took    time.Duration    `json:"took_ns"`
	Without []string         `json:"without"`
	Rows    map[string]int64 `json:"rows"`
}

// Run makes a backup of every file that keeps some of this kind, and returns what it
// made. who stands beside it in the list. A nightly run waits for another one, and
// leaves out a file that has its backup of this night already. Any other is
// [ErrRunning] beside one. When the context ends, no half file stays, and it returns within
// seconds: what a share that has gone silent still holds is left behind, and the next run
// removes it. An error of one file does not keep the others from being saved. A nightly run
// removes at its end what is beyond the number of the other kinds too, gives the room of deleted
// rows back and checks the live files with
// [sqlitestore.DB.Check], also when it had no backup to make.
func (b *Backups) Run(ctx context.Context, why Reason, who string) (made []Backup, all error) {
	if b.learnLost() && why != Nightly {
		return nil, sqlitestore.ErrLost
	}
	if len(b.keeps(why)) == 0 && why != Nightly {
		return nil, ErrNotKept
	}
	if err := b.take(ctx, why); err != nil {
		return nil, err
	}
	return silent.Let(ctx, func() ([]Backup, error) {
		defer b.changed()
		defer func() { <-b.turn }()
		if why == Nightly {
			defer b.giveRoom(ctx)
			defer b.thinOthers(ctx)
		}
		most := b.keeps(why) // it has waited
		if len(most) == 0 {
			return nil, nil
		}
		made, err := b.all(ctx, most, why, who)
		if why == Nightly {
			b.mu.Lock()
			b.counts(time.Now(), true)
			b.mu.Unlock()
		}
		return made, err
	})
}

func (b *Backups) all(ctx context.Context, most map[string]int, why Reason, who string) (made []Backup, all error) {
	dir, have, files, err := b.toMake(ctx, most, why)
	if err == nil && len(files) == 0 { // what the app does before a run could only fail a night that was good
		return nil, nil
	}
	b.running(&Running{Since: time.Now()})
	defer b.running(nil)
	if err == nil { // a silent share can have held it up for hours
		err = ctx.Err()
	}
	if err == nil && b.c.Before != nil {
		err = b.c.Before(ctx)
	}
	if err != nil {
		b.note(ctx, why, files, Backup{}, err)
		return nil, err
	}
	run, id := time.Now().UTC().Truncate(time.Second), rand.Text()
	for _, file := range files {
		x, err := b.one(ctx, file, dir, have, record{App: b.c.App, Version: b.c.Store.Version, Run: run, RunID: id, Since: run, Why: why, Who: who})
		b.note(ctx, why, []string{file}, x, err)
		if err == nil {
			made = append(made, x)
			// A folder that takes files and gives none up is no reason to make another
			// one every quarter of an hour.
			err = b.thin(dir, x, have, most[file])
		}
		if err != nil {
			all = errors.Join(all, fmt.Errorf("backup: %s: %w", file, err))
		}
	}
	if err := b.refresh(ctx); err != nil && ctx.Err() == nil { // what the run has made is made
		b.c.log().Warn("backup.folder.unreadable", "error", err)
	}
	return made, all
}

// toMake finds the folder, what is in it, and the files that need a backup of this kind, in
// the order of the store.
func (b *Backups) toMake(ctx context.Context, most map[string]int, why Reason) (dir string, have []Backup, files []string, err error) {
	for _, f := range b.c.Store.Files {
		if most[f.Name] > 0 {
			files = append(files, f.Name)
		}
	}
	s, err := b.see(ctx, true, false)
	b.learn(&s, err)
	if dir, have = s.Dir, s.Backups; err != nil {
		return dir, nil, files, err
	}
	if why == Nightly {
		files = slices.DeleteFunc(files, func(file string) bool { return b.done(file, time.Now()) })
	}
	return dir, have, files, nil
}

// worth is how much has to be free in a file, and at least half of it, before its
// saves wait for it to be written anew.
const worth = 64 << 20

// giveRoom gives the room of deleted rows back to the disk and checks each file. It comes
// after the night's backup and is no part of it.
func (b *Backups) giveRoom(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	all := true
	defer func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		switch {
		case ctx.Err() != nil:
		case all:
			b.roomed = time.Now()
		default: // or nobody would try before the next night
			b.failed = time.Now()
		}
	}()
	for _, f := range b.c.Store.Files {
		db, err := b.db(f.Name)
		if err != nil { // its backup has said so
			all = false
			continue
		}
		s, err := db.State(ctx)
		if err == nil && s.FreeBytes >= worth && 2*s.FreeBytes >= s.Bytes {
			start := time.Now()
			if err = db.Rewrite(ctx); err == nil {
				b.c.log().Info("backup.room_given_back", "file", f.Name, "bytes", s.FreeBytes, "seconds", time.Since(start).Seconds())
			}
		}
		if err != nil {
			b.c.log().Warn("backup.room_not_given_back", "file", f.Name, "error", err)
		}
		all = b.check(ctx, db, f.Name) && all
	}
}

// check reads a live file once a night. A backup of a damaged one fails, but that can have
// other causes, and what a backup leaves out it does not check. done is false when nobody
// knows yet how the file is.
func (b *Backups) check(ctx context.Context, db *sqlitestore.DB, file string) (done bool) {
	b.mu.Lock()
	var night time.Time
	if b.plan != nil {
		night, _ = b.plan(time.Now())
	}
	had := !b.checks[file].Before(night) && !night.IsZero() // the run comes again and again when a backup has failed
	b.mu.Unlock()
	if had {
		return true
	}
	if _, err := db.Check(ctx); err != nil && !errors.Is(err, sqlitestore.ErrDamaged) { // the store has logged that one
		if ctx.Err() == nil && !errors.Is(err, sqlitestore.ErrClosed) {
			b.c.log().Warn("backup.live_file_not_checked", "file", file, "error", err)
		}
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.checks[file] = time.Now()
	return true
}

func (b *Backups) take(ctx context.Context, why Reason) error {
	if why == Nightly {
		select {
		case b.turn <- struct{}{}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	select {
	case b.turn <- struct{}{}:
		return nil
	default:
		return ErrRunning
	}
}

// done says whether a file has the backup of this night. When another file has
// failed, the run comes again and again, and must not count each one as a night.
func (b *Backups) done(file string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.plan == nil {
		return false
	}
	last, _ := b.plan(now)
	return !b.lacks(file, last)
}

// one makes a backup of one file.
func (b *Backups) one(ctx context.Context, file, dir string, have []Backup, r record) (Backup, error) {
	start := time.Now()
	db, err := b.db(file)
	if err != nil {
		return Backup{}, err
	}
	b.running(&Running{File: file, Since: start})
	b.optimize(ctx, db, file, r.Why)
	if b.c.KeyID != nil {
		r.KeyID = b.c.KeyID()
	}
	about := func(ctx context.Context, path string, q sqlitestore.Queryer) (string, error) {
		if e := r.look(ctx, path, db, q); e != nil {
			return "", e
		}
		if i := newest(have, file, db.Identity(), r.Why); i >= 0 && have[i].digest == r.Digest && have[i].KeyID == r.KeyID {
			r.Since = have[i].Since
		}
		r.Took = time.Since(start)
		text, e := json.Marshal(r)
		return string(text), e
	}
	// Two apps can have their backups in one folder, and their nights begin in the
	// same second.
	const tries = 10
	for n := 0; ; n++ {
		name := b.name(file, r.Run.Add(time.Duration(n)*time.Second))
		err = db.BackupWith(ctx, filepath.Join(dir, name), about)
		if err == nil {
			return b.finished(ctx, dir, name)
		}
		if !errors.Is(err, sqlitestore.ErrExists) || n == tries {
			return Backup{}, err
		}
	}
}

// finished looks at a backup that was just made. One that cannot be read is none, and
// must not push out a good one. One that a stop kept from being read may be good, so the
// look does not end with the context.
func (b *Backups) finished(ctx context.Context, dir, name string) (Backup, error) {
	p := filepath.Join(dir, name)
	x, err := b.look(context.WithoutCancel(ctx), dir, name)
	if err == nil && x.Fits != "" {
		err = fmt.Errorf("backup: what was made cannot be read (%s)", x.Fits)
	}
	if err == nil { // a share can have gone meanwhile, and what lies below it nobody will find
		if _, err = b.folder(false); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return Backup{}, err // it may be there all the same
		}
	}
	if err == nil { // or it has gone and come back
		_, err = os.Lstat(p)
		err = filesafe.ReduceOSError(err)
	}
	if err != nil {
		if e := os.Remove(p); !errors.Is(e, fs.ErrNotExist) {
			err = errors.Join(err, filesafe.ReduceOSError(e))
		}
		return Backup{}, err
	}
	return x, nil
}

func (b *Backups) db(file string) (*sqlitestore.DB, error) {
	set := b.c.Open()
	if set == nil {
		return nil, sqlitestore.ErrClosed
	}
	return set.DB(file)
}

// newest is the newest good backup of one kind. have begins with the newest.
func newest(have []Backup, file, store string, why Reason) int {
	return slices.IndexFunc(have, func(x Backup) bool {
		return x.File == file && x.Store == store && x.Why == why && x.Fits == "" && !x.ahead()
	})
}

// name has the time in UTC, so none comes twice when the clock is changed.
func (b *Backups) name(file string, at time.Time) string {
	n := b.c.App
	if file != b.c.App {
		n += "-" + file
	}
	return n + "-" + at.UTC().Format(stamp) + ".db"
}

const stamp = "20060102T150405Z"

func digest(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", filesafe.ReduceOSError(err)
	}
	defer f.Close()
	h := sha256.New()
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		_, err := io.CopyN(h, f, 16<<20)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", filesafe.ReduceOSError(err)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// optimize goes before the night's backup, and is no part of it.
func (b *Backups) optimize(ctx context.Context, db *sqlitestore.DB, file string, why Reason) {
	if why != Nightly {
		return
	}
	if err := db.Optimize(ctx); err != nil {
		b.c.log().Warn("backup.optimize_failed", "file", file, "error", err)
	}
}

// look takes down what is in a finished copy.
func (r *record) look(ctx context.Context, path string, db *sqlitestore.DB, q sqlitestore.Queryer) (err error) {
	if r.Digest, err = digest(ctx, path); err == nil {
		r.Without, r.Rows, err = contents(ctx, db, q)
	}
	return err
}

// contents says what is not in a backup and how much of the rest is.
func contents(ctx context.Context, db *sqlitestore.DB, q sqlitestore.Queryer) (without []string, rows map[string]int64, err error) {
	tables, err := sqlitestore.All(ctx, q, func(r *sql.Rows) (s string, err error) { err = r.Scan(&s); return s, err }, `select name from pragma_table_list where schema = 'main' and type in ('table', 'virtual') and name not glob 'sqlite*' order by name`)
	if err != nil {
		return nil, nil, err
	}
	without, rows = []string{}, map[string]int64{}
	for _, t := range tables {
		all, columns := db.LeavesOut(t)
		if all {
			without = append(without, t)
			continue
		}
		for _, c := range columns {
			without = append(without, t+"."+c)
		}
		n, _, err := sqlitestore.One(ctx, q, func(r *sql.Rows) (n int64, err error) { err = r.Scan(&n); return n, err }, `select count(*) from "`+strings.ReplaceAll(t, `"`, `""`)+`"`)
		if err != nil {
			return nil, nil, err
		}
		rows[t] = n
	}
	return without, rows, nil
}

// thin removes what x makes needless: the oldest of its kind beyond what is kept,
// and the night before when nothing has changed since. Only those of the same store
// count: a new one in the place of a lost one must not push out what is left of
// that, nor one machine the backups of another.
func (b *Backups) thin(dir string, x Backup, have []Backup, most int) (err error) {
	kept := 1
	for _, o := range inOrder(have) {
		if slices.Contains([]Fit{StoreDamaged, StoreNoAccess}, o.Fits) || o.File != x.File || o.Store != x.Store || o.Why != x.Why {
			continue
		}
		same := x.Why == Nightly && !o.ahead() && (oneNight(o.Made, x.Made) || o.digest == x.digest && o.KeyID == x.KeyID)
		if !same && kept < most {
			kept++
			continue
		}
		if b.keepsAll() {
			return err
		}
		if e := os.Remove(filepath.Join(dir, o.Name)); e != nil && !errors.Is(e, fs.ErrNotExist) {
			err = errors.Join(err, filesafe.ReduceOSError(e))
			b.c.log().Error("backup.remove_failed", "name", o.Name, "error", filesafe.ReduceOSError(e))
			b.mu.Lock()
			b.stay[o.Name] = true
			b.mu.Unlock()
			continue
		}
		b.c.log().Info("backup.removed", "name", o.Name)
	}
	return err
}

// thinOthers removes what is beyond the number of the kinds that no night makes. Else those that
// the command on the server makes would pile up in an app in which nobody makes one by hand.
func (b *Backups) thinOthers(ctx context.Context) {
	b.mu.Lock()
	gone := b.gone
	b.mu.Unlock()
	if gone {
		return
	}
	s, err := b.see(ctx, false, false)
	if err != nil { // the next look says so
		return
	}
	for _, why := range []Reason{ByHand, ByKey} {
		for file, most := range b.keeps(why) {
			db, err := b.db(file)
			if err != nil {
				continue
			}
			if i := newest(s.Backups, file, db.Identity(), why); i >= 0 {
				_ = b.thin(s.Dir, s.Backups[i], slices.Delete(slices.Clone(s.Backups), i, i+1), most) // it logs what it cannot remove
			}
		}
	}
}

// oneNight says that two nightly backups have the same date in their names. The later one
// takes the place of the other: else whoever may set the hour could move it on and on, and
// push out in a morning what a week has kept. The date is that of UTC, since a time zone is
// a setting too, and in one of them a new day begins every hour.
func oneNight(x, y time.Time) bool {
	return x.UTC().Format(time.DateOnly) == y.UTC().Format(time.DateOnly)
}

// inOrder puts those from the future last: the clock was wrong when they were made,
// or is now, and they must not push out the right ones.
func inOrder(have []Backup) []Backup {
	have = slices.Clone(have)
	slices.SortStableFunc(have, func(x, y Backup) int {
		switch {
		case x.ahead() == y.ahead():
			return 0
		case x.ahead():
			return 1
		}
		return -1
	})
	return have
}

func (x *Backup) ahead() bool { return x.Made.After(time.Now().Add(time.Hour)) }
