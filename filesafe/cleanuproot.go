package filesafe

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"time"

	"github.com/cplieger/go/filesafe/internal/osreason"
)

// SweepResult is the per-outcome accounting of one stale-temp sweep, returned by
// both CleanupStaleTemps and CleanupStaleTempsInRoot.
//
// Failed and Unreadable are separate because they are different operator problems.
// Failed means a temp was found and could not be reclaimed (permissions on the file,
// or an IO error) — orphans are accumulating. Unreadable means a subdirectory could
// not be entered at all, so it may be hiding orphans nobody has counted. A caller
// that folds them together cannot tell an operator which one to go fix.
type SweepResult struct {
	// Removed counts temps reclaimed.
	Removed int
	// Failed counts candidates that could not be inspected or unlinked.
	Failed int
	// Unreadable counts sub-paths the walk could not enter.
	Unreadable int
}

// CleanupStaleTempsInRoot removes the temps this package created
// (".atomicfile-<digits>.tmp") older than maxAge inside root, one directory
// deep unless WithRecursive, and reports the counts. Each stat and unlink goes
// through the candidate's parent pinned by OpenParentInRoot; docs/confinement.md
// has what that pin covers and what it does not. The walk stops once ctx is
// done and returns ctx.Err() with the counts so far. A non-positive maxAge is
// ErrInvalidArgument and a nil root ErrUnsafePath; the caller owns root.
func CleanupStaleTempsInRoot(ctx context.Context, root *os.Root, maxAge time.Duration, opts ...SweepOption) (SweepResult, error) {
	c := buildSweepCfg(opts)
	if root == nil {
		return SweepResult{}, fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	if maxAge <= 0 {
		return SweepResult{}, fmt.Errorf("%w: maxAge %s is not positive", ErrInvalidArgument, maxAge)
	}

	s := &rootSweep{
		root:      root,
		cutoff:    time.Now().Add(-maxAge),
		logger:    c.logger,
		ctx:       ctx,
		recursive: c.recursive,
	}
	if walkErr := WalkDirInRoot(ctx, root, s.visit); walkErr != nil {
		return s.result, walkErr
	}
	return s.result, nil
}

// rootSweep carries the mutable accounting of one CleanupStaleTempsInRoot walk, so
// the WalkDir callback is a named method rather than a closure over five variables.
type rootSweep struct {
	ctx       context.Context
	root      *os.Root
	logger    *slog.Logger
	cutoff    time.Time
	result    SweepResult
	recursive bool
}

// visit is the WalkDirInRoot callback. A done context aborts the sweep between
// entries. A walk error at the root aborts it too — the tree itself is unusable —
// while an error below the root is counted as an unreadable sub-path and skipped,
// because a partial sweep is strictly better than none and the count tells the caller
// it happened.
func (s *rootSweep) visit(rel string, d fs.DirEntry, walkErr error) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if walkErr != nil {
		if rel == "." {
			return walkErr
		}
		s.logger.Debug("filesafe.CleanupStaleTempsInRoot: skipping unreadable path",
			"path", rel, "reason", osreason.Reason(walkErr))
		s.result.Unreadable++
		return nil
	}
	if d.IsDir() {
		if !s.recursive && rel != "." {
			// Without WithRecursive the sweep is one directory deep, matching
			// CleanupStaleTemps. SkipDir prunes the subtree rather than visiting and
			// discarding every entry in it, so a flat sweep of a directory holding a
			// large tree stays cheap.
			return fs.SkipDir
		}
		return nil
	}
	didRemove, didFail := reapStaleTempInRoot(s.root, rel, d.Name(), s.cutoff, s.logger)
	if didRemove {
		s.result.Removed++
	}
	if didFail {
		s.result.Failed++
	}
	return nil
}

// reapStaleTempInRoot is reapStaleTemp with every filesystem touch routed through
// root, and through a PINNED parent directory rather than through the multi-component
// path the walk reported. rel is the root-relative path; base is its final element,
// which is what the temp-name shape is matched against.
//
// Pinning the parent is what makes the promise below true of the whole path rather
// than only of its last component. An *os.Root confines a path but deliberately
// FOLLOWS a symlink component that stays inside it, so stat-ing rel and then unlinking
// rel — two lookups of a multi-component name — can address two different files if an
// ancestor DIRECTORY is swapped for a symlink in between: the confinement still holds,
// and the unlink still lands on a name of this package's own temp shape, but on one the
// sweep never inspected and whose age it never checked. OpenParentInRoot descends
// component by component, refusing a symlink and confirming each directory's identity,
// so only the BASENAME is ever looked up afterwards and no ancestor remains in the
// unlink's path. A pin refused after the walk enumerated the entry is a candidate this
// sweep cannot account for, so it counts as Failed like any other uninspectable
// candidate; a component that has simply vanished is benign, as below.
//
// The re-stat before removal is not redundant. The walk's DirEntry came from a
// readdir that may be several entries stale, so the name could since have become a
// directory or a symlink; Lstat through the pinned parent re-establishes that this is
// still a regular file immediately before unlinking it, and never follows a symlink
// left under a temp's name.
func reapStaleTempInRoot(root *os.Root, rel, base string, cutoff time.Time, logger *slog.Logger) (didRemove, didFail bool) {
	if !isStaleTempName(base) {
		return false, false
	}
	// name is rel's final element, i.e. the same base the check above matched; taking
	// it from the pin rather than reusing base keeps the operations and the path
	// validation on one spelling.
	parent, name, pinErr := OpenParentInRoot(root, rel)
	if pinErr != nil {
		if errors.Is(pinErr, fs.ErrNotExist) {
			// A directory on the way to the temp vanished with it: the same benign
			// race as the Lstat arm below.
			return false, false
		}
		logger.Debug("filesafe.CleanupStaleTempsInRoot: could not pin the parent directory",
			"path", rel, "reason", osreason.Reason(pinErr))
		return false, true
	}
	defer func() { _ = parent.Close() }()

	info, statErr := parent.Lstat(name)
	if statErr != nil {
		logger.Debug("filesafe.CleanupStaleTempsInRoot: stat failed", "path", rel, "reason", osreason.Reason(statErr))
		if errors.Is(statErr, fs.ErrNotExist) {
			// Vanished between the readdir and the Lstat: a co-mounting reaper, or
			// the write it belonged to completing its rename. Benign, as below.
			return false, false
		}
		// A permission or IO error means orphans may be accumulating unnoticed, so
		// it has to reach the caller's aggregate rather than only the Debug log.
		return false, true
	}
	if !info.Mode().IsRegular() || info.ModTime().After(cutoff) {
		return false, false
	}
	if rmErr := parent.Remove(name); rmErr != nil {
		if errors.Is(rmErr, fs.ErrNotExist) {
			return false, false
		}
		logger.Debug("filesafe.CleanupStaleTempsInRoot: remove failed", "path", rel, "reason", osreason.Reason(rmErr))
		return false, true
	}
	return true, false
}
