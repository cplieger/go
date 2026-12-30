package backupapi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore/backup"
)

// How long a folder may take to answer: to say that it is there, and to be read or
// written.
const (
	lookTime = 5 * time.Second
	readTime = 30 * time.Second
)

// folders are the place itself and what lies below it, one step deep, and the one
// the backups go to.
func (c *Calls) folders(ctx context.Context, _ httpwire.NoParts) (Folders, error) {
	out := Folders{Folders: []Folder{}}
	at, err := c.list(ctx)
	out.Gone = errors.Is(err, backup.ErrFolderGone)
	if err != nil && !out.Gone {
		return out, err
	}
	out.Chosen = c.nameOf(at.Dir)
	if c.c.Place == "" {
		return out, nil
	}
	names, err := c.places()
	if errors.Is(err, errSlow) {
		return out, nil
	}
	if err != nil {
		return out, errors.New("backupapi: the place for the backups cannot be read") // the error has its path
	}
	live, err := device(c.c.Store.Dir)
	if err != nil {
		return out, err
	}
	for _, n := range names {
		if d, err := c.device(FolderName(n)); err == nil {
			out.Folders = append(out.Folders, Folder{Folder: FolderName(n), SameDisk: d == live})
		}
	}
	return out, nil
}

// nameOf is the name of dir, nil for a folder that cannot be chosen any more or that
// did not answer.
func (c *Calls) nameOf(dir string) *FolderName {
	switch {
	case dir == "":
		return nil
	case filepath.Clean(dir) == filepath.Clean(c.c.Dir):
		return new(FolderName(""))
	case c.c.Place != "" && filepath.Clean(dir) == filepath.Clean(c.c.Place):
		return new(FolderName("."))
	case c.c.Place != "" && filepath.Dir(filepath.Clean(dir)) == filepath.Clean(c.c.Place):
		return new(FolderName(filepath.Base(dir)))
	default:
		return nil
	}
}

// move sends the backups to another folder from now on.
func (c *Calls) move(ctx context.Context, call httpwire.Call[httpwire.None, httpwire.None, Move, httpwire.None]) (httpwire.None, error) {
	var none httpwire.None
	end, busy := c.alone()
	if busy != nil {
		return none, busy
	}
	defer end()
	// What waits for the restart was chosen from the folder of now.
	if err := c.free(ctx); err != nil {
		return none, err
	}
	dir, hung := "", new(atomic.Int32) // the way home is open while a share hangs
	if name := call.Body.Folder; name != "" {
		hung = &c.hung
		if _, err := c.device(name); err != nil {
			return none, backup.ErrFolderGone
		}
		dir = filepath.Join(c.c.Place, string(name))
	}
	if err := c.before(ctx, Act{Does: DeedMove, Folder: call.Body.Folder}); err != nil {
		return none, err
	}
	// The page can go: a folder that is half told would be a stranger's. Once this call
	// has given up, no share that answers late is chosen any more.
	told, giveUp := context.WithCancel(context.WithoutCancel(ctx))
	defer giveUp()
	_, err := soon(hung, readTime, func() (httpwire.None, error) { return none, c.c.Backups.MoveTo(told, dir) })
	defer c.Changed()
	if err != nil && dir != "" {
		if at, _ := c.list(ctx); filepath.Clean(at.Dir) == dir {
			return none, nil // it was told before the folder went away, which the list says
		}
	}
	switch {
	case errors.Is(err, errSlow):
		return none, errors.New("backupapi: the folder does not answer, and may be told yet") // not wrapped: the code says that nothing was done
	case errors.Is(err, backup.ErrFolderGone):
		return none, err
	case err != nil:
		return none, &httpwire.Error{Code: CodeFolderClosed, Message: "the app cannot write into this folder"}
	}
	return none, nil
}

// list is the store's list. A share that does not answer is as one that is gone.
func (c *Calls) list(ctx context.Context) (backup.Folder, error) {
	return soon(&c.hung, readTime, func() (backup.Folder, error) { return c.c.Backups.List(ctx) })
}

var (
	errSlow     = fmt.Errorf("backupapi: the folder does not answer: %w", backup.ErrFolderGone)
	errNoFolder = errors.New("backupapi: there is no such folder")
)

// soon is what f answers, or errSlow after limit: a dead share holds for good
// whoever asks it. While one is held, hung counts it, and nobody else is sent after
// it.
func soon[T any](hung *atomic.Int32, limit time.Duration, f func() (T, error)) (T, error) {
	type answer struct {
		v   T
		err error
	}
	var none T
	if hung.Load() > 0 {
		return none, errSlow
	}
	done := make(chan answer, 1)
	go func() { v, err := f(); done <- answer{v, err} }()
	select {
	case a := <-done:
		return a.v, a.err
	case <-time.After(limit):
		hung.Add(1)
		go func() { <-done; hung.Add(-1) }()
		return none, errSlow
	}
}

// places are the place itself and the folders directly below it, by name.
func (c *Calls) places() ([]string, error) {
	all, err := soon(&c.hung, lookTime, func() ([]os.DirEntry, error) { return os.ReadDir(c.c.Place) })
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	names := []string{"."}
	for _, e := range all {
		if e.Name()[0] != '.' {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

// device is the disk of a folder a person has chosen, or an error when that is no
// folder of the place.
func (c *Calls) device(name FolderName) (uint64, error) {
	n := string(name)
	if c.c.Place == "" || n != filepath.Base(n) || n == "/" || n != "." && n[0] == '.' { // a hidden one is in no list
		return 0, errNoFolder
	}
	return soon(&c.hung, lookTime, func() (uint64, error) {
		root, err := os.OpenRoot(c.c.Place) // a link that leads elsewhere is none
		if err != nil {
			return 0, errNoFolder
		}
		defer func() { _ = root.Close() }()
		st, err := root.Stat(n)
		if err != nil || !st.IsDir() {
			return 0, errNoFolder
		}
		return deviceOf(st)
	})
}

func device(dir string) (uint64, error) {
	st, err := os.Stat(dir)
	if err != nil {
		return 0, errNoFolder
	}
	return deviceOf(st)
}

func deviceOf(st os.FileInfo) (uint64, error) {
	s, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, errNoFolder
	}
	return s.Dev, nil
}
