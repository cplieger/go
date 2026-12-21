package filesafe

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/cplieger/go/filesafe/internal/osreason"
)

// validateRootName checks that name is a non-empty, relative, null-byte-free
// path for use as a key into an *os.Root, returning the cleaned form. It
// allows "..": the root itself refuses a name that escapes its tree. A name
// cleaning to "." is a directory ProbeWritableInRoot takes; an operation
// that needs an entry uses validateRootEntry.
func validateRootName(name string) (string, error) {
	if name == "" {
		return "", ErrEmptyPath
	}
	if strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("%w: contains null byte", ErrUnsafePath)
	}
	// A Windows rooted (\x) or drive-relative (C:x) name is not IsAbs, yet
	// it is not relative to the root either.
	if filepath.IsAbs(name) || filepath.VolumeName(name) != "" || os.IsPathSeparator(name[0]) {
		return "", &NameError{name: new(name), Class: ErrUnsafePath, Detail: "not relative"}
	}
	return filepath.Clean(name), nil
}

// validateRootDirName is validateRootName for the rooted directory forms,
// which also refuse a name that leaves root, on every platform: their parent
// pin takes a raw openat(2), which would follow "..".
func validateRootDirName(name string) (string, error) {
	clean, err := validateRootName(name)
	if err != nil {
		return "", err
	}
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", &NameError{name: new(clean), Class: ErrUnsafePath, Detail: "outside the root"}
	}
	return clean, nil
}

// validateRootEntry is validateRootName for an operation that must name an
// ENTRY inside root rather than a directory: it additionally refuses a name
// whose final element is ".", ".." or the separator, none of which an
// operation can create, rename onto or unlink.
func validateRootEntry(name string) (string, error) {
	clean, err := validateRootName(name)
	if err != nil {
		return "", err
	}
	switch filepath.Base(clean) {
	case ".", "..", string(filepath.Separator):
		return "", &NameError{name: new(name), Class: ErrUnsafePath, Detail: "names no entry"}
	}
	return clean, nil
}

// randomTempName returns a temp base name of the exact shape CleanupStaleTemps
// recognises (".atomicfile-<digits>.tmp"), drawing the digit run from
// crypto/rand.
//
// It cannot fail: crypto/rand.Read is documented never to return an error.
func randomTempName() string {
	var b [8]byte
	rand.Read(b[:])
	return tempPrefix + strconv.FormatUint(binary.LittleEndian.Uint64(b[:]), 10) + tempSuffix
}

// createTempInRoot creates an exclusive temp inside parent, the directory dir
// names, retrying a collision as os.CreateTemp does; a failure is tempErr's
// PhaseTempCreate WriteError naming dest, and name and leaked are relative to
// the caller's root. WithMode creates it 0o600 and attempts owner-only access
// before any data goes in (enforcePrivateTemp), staged being the reach it got;
// WithDataMode chmods it to the mode, unproved; without either it is 0o666
// like os.Create. A staging failure removes the temp; leaked names it when
// that removal failed.
func createTempInRoot(parent *os.Root, dir, dest string, c *cfg) (f *os.File, name string, staged *Reach, leaked string, err error) {
	perm := os.FileMode(0o666)
	switch {
	case c.dataMode:
		perm = c.mode
	case c.modeSet:
		perm = 0o600
	}
	for try := 0; ; try++ {
		base := randomTempName()
		name = filepath.Join(dir, base)
		f, err = parent.OpenFile(base, os.O_RDWR|os.O_CREATE|os.O_EXCL, perm)
		if err == nil {
			staged, err = stageTempMode(f, dest, c)
			if err != nil {
				f.Close()
				if rmErr := parent.Remove(base); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
					c.logger.Debug("filesafe: temp file cleanup failed", "path", name, "reason", osreason.Reason(rmErr))
					leaked = name
				}
				return nil, "", nil, leaked, tempErr(PhaseTempCreate, dest, err)
			}
			return f, name, staged, "", nil
		}
		if errors.Is(err, fs.ErrExist) && try < 10000 {
			continue
		}
		return nil, "", nil, "", tempErr(PhaseTempCreate, dest, err)
	}
}

// tempErr is the WriteError in phase for a failure on the staged temp, whose
// name this package derived, so its cause is reduced (ReduceOSError).
func tempErr(phase WritePhase, dest string, err error) *WriteError {
	return &WriteError{Phase: phase, name: new(dest), cause: holdCause(ReduceOSError(err))}
}

// stageTempMode sets a new temp's mode before any data goes into it, as
// createTempInRoot describes.
func stageTempMode(f *os.File, dest string, c *cfg) (*Reach, error) {
	switch {
	case c.dataMode:
		_, err := setDataMode(f, c.mode, dest)
		return nil, err
	case c.modeSet:
		return enforcePrivateTemp(f, dest)
	}
	return nil, nil
}

// setDataMode is setMode on f, which the caller just created, where EPERM
// counts as not stored too: on an object the caller owns it is OpenZFS
// aclmode=restricted refusing a chmod over an inherited list (zfsprops(7)).
func setDataMode(f *os.File, mode os.FileMode, name string) (stored bool, err error) {
	stored, err = setMode(f, mode, name)
	if errors.Is(err, syscall.EPERM) {
		return false, nil
	}
	return stored, err
}

// setMode chmods f, a descriptor this package opened, to mode and reports
// whether the filesystem stored it; a mode not stored is no error, any other
// failure is, named name with its cause reduced (enforceMode).
func setMode(f *os.File, mode os.FileMode, name string) (stored bool, err error) {
	if _, err = enforceMode(f, mode, name); err != nil {
		if _, notStored := errors.AsType[*ModeNotStoredError](err); notStored {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// checkWriteTargetInRoot refuses a target an atomic write must not replace,
// looking it up inside parent, the directory the rename goes through: a
// symlink (ErrSymlinkTarget, the rename would replace the link), anything
// else not regular (ErrNotRegular, since rename(2) replaces a FIFO, socket or
// device node), and a target refuseReadOnlyTarget refuses. A missing target
// is fine. It is a check-then-act: rename(2) has no "only if regular" mode.
// name, relative to the caller's root, names a refusal.
func checkWriteTargetInRoot(parent *os.Root, name string) error {
	fi, err := parent.Lstat(filepath.Base(name))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		// name is the base name an absolute-path write derived, or the
		// caller's own: reduced either way.
		return derivedErr(name, "stat the target", err)
	}
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		return &NameError{name: new(name), Class: ErrSymlinkTarget}
	case !fi.Mode().IsRegular():
		return notRegular(name, fi.Mode())
	}
	return refuseReadOnlyTarget(name, fi.Mode())
}

// rootRename renames inside root. It is a package var so a test can count a
// retried replace, and can drive the one outcome the real call cannot be
// asked for: a rename that fails after the new name took effect.
var rootRename = (*os.Root).Rename

// openDir opens dir, a cleaned path, once with open and returns it, after
// making it first when c asks for parent directories: open walks up until a
// level opens, and each missing level below is made through its parent's
// handle (mkdirBelow). So no look at a level is separate from the handle the
// call then acts through. A failed open of dir itself comes back whole, for
// the caller to name; any other cause is reduced. The caller closes d.
func openDir(open func(string) (*os.Root, error), dir string, c *cfg) (d *os.Root, dirSyncFailed bool, err error) {
	mode, enforce, create := c.parentDirs()
	rel := "."
	for cur := dir; ; {
		if d, err = open(cur); err == nil {
			if rel == "." {
				return d, false, nil
			}
			made, durable, mkErr := mkdirBelow(d, cur, rel, mode, enforce, c)
			return made, !durable, mkErr
		}
		parent := filepath.Dir(cur)
		switch {
		case cur == dir && (!create || !errors.Is(err, fs.ErrNotExist)):
			return nil, false, err
		case !errors.Is(err, fs.ErrNotExist) || parent == cur:
			return nil, false, ReduceOSError(err)
		}
		rel = filepath.Join(filepath.Base(cur), rel)
		cur = parent
	}
}

// reducedOpen reduces the one cause openDir leaves whole, the failed open of
// dir itself, for a caller whose dir is a name this package derived; every
// other cause openDir returns is reduced already, joins included.
func reducedOpen(err error) error {
	if pe, ok := err.(*fs.PathError); ok { //nolint:errorlint // openDir returns that open's own error, unwrapped
		return ReduceOSError(pe)
	}
	return err
}

// openWriteDir is openDir for dir inside root, which a direct child's "."
// leaves as root itself, unowned; own reports that the caller closes parent.
func openWriteDir(root *os.Root, dir string, c *cfg) (parent *os.Root, own, dirSyncFailed bool, err error) {
	if dir == "." {
		return root, false, false, nil
	}
	parent, dirSyncFailed, err = openDir(func(name string) (*os.Root, error) {
		r, openErr := root.OpenRoot(childDirOpenName(name))
		return r, rootOpenErr(openErr, func() (fs.FileInfo, error) { return root.Stat(name) })
	}, dir, c)
	return parent, err == nil, dirSyncFailed, err
}

// mkdirBelow makes each level of rel inside cur, the opened level named name,
// through the handle on that level's parent, and returns the last level opened
// as a root; it closes cur and every level it passes. Each level is fsynced
// into its parent, one a racing writer made first included, which
// os.Root.MkdirAll would not do: an entry never fsynced into its parent can
// vanish in a crash. durable is false when such a sync failed.
func mkdirBelow(cur *os.Root, name, rel string, mode os.FileMode, enforce bool, c *cfg) (made *os.Root, durable bool, err error) {
	durable = true
	for component := range strings.SplitSeq(rel, string(filepath.Separator)) {
		name = filepath.Join(name, component)
		next, levelErr := mkdirLevel(cur, component, name, mode, enforce)
		if levelErr != nil {
			cur.Close()
			return nil, false, levelErr
		}
		if syncErr := syncCreatedDirParent(cur, "."); syncErr != nil {
			c.logger.Warn("filesafe: fsync of a created directory's parent failed; write is not durable",
				c.nameArgs("dir", name, "reason", osreason.Reason(syncErr))...)
			durable = false
		}
		cur.Close()
		cur = next
	}
	return cur, durable, nil
}

// Test hooks: levelMadeHook runs in mkdirLevel between the Mkdir and the
// level's Lstat, levelCreatedHook between that Lstat and the level's open,
// and removeCreatedHook in removeCreated between the entry's match and its
// removal.
var levelMadeHook, levelCreatedHook, removeCreatedHook func()

// openLevel opens a level mkdirLevel made as its own root. It is a package
// var so a test can fail the open as a process at its descriptor limit does.
var openLevel = func(parent *os.Root, base string) (*os.Root, error) {
	return parent.OpenRoot(childDirOpenName(base))
}

// mkdirLevel makes base inside parent at mode and returns it opened as its
// own root; a level a racing writer made first is opened as found. The level
// this call made is identified by an Lstat through parent right after the
// Mkdir. A change there (gone, another object at its open, a non-directory,
// or under enforce entries in it before or after its mode is proved) is
// ErrRaced. A failed open or proof tries to remove the level through parent
// when a new Lstat still finds the one it made; a raced proof (entries in it
// too) leaves it for a retry. Errors call it name; causes are reduced.
func mkdirLevel(parent *os.Root, base, name string, mode os.FileMode, enforce bool) (*os.Root, error) {
	hold, err := holdForRemove(parent)
	if err != nil {
		return nil, ReduceOSError(err)
	}
	defer hold.close()
	if mkErr := parent.Mkdir(base, mode); mkErr != nil {
		return openFoundLevel(parent, base, mkErr)
	}
	if levelMadeHook != nil {
		levelMadeHook()
	}
	lookup := func() (os.FileInfo, error) { return parent.Lstat(base) }
	made, err := lookup()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, levelRaced(name, ReduceOSError(err))
	case err != nil:
		return nil, ReduceOSError(err)
	case !made.IsDir():
		return nil, levelRaced(name, nil)
	}
	if levelCreatedHook != nil {
		levelCreatedHook()
	}
	remove := func() error { return hold.removeDir(parent, base) }
	next, err := openLevel(parent, base)
	if err != nil {
		err = ReduceOSError(err)
		same, lerr := sameEntry(lookup, made)
		// A level gone or replaced by a non-directory or a link changed under
		// the open, even if it is back by the time anyone looks.
		if nameStoppedResolving(err) || rootOwnRefusal(err) || lerr == nil && !same {
			err = levelRaced(name, err)
		}
		return nil, removeIfSame(same, lerr, remove, err)
	}
	if err := proveLevel(next, made, name, mode, enforce); err != nil {
		next.Close()
		if errors.Is(err, ErrRaced) {
			return nil, err
		}
		return nil, removeCreated(lookup, remove, made, err)
	}
	return next, nil
}

// openFoundLevel opens base, which a racing writer made first when mkErr is
// fs.ErrExist, as found; any other mkErr is the create's failure.
func openFoundLevel(parent *os.Root, base string, mkErr error) (*os.Root, error) {
	if !errors.Is(mkErr, fs.ErrExist) {
		return nil, ReduceOSError(mkErr)
	}
	found, err := parent.OpenRoot(childDirOpenName(base))
	if err != nil {
		return nil, ReduceOSError(rootOpenErr(err, func() (fs.FileInfo, error) { return parent.Stat(base) }))
	}
	return found, nil
}

// proveLevel compares the opened level with the object its create made, then,
// when enforce, finds it empty, as a level just made is, proves the
// filesystem stored mode on it and finds it empty again (relistEmpty).
func proveLevel(level *os.Root, made os.FileInfo, name string, mode os.FileMode, enforce bool) error {
	now, err := level.Stat(".")
	switch {
	case err != nil:
		return ReduceOSError(err)
	case !os.SameFile(made, now):
		return levelRaced(name, nil)
	case !enforce:
		return nil
	}
	d, err := openDirInRoot(level, ".")
	if err != nil {
		return ReduceOSError(err)
	}
	defer d.Close()
	if emptyErr := madeEmpty(d, name); emptyErr != nil {
		return emptyErr
	}
	if _, err = enforceMode(d, mode, name); err != nil {
		return err
	}
	return relistEmpty(d, name)
}

// madeEmpty refuses, as ErrRaced, a directory this call just made that already
// holds an entry, conservatively: another directory may have been put in its
// place before the first look, and no mode, list or owner change may land on
// such a one. A cooperating writer that fills it first is refused too.
func madeEmpty(d *os.File, name string) error {
	if _, err := d.Readdirnames(1); !errors.Is(err, io.EOF) {
		if err != nil {
			return derivedErr(name, "read the created directory", err)
		}
		return &NameError{name: new(name), Class: ErrRaced, Detail: "the created directory holds entries"}
	}
	return nil
}

// relistEmpty lists d, a directory this call made and has just tightened,
// again from its start, so an entry put there before the tightening, which
// madeEmpty's look could not see, is ErrRaced too. The directory is left in
// place for a retry to find as existing.
func relistEmpty(d *os.File, name string) error {
	if _, err := d.Seek(0, io.SeekStart); err != nil {
		return derivedErr(name, "read the created directory", err)
	}
	return madeEmpty(d, name)
}

// sameEntry reports whether the entry lookup reads now is want, the directory
// this call made; an entry gone or replaced is false with no error, and only
// a failed lookup returns its error.
func sameEntry(lookup func() (os.FileInfo, error), want os.FileInfo) (bool, error) {
	now, err := lookup()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	}
	return now.IsDir() && os.SameFile(want, now), nil
}

// removeCreated removes the directory this call created, as want saw it,
// after its open, mode or verdict was refused: left in place it would pass
// the next call as pre-existing. lookup and remove go through the handle on
// its parent the create used, so a writer of an ancestor cannot redirect
// either. An entry gone or replaced is left; a failed lookup or removal,
// such as for an entry a writer filled, joins its reduced cause to refused.
func removeCreated(lookup func() (os.FileInfo, error), remove func() error, want os.FileInfo, refused error) error {
	same, err := sameEntry(lookup, want)
	return removeIfSame(same, err, remove, refused)
}

// removeIfSame is removeCreated after its lookup, for a caller that read
// sameEntry's answer (same, err) itself.
func removeIfSame(same bool, err error, remove func() error, refused error) error {
	switch {
	case err != nil:
		return errors.Join(refused, ReduceOSError(err))
	case !same:
		return refused
	}
	if removeCreatedHook != nil {
		removeCreatedHook()
	}
	if rmErr := remove(); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
		return errors.Join(refused, ReduceOSError(rmErr))
	}
	return refused
}

func levelRaced(name string, cause error) error {
	return &NameError{name: new(name), Class: ErrRaced, Detail: "the created level changed before it was opened", cause: holdCause(cause)}
}

// removeTempInRoot deletes the temp tmpName names relative to the caller's
// root through parent, its staging directory, best-effort, logging at Debug
// when removal fails for a reason other than the file already being gone.
func removeTempInRoot(parent *os.Root, tmpName string, logger *slog.Logger) {
	if rmErr := parent.Remove(filepath.Base(tmpName)); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
		logger.Debug("filesafe: temp file cleanup failed", "path", tmpName, "reason", osreason.Reason(rmErr))
	}
}

// stagedTemp is what the pre-barrier preamble produces: the open temp file
// plus the names and durability state the two barriers need to publish it.
type stagedTemp struct {
	// file is the open temp file (see createTempInRoot for its mode).
	file *os.File
	// staged is the temp's reach after WithMode's staging setup.
	staged *Reach
	// parent is name's parent directory opened once as a root: the temp is
	// created, renamed, synced and removed through it alone.
	parent *os.Root
	// name is the cleaned final name, relative to root.
	name string
	// dest is the destination path a failure reports (WriteError.Name) and a
	// published write returns as Result.Path: destName's value.
	dest string
	// tmpName is the temp file's name, relative to root.
	tmpName string
	// ownParent records that the preamble opened parent, so the write closes
	// it; otherwise parent is the caller's root.
	ownParent bool
	// dirSyncFailed records that a directory this write CREATED could not
	// be fsynced into its own parent.
	dirSyncFailed bool
}

// openTempForRoot runs the pre-barrier preamble for every write: the
// argument, option and ctx refusals, which create nothing, then the parent
// opened once (openStagingDir), and the target's check and the temp's create
// in it. The target check and every later step of the write go through that
// one handle, so a writer of an ancestor cannot move the rename, the sync or a
// cleanup to a directory the check did not see.
func openTempForRoot(ctx context.Context, root *os.Root, name string, c *cfg) (stagedTemp, error) {
	if root == nil {
		return stagedTemp{}, fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	cleanName, err := validateRootEntry(name)
	if err != nil {
		return stagedTemp{}, err
	}
	if modeErr := c.writeOptionsErr(); modeErr != nil {
		return stagedTemp{}, modeErr
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return stagedTemp{}, fmt.Errorf("filesafe: %w", ctxErr)
	}
	dir, dest := filepath.Dir(cleanName), destName(root, cleanName)
	st := stagedTemp{name: cleanName, dest: dest}
	if st.parent, st.ownParent, st.dirSyncFailed, err = openStagingDir(root, dir, dest, c); err != nil {
		return stagedTemp{}, err
	}
	if err = checkWriteTargetInRoot(st.parent, cleanName); err == nil {
		st.file, st.tmpName, st.staged, _, err = createTempInRoot(st.parent, dir, dest, c)
	}
	if err != nil {
		st.closeParent()
		return stagedTemp{}, err
	}
	return st, nil
}

// openStagingDir is openWriteDir for a write's parent dir: a failure is the
// write's mkdir NameError under a mkdir option, else the PhaseTempCreate
// WriteError naming dest that the temp's create would give.
func openStagingDir(root *os.Root, dir, dest string, c *cfg) (parent *os.Root, own, dirSyncFailed bool, err error) {
	parent, own, dirSyncFailed, err = openWriteDir(root, dir, c)
	switch _, _, create := c.parentDirs(); {
	case err == nil:
		return parent, own, dirSyncFailed, nil
	case create:
		return nil, false, false, &NameError{name: new(dir), Detail: "create parent directory", cause: holdCause(reducedOpen(err))}
	}
	return nil, false, false, tempErr(PhaseTempCreate, dest, err)
}

// closeParent closes parent when the preamble opened it.
func (st *stagedTemp) closeParent() {
	if st.ownParent {
		st.ownParent = false
		st.parent.Close()
	}
}

// destName is the destination path an atomic write reports: root.Name()
// joined with the cleaned name, which for the absolute-path family, whose
// root is the target's own parent, is the caller's cleaned path.
func destName(root *os.Root, name string) string {
	return filepath.Join(root.Name(), name)
}

// writeAtomicInRoot is the write engine: run the pre-barrier preamble
// (openTempForRoot), run the caller's writeData step, then hand off to the
// temp-side barrier (finalizeTempFile) and the commit-side barrier
// (commitTempInRoot). Every filesystem operation runs through the
// *os.Root, and after the preamble through the parent's one handle, so a
// symlink or ".." component can never cause a write outside root's tree.
func writeAtomicInRoot(ctx context.Context, root *os.Root, name string, c *cfg, writeData func(*os.File) error) (Result, error) {
	st, err := openTempForRoot(ctx, root, name, c)
	if err != nil {
		return Result{}, err
	}
	defer st.closeParent()
	committed := false
	defer func() {
		if !committed {
			removeTempInRoot(st.parent, st.tmpName, c.logger)
		}
	}()
	// writeData writes through stagedWriter, so a failure the temp names is
	// already reduced and a caller reader's own error keeps its identity.
	if wErr := writeData(st.file); wErr != nil {
		st.file.Close()
		return Result{}, &WriteError{Phase: PhaseTempWrite, name: new(st.dest), cause: holdCause(wErr)}
	}
	reach, fErr := finalizeTempFile(ctx, st.file, st.dest, c)
	if fErr != nil {
		return Result{}, fErr
	}
	committed = true
	durable, cErr := commitTempInRoot(ctx, st.parent, st.file, st.tmpName, st.name, st.dest, c)
	// A PhaseRename error can come after the rename took effect, so the reach
	// is warned whether or not the write reports publication.
	c.warnPrivateFile(reach)
	if cErr != nil {
		return Result{}, cErr
	}
	return Result{Path: st.dest, Reach: reach, Durable: durable && !st.dirSyncFailed}, nil
}

// WriteFileInRoot is WriteFile for name, a path relative to root: every
// filesystem operation runs through the *os.Root, so a symlink or ".."
// component in name can never write outside root's tree. File mode: see
// WithMode. A nil error means the data was published in the directory the
// write opened for name (see Result.Path); check Result.Durable for crash
// durability. A nil root returns ErrUnsafePath.
func WriteFileInRoot(ctx context.Context, root *os.Root, name string, data []byte, opts ...WriteOption) (Result, error) {
	if root == nil {
		return Result{}, fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	c := buildRootWriteCfg(opts)
	if err := checkWriteCap(int64(len(data)), c.maxBytes); err != nil {
		return Result{}, err
	}
	return writeAtomicInRoot(ctx, root, name, c, writeBytes(data))
}

// WriteReaderInRoot atomically writes the contents of r to name, a path
// relative to root, confined to root's tree (see WriteFileInRoot). If r
// implements io.WriterTo it is used for efficient copying, so cancellation
// is coarse on that path. File mode: see WithMode. A nil root returns
// ErrUnsafePath and a nil r ErrInvalidArgument.
func WriteReaderInRoot(ctx context.Context, root *os.Root, name string, r io.Reader, opts ...WriteOption) (Result, error) {
	if root == nil {
		return Result{}, fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	if r == nil {
		return Result{}, fmt.Errorf("%w: nil reader", ErrInvalidArgument)
	}
	c := buildRootWriteCfg(opts)
	return writeAtomicInRoot(ctx, root, name, c, copyReader(ctx, r, c.maxBytes))
}

// NewPendingFileInRoot is NewPendingFile for name, a path relative to root,
// with WriteFileInRoot's confinement; the lifecycle is identical. File mode:
// see WithMode. The caller owns root and must keep it open for the
// PendingFile's lifetime; a caller-provided root is never closed.
// Result.Path is root's directory joined with the cleaned relative name. A
// nil root returns ErrUnsafePath.
func NewPendingFileInRoot(ctx context.Context, root *os.Root, name string, opts ...WriteOption) (*PendingFile, error) {
	return newPendingFromRoot(ctx, root, name, false, buildRootWriteCfg(opts))
}
