package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/internal/silent"
	"github.com/cplieger/go/sqlitestore/internal/tryfile"
)

// elsewhere is the file in the app's own folder that names the one a person has
// chosen. It outlives the store.
const elsewhere = "elsewhere"

// marker is a small file in the folder a person has chosen. A share that is not
// mounted leaves an empty folder in its place, which takes every file and hides them
// all when the share is back. Each choice adds a line with a random word, which
// "elsewhere" has too: a folder chosen while the share was away has another one, and
// two machines can share a folder.
func (b *Backups) marker() string { return ".backups-of-" + b.c.App }

func (b *Backups) mark(dir string) (word string, err error) {
	word = rand.Text()
	f, err := os.OpenFile(filepath.Join(dir, b.marker()), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec,nolintlint // the folder a person has chosen
	if err != nil {
		return "", filesafe.ReduceOSError(err)
	}
	_, err = f.WriteString("The backups of " + b.c.App + " go here. Without this file it takes the folder for one that is not mounted. " + word + "\n")
	return word, filesafe.ReduceOSError(errors.Join(err, f.Sync(), f.Close()))
}

func (b *Backups) marked(dir, word string) error {
	text, err := os.ReadFile(filepath.Join(dir, b.marker())) //nolint:gosec,nolintlint // the folder a person has chosen
	if err == nil && word != "" && bytes.Contains(text, []byte(" "+word+"\n")) {
		return nil
	}
	return errors.Join(ErrFolderGone, filesafe.ReduceOSError(err))
}

// From is the backups in another folder, to list them and to take one back: what a
// person has brought from elsewhere, or what was made before they chose the folder
// that is gone now. The folder comes from a person on the server, never from a
// request.
func (b *Backups) From(dir string) *Backups {
	o := backupsOf(b.c, b.born)
	o.c.Dir, o.from = dir, true
	b.mu.Lock()
	defer b.mu.Unlock()
	o.keep = b.keep
	return o
}

// folder is where the backups go.
func (b *Backups) folder(create bool) (string, error) {
	if b.from {
		if st, err := os.Stat(b.c.Dir); err != nil || !st.IsDir() {
			return b.c.Dir, errors.Join(ErrFolderGone, filesafe.ReduceOSError(err))
		}
		return b.c.Dir, nil
	}
	text, err := os.ReadFile(filepath.Join(b.c.Dir, elsewhere))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", filesafe.ReduceOSError(err)
	}
	if dir, word, _ := strings.Cut(strings.TrimSpace(string(text)), "\n"); dir != "" {
		return dir, b.marked(dir, word)
	}
	if create {
		return b.c.Dir, b.makeDir()
	}
	return b.c.Dir, b.away()
}

// makeDir makes the app's own folder. Where that is away, a new one in its place would keep a
// person from moving it back.
func (b *Backups) makeDir() error {
	if err := b.away(); err != nil {
		return err
	}
	return filesafe.ReduceOSError(os.MkdirAll(b.c.Dir, 0o700))
}

// away is [ErrFolderGone] when the app's own folder is not there because the data folder has gone
// from under the open store. Else a folder that is not there has no backups yet.
func (b *Backups) away() error {
	if b.c.Open() == nil {
		return nil
	}
	for _, dir := range []string{b.c.Dir, b.c.Store.Dir} {
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			return nil
		}
	}
	return ErrFolderGone
}

// apart refuses a folder for backups that lies in the live one, which a backup tool
// leaves out.
func apart(live, dir string) error {
	rel, err := filepath.Rel(resolved(live), resolved(dir))
	if err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
		return errors.New("backup: the folder of the backups cannot lie in the live one")
	}
	return err
}

// resolved is a path without its links, as far as it is there.
func resolved(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	if up := filepath.Dir(p); up != p {
		return filepath.Join(resolved(up), filepath.Base(p))
	}
	return p
}

// MoveTo sends the backups from now on to a folder a person has chosen, which has
// to be there, or with an empty one back to the app's own. The old ones stay where
// they are. The app calls it when a person changes the folder, and at no other time: it
// is remembered beside the app's own backups, so that it outlives the store.
func (b *Backups) MoveTo(ctx context.Context, dir string) error {
	if err := b.makeDir(); err != nil {
		return err
	}
	p := filepath.Join(b.c.Dir, elsewhere)
	if dir == "" || filepath.Clean(dir) == filepath.Clean(b.c.Dir) {
		if err := forget(p); err != nil {
			return err
		}
		return b.moved(ctx)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() || !filepath.IsAbs(dir) { //nolint:gosec,nolintlint // a person who may set it has chosen this folder
		return errors.Join(ErrFolderGone, filesafe.ReduceOSError(err))
	}
	if err := apart(b.c.Store.Dir, dir); err != nil {
		return err
	}
	word, err := b.mark(dir)
	if err != nil {
		return err
	}
	if err := keep(ctx, p, []byte(dir+"\n"+word+"\n")); err != nil {
		return err
	}
	return b.moved(ctx)
}

// moved looks into the new folder. A look into the old one can still wait there.
func (b *Backups) moved(ctx context.Context) error {
	b.mu.Lock()
	b.looks = make(chan struct{}, 1)
	b.mu.Unlock()
	return b.refresh(ctx)
}

// errUncertain says that a file is there and that a power cut can still take it back.
var errUncertain = errors.New("backup: the disk has not said that it keeps this")

// keep writes a small file so that no power cut takes it back.
func keep(ctx context.Context, p string, text []byte) error {
	w, err := filesafe.WriteFile(ctx, p, text)
	if err != nil || w.Durable {
		return filesafe.ReduceOSError(err)
	}
	if can, err := syncDir(filepath.Dir(p)); can { // also when it works now: that makes nothing good that has failed
		return errors.Join(errUncertain, err)
	}
	return nil
}

// forget removes one.
func forget(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return filesafe.ReduceOSError(err)
	}
	_, err := syncDir(filepath.Dir(p))
	return err
}

// syncDir says as well whether the file system can sync a folder: some shares cannot.
func syncDir(dir string) (can bool, err error) {
	f, err := os.Open(dir) //nolint:gosec,nolintlint // a folder of the app
	if err == nil {
		err = errors.Join(f.Sync(), f.Close())
	}
	can = !errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.ENOTSUP)
	if !can {
		return false, nil
	}
	return true, filesafe.ReduceOSError(err)
}

// Folder is the list of the backups.
type Folder struct {
	Dir     string
	Backups []Backup // the newest first
	// SameDisk is true when the live files are on the same file system, so one broken
	// disk takes both. Two file systems can still lie on one disk.
	SameDisk bool
}

// Backup is one backup.
type Backup struct {
	Name string
	File string // of the store
	// Store is the identity of the store. One that was made anew has another, and
	// neither counts nor removes the backups of the old one.
	Store string
	// Run is a random word, equal for all files of one run, which belong together. Another
	// server can have its run in the same folder in the same second. It is empty in a
	// backup by an older version.
	Run string
	// Made is when it was made, equal for all files of one run. Nothing in it has
	// changed since Since: the nights between made the same one.
	Made, Since time.Time
	Took        time.Duration
	Bytes       int64
	Why         Reason
	Who         string
	Version     string // of the app that made it
	KeyID       string
	// OtherKey says that the app seals with another key now. The backup can be
	// taken back, and every sealed secret has to be given again. One without a KeyID, as
	// the command on the server makes them, does not say it.
	OtherKey bool
	// OthersCanChange and OthersCanRead say that the rights of the file, its folder or one
	// above it let somebody else than the app do so. It is for the person to know. Nothing
	// is refused because of it: how somebody keeps their backups is theirs to decide.
	OthersCanChange, OthersCanRead bool
	// Without is what it does not hold, "sessions" or "connections.token".
	Without []string
	// Rows is how many rows each table has.
	Rows map[string]int64
	// Fits is empty when this version can take it back, or says why not.
	Fits Fit

	digest string
}

// Fit says why a backup cannot be taken back.
type Fit string

// The reasons. Damage further in shows only when a backup is taken back, and then
// nothing is changed.
const (
	StoreNewer    Fit = "store_newer"
	StoreDamaged  Fit = "store_damaged"
	StoreOtherApp Fit = "store_other_app"
	// StoreNoAccess: the app may not read it, as after a copy made by root.
	StoreNoAccess Fit = "store_no_access"
)

// ErrNoAccess says that a backup is there and that the app may not read it.
var ErrNoAccess = fmt.Errorf("backup: another user has to let the app read this backup: %w", fs.ErrPermission)

func fit(err error) Fit {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, sqlitestore.ErrNewer):
		return StoreNewer
	case errors.Is(err, sqlitestore.ErrOther), errors.Is(err, sqlitestore.ErrEdited):
		return StoreOtherApp
	}
	return StoreDamaged
}

// List reads the folder. Files that are not of this app are passed over. One that
// has the name of a backup and cannot be read is in the list as damaged, and is
// never removed by a run. A share that does not answer within a minute is
// [ErrFolderGone], and [sqlitestore.ErrSilent] too.
func (b *Backups) List(ctx context.Context) (Folder, error) {
	s, err := b.see(ctx, false, false)
	return s.Folder, err
}

// seen is what one look has found.
type seen struct {
	Folder
	reach   *filesafe.Reach
	removed []string      // of those that no run could remove
	takes   time.Time     // of the failed try after which it has taken a small file
	by      chan struct{} // the looks it belongs to
}

// see looks into the folder, one look at a time and none for longer than a while: a share that
// has gone silent holds up the first one until it answers, and would hold up each further one.
// It changes nothing here, since it can end long after everybody has given it up. After a failed
// try it can also have the folder take a small file.
func (b *Backups) see(ctx context.Context, create, try bool) (seen, error) {
	b.mu.Lock()
	none, stay := seen{Dir: b.dir, by: b.looks}, slices.Collect(maps.Keys(b.stay))
	try = try && b.red && len(b.night) == 0 // a night that has failed is made once more anyway
	failed := b.failed
	b.mu.Unlock()
	silence := fmt.Errorf("%w: %w", ErrFolderGone, sqlitestore.ErrSilent)
	start := time.Now()
	t := time.NewTimer(silent.Look)
	defer t.Stop()
	select {
	case none.by <- struct{}{}:
	case <-t.C:
		return none, silence
	case <-ctx.Done():
		return none, ctx.Err()
	}
	s, err := silent.Call(ctx, silent.Look-time.Since(start), func() (seen, error) {
		defer func() { <-none.by }()
		s, err := b.ask(ctx, create, stay)
		if try && err == nil && tryfile.Write(filepath.Join(s.Dir, b.c.App+".try")) == nil {
			s.takes = failed
		}
		return s, err
	})
	if errors.Is(err, sqlitestore.ErrSilent) {
		return none, silence
	}
	s.by = none.by
	return s, err
}

// ask asks the folder for all that a look has to tell.
func (b *Backups) ask(ctx context.Context, create bool, stay []string) (s seen, err error) {
	if s.Dir, err = b.folder(create); err != nil {
		return s, err
	}
	if s.Backups, err = b.list(ctx, s.Dir); err != nil {
		return s, err
	}
	s.SameDisk = device(s.Dir) == device(b.c.Store.Dir)
	for _, name := range stay {
		if _, e := os.Lstat(filepath.Join(s.Dir, name)); errors.Is(e, fs.ErrNotExist) {
			s.removed = append(s.removed, name)
		}
	}
	var e error
	if s.reach, e = filesafe.CheckDataDir(s.Dir); e != nil && !errors.Is(e, fs.ErrNotExist) {
		s.reach = &filesafe.Reach{Kind: filesafe.ReachUnproven}
	}
	return s, nil
}

// device is the number of the file system a folder is on, or will be.
func device(p string) uint64 {
	st, err := os.Stat(p)
	if up := filepath.Dir(p); err != nil && up != p {
		return device(up)
	}
	if err != nil {
		return 0
	}
	sys, _ := st.Sys().(*syscall.Stat_t)
	return sys.Dev
}

func (b *Backups) list(ctx context.Context, dir string) ([]Backup, error) {
	es, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, filesafe.ReduceOSError(err)
	}
	var all []Backup
	for _, e := range es {
		if filepath.Ext(e.Name()) != ".db" { // a person may have given one another name
			continue
		}
		x, err := b.look(ctx, dir, e.Name())
		if errors.Is(err, ErrNotOurs) {
			continue
		}
		if err != nil {
			return nil, err
		}
		all = append(all, x)
	}
	slices.SortFunc(all, func(x, y Backup) int {
		if c := y.Made.Compare(x.Made); c != 0 {
			return c
		}
		return strings.Compare(x.Name, y.Name)
	})
	return all, nil
}

// look reads one backup. A file that says nothing of itself is not ours.
func (b *Backups) look(ctx context.Context, dir, name string) (Backup, error) {
	p := filepath.Join(dir, name)
	at, is := b.named(name)
	st, err := os.Lstat(p)
	if err != nil && is && !errors.Is(err, fs.ErrNotExist) { // nobody can say what it is
		return Backup{Name: name, Made: at, Since: at, Fits: unread(p)}, nil
	}
	if err != nil || !st.Mode().IsRegular() {
		return Backup{}, errors.Join(ErrNotOurs, filesafe.ReduceOSError(err))
	}
	a, err := sqlitestore.Look(ctx, b.c.Store, p)
	if e := ctx.Err(); e != nil {
		return Backup{}, e
	}
	if err != nil && is {
		if why := unread(p); why != "" {
			return Backup{Name: name, Made: at, Since: at, Bytes: st.Size(), Fits: why}, nil
		}
	}
	var r record
	if err == nil {
		err = json.Unmarshal([]byte(a.Text), &r)
	}
	if err != nil || r.App != b.c.App {
		return Backup{}, errors.Join(ErrNotOurs, err)
	}
	x := b.described(&r)
	x.Name, x.File, x.Store, x.Bytes = name, a.File, a.Store, st.Size()
	x.OthersCanChange, x.OthersCanRead, x.Fits = othersCanChange(dir, name), othersCanRead(dir, name), fit(a.Fits)
	return x, nil
}

// described is what a backup says of itself.
func (b *Backups) described(r *record) Backup {
	return Backup{
		Run: r.RunID, Made: r.Run, Since: r.Since, Took: r.Took, Why: r.Why, Who: r.Who, Version: r.Version, KeyID: r.KeyID,
		OtherKey: b.c.KeyID != nil && r.KeyID != "" && r.KeyID != b.c.KeyID(), Without: r.Without, Rows: r.Rows, digest: r.Digest,
	}
}

// Source returns the backup that a file of the store was restored from, and when that
// was, also by the command on the server. ok is false for a file that was not restored,
// or not from a backup of this package. It has what the backup says of itself, so not
// its name, which a person can have changed.
func (b *Backups) Source(ctx context.Context, file string) (from Backup, at time.Time, ok bool, err error) {
	db, err := b.db(file)
	if err != nil {
		return from, at, false, err
	}
	text, at, err := db.From(ctx)
	var r record
	if err != nil || json.Unmarshal([]byte(text), &r) != nil || r.App != b.c.App {
		return from, time.Time{}, false, err
	}
	from = b.described(&r)
	from.File = file
	return from, at, true, nil
}

// named says whether a file has the name of a backup of this app, and of when.
func (b *Backups) named(name string) (time.Time, bool) {
	n, is := strings.CutPrefix(strings.TrimSuffix(name, ".db"), b.c.App+"-")
	at, err := time.Parse(stamp, n[strings.LastIndex(n, "-")+1:])
	return at, is && err == nil
}

// unread says why a file with the name of a backup says nothing. It is empty for one that is no
// SQLite file: that is of an older version of the app, or of nobody we know.
func unread(p string) Fit {
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrPermission) {
		return StoreNoAccess
	}
	if err != nil {
		return StoreDamaged
	}
	defer f.Close()
	const magic = "SQLite format 3\x00"
	head := make([]byte, len(magic))
	n, err := io.ReadFull(f, head)
	if n == 0 || err == nil && string(head) == magic {
		return StoreDamaged
	}
	return ""
}

// Remove deletes a backup of the list. It is gone for everybody.
func (b *Backups) Remove(ctx context.Context, name string) error {
	dir, err := b.folder(false)
	if err != nil {
		return err
	}
	if _, err := b.find(ctx, dir, name); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, name)); err != nil {
		return filesafe.ReduceOSError(err)
	}
	return b.refresh(ctx)
}
