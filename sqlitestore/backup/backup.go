// Package backup makes the backups of an app's store: every night, by a button and
// by an API key. It keeps the newest ones of each kind, says how it stands, and
// finds a backup for a restore.
//
// It has no clock of its own. The app's scheduler asks [Backups.Next] when the
// nightly one is due and calls [Backups.Run].
package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/go/filesafe"
	"github.com/cplieger/go/sqlitestore"
)

// Reason is why a backup was made.
type Reason string

// The reasons. Each kind is counted for itself, so that none pushes out another.
const (
	Nightly Reason = "nightly"
	ByHand  Reason = "by_hand"
	ByKey   Reason = "by_key"
)

// Keep is how many backups of each kind stay. 0 is none: such a backup is not made.
type Keep struct {
	Nightly, ByHand, ByKey int
}

func (k Keep) of(why Reason) int {
	return map[Reason]int{Nightly: k.Nightly, ByHand: k.ByHand, ByKey: k.ByKey}[why]
}

// Config is what an app says about its backups.
type Config struct {
	// Store is the app's store. Its folder is the live one.
	Store sqlitestore.Config
	// App is how the names of the files begin, "notes".
	App string
	// Dir is the app's own folder for backups, beside the live one. It is made
	// when it is missing.
	Dir string
	// Keep says how many stay, by the name of the file. A file that is not named
	// keeps 7 nightly ones, 7 by hand and 3 by an API key.
	Keep map[string]Keep
	// KeyID names the key that seals the app's secrets, and never is that key. It
	// is nil when the app seals nothing.
	KeyID  func() string
	Logger *slog.Logger
}

// Backups are the backups of one store.
type Backups struct {
	c   Config
	run sync.Mutex // one run at a time

	mu     sync.Mutex
	files  map[string]FileState
	now    *Running
	due    time.Time // when the nightly one was planned
	failed time.Time
}

// Errors of the backups.
var (
	// ErrRunning: another run is under way.
	ErrRunning = errors.New("backup: one is running")
	// ErrFolderGone: the folder a person has chosen is not there, such as a share
	// that is not mounted. Nothing is written elsewhere in its place.
	ErrFolderGone = errors.New("backup: the folder for the backups is not there")
	// ErrNotOurs: there is no backup of this app with that name.
	ErrNotOurs = errors.New("backup: there is no such backup")

	errSame = errors.New("backup: the newest one is still right")
)

// New looks at the backups that are there.
func New(ctx context.Context, c Config) (*Backups, error) {
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
	if c.App == "" || strings.Trim(c.App, "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" || !filepath.IsAbs(c.Dir) {
		return nil, errors.New("backup: it needs the name of the app, of lower case letters, digits, - and _, and an absolute folder")
	}
	for name := range c.Keep {
		if !slices.ContainsFunc(c.Store.Files, func(f sqlitestore.File) bool { return f.Name == name }) {
			return nil, fmt.Errorf("backup: Keep names %q, which is no file of the store", name)
		}
	}
	b := &Backups{c: c, files: map[string]FileState{}}
	f, err := b.List(ctx)
	if err != nil && !errors.Is(err, ErrFolderGone) {
		return nil, err
	}
	for _, x := range f.Backups {
		if x.Seen.After(b.files[x.File].LastGood) && x.Fits != StoreDamaged {
			b.files[x.File] = FileState{LastGood: x.Seen, Took: x.Took}
		}
	}
	return b, nil
}

func (b *Backups) keep(file string) Keep {
	if k, is := b.c.Keep[file]; is {
		return k
	}
	return Keep{Nightly: 7, ByHand: 7, ByKey: 3}
}

// Next returns when the nightly backup is due: at the hour, in the zone of now. One
// that was missed is due at once, and after a failed try the next one is due an
// hour later.
func (b *Backups) Next(now time.Time, hour int) time.Time {
	at := func(day int) time.Time {
		return time.Date(now.Year(), now.Month(), now.Day()+day, hour, 0, 0, 0, now.Location())
	}
	last, next := at(0), at(1)
	if last.After(now) {
		last, next = at(-1), last
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.due = next
	if !b.missing(last) {
		return next
	}
	b.due = last // what is late counts from when it was planned
	if again := b.failed.Add(time.Hour); again.After(now) {
		return again
	}
	return now
}

// missing says whether a file has no good backup since at.
func (b *Backups) missing(at time.Time) bool {
	return slices.ContainsFunc(b.c.Store.Files, func(f sqlitestore.File) bool {
		return b.keep(f.Name).Nightly > 0 && b.files[f.Name].LastGood.Before(at)
	})
}

// record is what stands in a backup.
type record struct {
	Run     time.Time        `json:"run"`
	Why     Reason           `json:"why"`
	Who     string           `json:"who"`
	KeyID   string           `json:"key_id"`
	Digest  string           `json:"digest"`
	Took    time.Duration    `json:"took_ns"`
	Without []string         `json:"without"`
	Rows    map[string]int64 `json:"rows"`
}

// Run makes a backup of every file that keeps some of this kind. who stands beside
// it in the list. It returns what it made: a nightly one of a file in which nothing
// has changed is not made anew, and the newest one counts as made tonight. When the
// context ends, no half file stays. An error of one file does not keep the others
// from being saved.
func (b *Backups) Run(ctx context.Context, set *sqlitestore.Set, why Reason, who string) (made []Backup, all error) {
	if !b.run.TryLock() {
		return nil, ErrRunning
	}
	defer b.run.Unlock()
	start := time.Now()
	dir, err := b.folder(true)
	var have []Backup
	if err == nil {
		have, err = b.list(ctx, dir)
	}
	if err != nil {
		b.note("", start, err)
		return nil, err
	}
	run := b.free(dir, start.UTC().Truncate(time.Second))
	for _, f := range b.c.Store.Files {
		n := b.keep(f.Name).of(why)
		if n == 0 {
			continue
		}
		x, err := b.one(ctx, set, f.Name, dir, have, record{Run: run, Why: why, Who: who})
		if errors.Is(err, errSame) {
			err = nil
		} else if err == nil {
			made = append(made, x)
			err = b.thin(dir, append([]Backup{x}, have...), f.Name, why, n)
		}
		b.note(f.Name, start, err)
		if err != nil {
			all = errors.Join(all, fmt.Errorf("backup: %s: %w", f.Name, err))
		}
	}
	return made, all
}

// one makes a backup of one file. Its error is errSame when the newest one is still
// right.
func (b *Backups) one(ctx context.Context, set *sqlitestore.Set, file, dir string, have []Backup, r record) (Backup, error) {
	start := time.Now()
	db, err := set.DB(file)
	if err != nil {
		return Backup{}, err
	}
	b.running(&Running{File: file, Since: start})
	defer b.running(nil)
	if b.c.KeyID != nil {
		r.KeyID = b.c.KeyID()
	}
	newest := slices.IndexFunc(have, func(x Backup) bool { return x.File == file && x.Fits == "" })
	name := b.name(file, r.Run)
	err = db.BackupWith(ctx, filepath.Join(dir, name), func(ctx context.Context, path string, q sqlitestore.Queryer) (_ string, err error) {
		if r.Digest, err = digest(path); err != nil {
			return "", err
		}
		if r.Why == Nightly && newest >= 0 && have[newest].digest == r.Digest && have[newest].KeyID == r.KeyID {
			return "", errSame
		}
		if r.Without, r.Rows, err = contents(ctx, db, q); err != nil {
			return "", err
		}
		r.Took = time.Since(start)
		text, err := json.Marshal(r)
		return string(text), err
	})
	if errors.Is(err, errSame) {
		// Its time on the disk says when it was last looked at.
		if e := os.Chtimes(filepath.Join(dir, have[newest].Name), time.Time{}, r.Run); e != nil {
			return Backup{}, filesafe.ReduceOSError(e)
		}
		return Backup{}, errSame
	}
	if err != nil {
		return Backup{}, err
	}
	return b.look(ctx, dir, name)
}

// free is the first time from at on that no backup carries in its name.
func (b *Backups) free(dir string, at time.Time) time.Time {
	for slices.ContainsFunc(b.c.Store.Files, func(f sqlitestore.File) bool {
		_, err := os.Lstat(filepath.Join(dir, b.name(f.Name, at)))
		return err == nil
	}) {
		at = at.Add(time.Second)
	}
	return at
}

// name has the time in UTC, so none comes twice when the clock is changed.
func (b *Backups) name(file string, at time.Time) string {
	n := b.c.App
	if file != b.c.App {
		n += "-" + file
	}
	return n + "-" + at.UTC().Format("20060102T150405Z") + ".db"
}

func digest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", filesafe.ReduceOSError(err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", filesafe.ReduceOSError(err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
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

// thin removes the oldest of one kind of one file beyond n. It runs only when a new
// good one is there, with which all begins: the newest is first.
func (b *Backups) thin(dir string, all []Backup, file string, why Reason, n int) (err error) {
	for _, x := range all {
		if x.File != file || x.Why != why {
			continue
		}
		n--
		if n >= 0 {
			continue
		}
		if e := os.Remove(filepath.Join(dir, x.Name)); e != nil && !errors.Is(e, fs.ErrNotExist) {
			err = errors.Join(err, filesafe.ReduceOSError(e))
			continue
		}
		b.c.Logger.Info("backup.removed", "name", x.Name)
	}
	return err
}
