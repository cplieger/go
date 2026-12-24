package filesafe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
)

// walkReadDirBatch bounds one ReadDir call's memory: fs.WalkDir reads and
// sorts a directory's whole inventory before the first callback, so a large
// or hostile directory is resident before the caller can refuse it. Not
// configurable — a caller that wants to stop early returns fs.SkipAll from fn.
const walkReadDirBatch = 256

// WalkDirInRoot hands every entry of root's tree to fn as fs.WalkDir does:
// root-relative, slash-separated on every OS, the root first as ".", then
// pre-order, with fs.SkipDir and fs.SkipAll as usual. A directory it cannot
// open or read is reported in a second call for that path, with a *NameError
// over the cause; only a failed stat of the root itself passes a nil
// DirEntry. It descends no symlinked directory and refuses a non-directory
// swapped in for one. Entries arrive before subdirectories, sorted only
// within a batch, and the walk stops between batches once ctx is done.
func WalkDirInRoot(ctx context.Context, root *os.Root, fn fs.WalkDirFunc) error {
	if root == nil {
		return fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	if fn == nil {
		return fmt.Errorf("%w: nil walk function", ErrInvalidArgument)
	}
	w := &rootWalk{ctx: ctx, root: root, fn: fn}
	err := w.run()
	if errors.Is(err, fs.SkipDir) || errors.Is(err, fs.SkipAll) {
		return nil
	}
	return err
}

// rootWalk carries one WalkDirInRoot traversal.
type rootWalk struct {
	ctx     context.Context
	root    *os.Root
	fn      fs.WalkDirFunc
	stopped bool
}

// walkAction is what one callback answer means for the traversal.
type walkAction int

const (
	walkContinue walkAction = iota
	walkSkipDir
	walkStop
)

// classifyWalkAnswer splits a callback's return into a traversal action and
// a real error. Only the second is ever propagated to WalkDirInRoot's caller.
func classifyWalkAnswer(err error) (walkAction, error) {
	switch {
	case err == nil:
		return walkContinue, nil
	case errors.Is(err, fs.SkipAll):
		return walkStop, nil
	case errors.Is(err, fs.SkipDir):
		return walkSkipDir, nil
	default:
		return walkContinue, err
	}
}

func cmpEntryName(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) }

// walkDir is one pending directory: its root-relative name and the DirEntry
// its parent's listing gave it, which a failure report hands back to fn.
type walkDir struct {
	d   fs.DirEntry
	rel string
}

// run visits the root and then streams every directory reachable from it,
// keeping the pending set as a stack of NAMES so no ancestor handle stays
// open during the descent.
func (w *rootWalk) run() error {
	if err := w.ctx.Err(); err != nil {
		return fmt.Errorf("filesafe: %w", err)
	}
	fi, err := w.root.Stat(".")
	if err != nil {
		return w.fn(".", nil, derivedErr(".", "stat the root", err))
	}
	rootEntry := fs.FileInfoToDirEntry(fi)
	act, cbErr := classifyWalkAnswer(w.fn(".", rootEntry, nil))
	if cbErr != nil {
		return cbErr
	}
	if act != walkContinue {
		return nil
	}

	pending := []walkDir{{d: rootEntry, rel: "."}}
	for len(pending) > 0 {
		dir := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		subdirs, streamErr := w.streamDir(dir)
		if streamErr != nil {
			return streamErr
		}
		if w.stopped {
			return nil
		}
		// Reversed, so the stack pops subdirectories in the order they were read.
		slices.Reverse(subdirs)
		pending = append(pending, subdirs...)
	}
	return nil
}

// streamDir visits one directory's entries in fixed-size batches and reports
// the subdirectories found under it. The handle is closed before any of
// them is opened.
func (w *rootWalk) streamDir(dir walkDir) ([]walkDir, error) {
	handle, err := openDirInRoot(w.root, dir.rel)
	if err != nil {
		return nil, w.reportDirFailure(dir, "open the directory", err)
	}
	defer func() { _ = handle.Close() }()

	var subdirs []walkDir
	for {
		if ctxErr := w.ctx.Err(); ctxErr != nil {
			return subdirs, fmt.Errorf("filesafe: %w", ctxErr)
		}
		entries, readErr := handle.ReadDir(walkReadDirBatch)
		slices.SortFunc(entries, cmpEntryName)
		batch, endDir, visitErr := w.visitBatch(dir.rel, entries)
		subdirs = append(subdirs, batch...)
		if visitErr != nil {
			return nil, visitErr
		}
		if endDir {
			return subdirs, nil
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return subdirs, nil
			}
			return subdirs, w.reportDirFailure(dir, "read the directory", readErr)
		}
	}
}

// visitBatch hands one batch of directory entries to the callback,
// root-relative, and reports the subdirectories among them. endDir is true
// when nothing further in this directory is to be read: fs.SkipAll,
// fs.SkipDir on a non-directory entry, or a callback error.
func (w *rootWalk) visitBatch(dir string, entries []fs.DirEntry) (subdirs []walkDir, endDir bool, err error) {
	for _, entry := range entries {
		rel := entry.Name()
		if dir != "." {
			rel = path.Join(dir, entry.Name())
		}
		entry = walkEntry{DirEntry: entry, rel: rel}
		act, cbErr := classifyWalkAnswer(w.fn(rel, entry, nil))
		switch {
		case cbErr != nil:
			return subdirs, true, cbErr
		case act == walkStop:
			w.stopped = true
			return subdirs, true, nil
		case act == walkSkipDir && !entry.IsDir():
			return subdirs, true, nil
		case act == walkSkipDir:
			continue
		case entry.IsDir():
			// Queued on the DIRENT type, so a symlinked directory is never descended.
			subdirs = append(subdirs, walkDir{d: entry, rel: rel})
		}
	}
	return subdirs, false, nil
}

// walkEntry is the fs.DirEntry the walk hands its callback. Its Info can
// lstat the entry by this package's join with the directory, so a failure
// there is reduced and named rel, as the walk's own failures are.
type walkEntry struct {
	fs.DirEntry
	rel string
}

func (e walkEntry) Info() (fs.FileInfo, error) {
	fi, err := e.DirEntry.Info()
	return fi, derivedErr(e.rel, "stat the entry", err)
}

// reportDirFailure hands a directory-level failure to the callback for the
// path it belongs to, named so its message renders no path, its cause
// reduced, since every name the walk reaches is one it found, and translates
// the answer: nil (or fs.SkipDir) leaves the walk running, fs.SkipAll ends
// it, anything else aborts it.
func (w *rootWalk) reportDirFailure(dir walkDir, detail string, err error) error {
	act, cbErr := classifyWalkAnswer(w.fn(dir.rel, dir.d, derivedErr(dir.rel, detail, err)))
	if cbErr != nil {
		return cbErr
	}
	if act == walkStop {
		w.stopped = true
	}
	return nil
}
