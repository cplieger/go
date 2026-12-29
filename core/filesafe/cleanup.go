package filesafe

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"
)

// tempPrefix and tempSuffix bound the single temp-name shape used for every
// temp file this package creates: tempPrefix + <decimal digits> + tempSuffix
// (the digits come from randomTempName's crypto/rand draw). CleanupStaleTemps
// reclaims exactly that shape and nothing else.
const (
	tempPrefix = ".atomicfile-"
	tempSuffix = ".tmp"
)

// isAllDigits reports whether s is non-empty and all ASCII decimal digits —
// the shape of randomTempName's random middle.
func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// isStaleTempName reports whether name is one this package created:
// ".atomicfile-<digits>.tmp", with a non-empty all-digit middle. The digit
// requirement mirrors randomTempName's decimal middle exactly, so a
// caller-owned file that merely shares the prefix and suffix (e.g.
// ".atomicfile-notes.tmp") is never matched and never deleted.
//
// CutPrefix and CutSuffix rather than HasPrefix/HasSuffix plus a hand-computed
// slice: the arithmetic form was correct, but only because the prefix and suffix
// cannot overlap, so a reader had to prove that before believing the bounds.
// Cutting removes the argument along with the arithmetic.
func isStaleTempName(name string) bool {
	middle, ok := strings.CutPrefix(name, tempPrefix)
	if !ok {
		return false
	}
	middle, ok = strings.CutSuffix(middle, tempSuffix)
	if !ok {
		return false
	}
	return isAllDigits(middle)
}

// CleanupStaleTemps opens dir once and runs CleanupStaleTempsInRoot through
// it, so a writer that moves an ancestor meanwhile moves no step elsewhere: it
// removes the temps this package created (".atomicfile-<digits>.tmp") whose
// mtime is older than maxAge, one directory deep unless WithRecursive. A
// missing dir sweeps nothing, an empty dir is ErrEmptyPath, a non-positive
// maxAge ErrInvalidArgument, and a failure of dir itself is named dir. maxAge
// must exceed the longest time a concurrent writer holds a temp
// (docs/temp-files.md).
func CleanupStaleTemps(ctx context.Context, dir string, maxAge time.Duration, opts ...SweepOption) (SweepResult, error) {
	if dir == "" {
		return SweepResult{}, ErrEmptyPath
	}
	if maxAge <= 0 {
		return SweepResult{}, fmt.Errorf("%w: maxAge %s is not positive", ErrInvalidArgument, maxAge)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return SweepResult{}, fmt.Errorf("filesafe: %w", ctxErr)
	}
	root, err := os.OpenRoot(dirOpenName(dir))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return SweepResult{}, nil
		}
		err = rootOpenErr(err, func() (fs.FileInfo, error) { return os.Stat(dir) })
		return SweepResult{}, nameOSErr(dir, sweepDetail, callerPath(dir, err))
	}
	defer func() { _ = root.Close() }()
	res, err := CleanupStaleTempsInRoot(ctx, root, maxAge, opts...)
	return res, sweepDirErr(dir, err)
}

// sweepDetail is CleanupStaleTemps' word for what it was doing, on a
// refusal of the directory it was given.
const sweepDetail = "sweep the directory"

// sweepDirErr names a failure of the swept directory itself, which the rooted
// sweep names ".", by dir, the caller's name for it.
func sweepDirErr(dir string, err error) error {
	if name, ok := FailedName(err); ok && name == "." {
		return &NameError{name: new(dir), Detail: sweepDetail, cause: holdCause(err)}
	}
	return err
}
