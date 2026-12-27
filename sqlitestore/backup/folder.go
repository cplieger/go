package backup

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/filesafe"
	"github.com/cplieger/go/sqlitestore"
)

// elsewhere is the file in the app's own folder that names the one a person has
// chosen. The setting itself lies in the store, which may be lost.
const elsewhere = "elsewhere"

// folder is where the backups go.
func (b *Backups) folder(create bool) (string, error) {
	text, err := os.ReadFile(filepath.Join(b.c.Dir, elsewhere))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", filesafe.ReduceOSError(err)
	}
	dir := strings.TrimSpace(string(text))
	if dir != "" {
		return dir, isFolder(dir)
	}
	if create {
		err = filesafe.ReduceOSError(os.MkdirAll(b.c.Dir, 0o700))
	} else {
		err = nil
	}
	return b.c.Dir, err
}

func isFolder(dir string) error {
	st, err := os.Stat(dir) //nolint:gosec,nolintlint // a person who may set it has chosen this folder
	if err == nil && st.IsDir() && filepath.IsAbs(dir) {
		return nil
	}
	return errors.Join(ErrFolderGone, filesafe.ReduceOSError(err))
}

// MoveTo sends the backups from now on to a folder a person has chosen, which has
// to be there, or with an empty one back to the app's own. The old ones stay where
// they are. The app calls it when the setting changes.
func (b *Backups) MoveTo(ctx context.Context, dir string) error {
	if err := os.MkdirAll(b.c.Dir, 0o700); err != nil {
		return filesafe.ReduceOSError(err)
	}
	p := filepath.Join(b.c.Dir, elsewhere)
	if dir == "" || filepath.Clean(dir) == filepath.Clean(b.c.Dir) {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return filesafe.ReduceOSError(err)
		}
		return nil
	}
	if err := isFolder(dir); err != nil {
		return err
	}
	if rel, err := filepath.Rel(b.c.Store.Dir, dir); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
		return errors.New("backup: the folder of the backups cannot lie in the live one")
	}
	_, err := filesafe.WriteFile(ctx, p, []byte(dir+"\n"))
	return filesafe.ReduceOSError(err)
}

// Folder is the list of the backups.
type Folder struct {
	Dir     string
	Backups []Backup // the newest first
}

// Backup is one backup.
type Backup struct {
	Name string
	File string // of the store
	// Made is when it was made, equal for all files of one run. Seen is the last
	// night on which it was still right.
	Made, Seen time.Time
	Took       time.Duration
	Bytes      int64
	Why        Reason
	Who        string
	Version    string // of the app that made it
	KeyID      string
	// OtherKey says that the app seals with another key now. The backup can be
	// taken back, and every sealed secret has to be given again.
	OtherKey bool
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

// The reasons.
const (
	StoreNewer    Fit = "store_newer"
	StoreDamaged  Fit = "store_damaged"
	StoreOtherApp Fit = "store_other_app"
)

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

// List reads the folder. Files that are not of this app are passed over.
func (b *Backups) List(ctx context.Context) (Folder, error) {
	dir, err := b.folder(false)
	if err != nil {
		return Folder{}, err
	}
	all, err := b.list(ctx, dir)
	return Folder{Dir: dir, Backups: all}, err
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
		if !strings.HasPrefix(e.Name(), b.c.App+"-") || filepath.Ext(e.Name()) != ".db" {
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
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() {
		return Backup{}, errors.Join(ErrNotOurs, filesafe.ReduceOSError(err))
	}
	a, err := sqlitestore.Look(ctx, b.c.Store, p)
	if e := ctx.Err(); e != nil {
		return Backup{}, e
	}
	var r record
	if err == nil {
		err = json.Unmarshal([]byte(a.Text), &r)
	}
	if err != nil || r.Run.IsZero() {
		return Backup{}, errors.Join(ErrNotOurs, err)
	}
	seen := r.Run
	if st.ModTime().After(seen) {
		seen = st.ModTime()
	}
	return Backup{
		Name: name, File: a.File, Made: r.Run, Seen: seen, Took: r.Took, Bytes: st.Size(), Why: r.Why, Who: r.Who,
		Version: a.Version, KeyID: r.KeyID, OtherKey: b.c.KeyID != nil && r.KeyID != b.c.KeyID(),
		Without: r.Without, Rows: r.Rows, Fits: fit(a.Fits), digest: r.Digest,
	}, nil
}

// Path returns where a backup of the list lies, for [sqlitestore.Restore]. A name
// that is not in the list is [ErrNotOurs], so no caller can hand in a path.
func (b *Backups) Path(ctx context.Context, name string) (string, error) {
	dir, err := b.folder(false)
	if err != nil {
		return "", err
	}
	if name == "" || filepath.Base(name) != name {
		return "", ErrNotOurs
	}
	if _, err := b.look(ctx, dir, name); err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}

// Remove deletes a backup of the list. It is gone for everybody.
func (b *Backups) Remove(ctx context.Context, name string) error {
	p, err := b.Path(ctx, name)
	if err != nil {
		return err
	}
	return filesafe.ReduceOSError(os.Remove(p))
}
