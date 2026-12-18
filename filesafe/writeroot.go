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

// createTempInRoot creates an exclusive temp in dir (relative to root),
// retrying a name collision as os.CreateTemp does; a failure, an escaping dir
// included, is tempErr's PhaseTempCreate WriteError naming dest. Under
// WithMode the temp is created 0o600, its owner checked and owner-only access
// attempted before any data goes in (enforcePrivateTemp); staged is its reach
// then. Under WithDataMode it is created and chmod'ed at the mode, unproved;
// without either, 0o666 like os.Create. A staging failure removes the temp;
// leaked is its name when that removal failed.
func createTempInRoot(root *os.Root, dir, dest string, c *cfg) (f *os.File, name string, staged *Reach, leaked string, err error) {
	perm := os.FileMode(0o666)
	switch {
	case c.dataMode:
		perm = c.mode
	case c.modeSet:
		perm = 0o600
	}
	for try := 0; ; try++ {
		name = filepath.Join(dir, randomTempName())
		f, err = root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, perm)
		if err == nil {
			staged, err = stageTempMode(f, dest, c)
			if err != nil {
				f.Close()
				if rmErr := root.Remove(name); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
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

// checkWriteTargetInRoot refuses a target an atomic write must not replace:
// a symlink (ErrSymlinkTarget, the rename would replace the link), anything
// else not regular (ErrNotRegular, since rename(2) replaces a FIFO, socket or
// device node), and a target refuseReadOnlyTarget refuses. A missing target
// is fine. It is a check-then-act: rename(2) has no "only if regular" mode.
func checkWriteTargetInRoot(root *os.Root, name string) error {
	fi, err := root.Lstat(name)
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

// fsyncRootDir fsyncs a directory inside root so a prior rename survives a
// crash. It is a package var so tests can inject a failure.
var fsyncRootDir = func(root *os.Root, dir string) error {
	d, err := openDirInRoot(root, dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// mkdirAllInRoot creates dir and every missing ancestor inside root at mode,
// enforcing the mode on each it creates when enforce, and fsyncing its parent
// (syncCreatedDirParent), which os.Root.MkdirAll would not: an entry never
// fsynced into its parent can vanish in a crash. Pre-existing directories are
// left as found, their parents synced too when syncExisting; durable is false
// when such a sync failed. A level whose mode is refused is named base joined
// with it: "" inside the caller's root, keeping it root-relative, or an
// absolute path's existing ancestor, keeping it a prefix of that path.
func mkdirAllInRoot(root *os.Root, base, dir string, mode os.FileMode, enforce, syncExisting bool, c *cfg) (durable bool, err error) {
	if dir == "." {
		return true, nil
	}
	durable = true
	prefix := ""
	for component := range strings.SplitSeq(dir, string(filepath.Separator)) {
		prefix = filepath.Join(prefix, component)
		created, levelErr := mkdirLevelInRoot(root, base, prefix, mode, enforce)
		if levelErr != nil {
			return false, levelErr
		}
		if !created && !syncExisting {
			continue
		}
		if syncErr := syncCreatedDirParent(root, filepath.Dir(prefix)); syncErr != nil {
			c.logger.Warn("filesafe: fsync of a created directory's parent failed; write is not durable",
				c.nameArgs("dir", prefix, "reason", osreason.Reason(syncErr))...)
			durable = false
		}
	}
	return durable, nil
}

// mkdirLevelInRoot creates one level of the chain inside root and reports
// whether THIS call created it, which licenses the mode enforcement (when
// enforce) and the parent fsync. A level that already exists as a directory
// is left untouched. prefix is a level this package derived from the
// caller's name, so every failure's cause is reduced.
func mkdirLevelInRoot(root *os.Root, base, prefix string, mode os.FileMode, enforce bool) (created bool, err error) {
	mkErr := ReduceOSError(root.Mkdir(prefix, mode))
	switch {
	case mkErr == nil:
		if !enforce {
			return true, nil
		}
		if enfErr := enforceDirMode(root, prefix, filepath.Join(base, prefix), mode); enfErr != nil {
			return false, enfErr
		}
		return true, nil
	case errors.Is(mkErr, fs.ErrExist):
		fi, statErr := root.Stat(prefix)
		if statErr != nil {
			return false, mkErr
		}
		if !fi.IsDir() {
			return false, syscall.ENOTDIR
		}
		return false, nil
	default:
		return false, mkErr
	}
}

// Test hooks: levelCreatedHook runs in enforceDirMode between the created
// level's Lstat and its open, removeCreatedHook in removeCreatedDir between
// the entry's match and its removal.
var levelCreatedHook, removeCreatedHook func()

// removeCreatedDir removes the directory this call created at name inside
// root, as want saw it, after its open, mode or verdict was refused: left in
// place it would pass the next call as pre-existing. Through name's parent
// opened as its own root, it removes only the entry that is want, compared by
// device and inode, and as a directory only where the platform allows it
// (removeDirAt). An entry a racing writer put in its place before the compare
// stays, and one it filled fails the removal; that failure's reduced cause
// joins refused.
func removeCreatedDir(root *os.Root, name string, want os.FileInfo, refused error) error {
	parent, base := root, filepath.Base(name)
	if dir := filepath.Dir(name); dir != "." {
		var err error
		if parent, err = root.OpenRoot(childDirOpenName(dir)); err != nil {
			return refused
		}
		defer parent.Close()
	}
	if now, err := parent.Lstat(base); err != nil || !os.SameFile(want, now) {
		return refused
	}
	if removeCreatedHook != nil {
		removeCreatedHook()
	}
	if rmErr := removeDirAt(parent, base); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
		return errors.Join(refused, ReduceOSError(rmErr))
	}
	return refused
}

// enforceDirMode proves the filesystem stored mode on dir, a level this call
// just created inside root, naming a refusal name. The level is identified by
// an Lstat right after the Mkdir: an open that finds another object is
// ErrRaced and changes nothing, and a level whose open or proof failed is
// removed again (removeCreatedDir).
func enforceDirMode(root *os.Root, dir, name string, mode os.FileMode) error {
	made, err := root.Lstat(dir)
	switch {
	case err != nil:
		return ReduceOSError(err)
	case !made.IsDir():
		return levelRaced(name)
	}
	if levelCreatedHook != nil {
		levelCreatedHook()
	}
	d, err := openDirInRoot(root, dir)
	if err != nil {
		return removeCreatedDir(root, dir, made, ReduceOSError(err))
	}
	defer d.Close()
	fi, err := d.Stat()
	switch {
	case err != nil:
		return removeCreatedDir(root, dir, made, ReduceOSError(err))
	case !os.SameFile(made, fi):
		return levelRaced(name)
	}
	if _, err = enforceMode(d, mode, name); err != nil {
		return removeCreatedDir(root, dir, made, err)
	}
	return nil
}

func levelRaced(name string) error {
	return &NameError{name: new(name), Class: ErrRaced, Detail: "the created level changed before its mode was proved"}
}

// removeTempInRoot deletes a temp file best-effort, logging at Debug when
// removal fails for a reason other than the file already being gone.
func removeTempInRoot(root *os.Root, tmpName string, logger *slog.Logger) {
	if rmErr := root.Remove(tmpName); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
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
	// name is the cleaned final name, relative to root.
	name string
	// dest is the destination path a failure reports (WriteError.Name) and a
	// published write returns as Result.Path: destName's value.
	dest string
	// dir is name's parent inside root, the commit-side dir-fsync target.
	dir string
	// tmpName is the temp file's name, relative to root.
	tmpName string
	// dirSyncFailed records that a directory this write CREATED could not
	// be fsynced into its own parent.
	dirSyncFailed bool
}

// openTempForRoot runs the pre-barrier preamble for every write: validate
// the relative name, honor ctx, refuse a target already occupied by
// something a write must not replace, optionally create the parent
// directory chain, and create the temp file inside root. The guard sequence
// (nil-root -> validateRootEntry -> writeOptionsErr -> ctx ->
// checkWriteTargetInRoot -> mkdir -> createTempInRoot) must not be
// reordered.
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
	if tgtErr := checkWriteTargetInRoot(root, cleanName); tgtErr != nil {
		return stagedTemp{}, tgtErr
	}
	dir := filepath.Dir(cleanName)
	dirSyncFailed := false
	if mode, enforce, create := c.parentDirs(); create {
		durable, mkErr := mkdirAllInRoot(root, "", dir, mode, enforce, false, c)
		if mkErr != nil {
			return stagedTemp{}, &NameError{name: new(dir), Detail: "create parent directory", cause: holdCause(mkErr)}
		}
		dirSyncFailed = !durable
	}
	dest := destName(root, cleanName)
	tmp, tmpName, staged, _, err := createTempInRoot(root, dir, dest, c)
	if err != nil {
		return stagedTemp{}, err
	}
	return stagedTemp{
		file:          tmp,
		name:          cleanName,
		dest:          dest,
		dir:           dir,
		tmpName:       tmpName,
		staged:        staged,
		dirSyncFailed: dirSyncFailed,
	}, nil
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
// *os.Root, so a symlink or ".." component can never cause a write outside
// root's tree.
func writeAtomicInRoot(ctx context.Context, root *os.Root, name string, c *cfg, writeData func(*os.File) error) (Result, error) {
	st, err := openTempForRoot(ctx, root, name, c)
	if err != nil {
		return Result{}, err
	}
	committed := false
	defer func() {
		if !committed {
			removeTempInRoot(root, st.tmpName, c.logger)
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
	durable, cErr := commitTempInRoot(ctx, root, st.file, st.tmpName, st.name, st.dir, c)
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
// WithMode. A nil error means the data is at name; check Result.Durable for
// crash durability. Result.Path is root's directory joined with the cleaned
// relative name. A nil root returns ErrUnsafePath.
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
