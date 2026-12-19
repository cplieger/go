package filesafe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/cplieger/go/filesafe/internal/osreason"
)

// Result reports the outcome of an atomic write that reached its final path.
type Result struct {
	// Reach is the published file's reach, as CheckDataFile reports it, read
	// from the staged file before the rename. It is set only under WithMode
	// or WithDataMode, where nil means the owner alone can reach the file;
	// without either it is always nil.
	Reach *Reach
	// Path is the cleaned final path the data was written to. It is
	// absolute for the package-level write functions; for the *InRoot
	// functions it is root.Name() joined with the cleaned relative name.
	Path string
	// Durable reports whether the write is guaranteed to survive a crash:
	// true only when the file, its directory, and every directory this
	// write created were flushed, and on the absolute-path writes also
	// every level a racing writer created after the write found it missing
	// (docs/durability.md, per platform). False means the data
	// is present at Path but may not survive an immediate power loss, and
	// the cause is logged.
	Durable bool
}

// openParentRoot validates and cleans path, refuses unsupported mode
// options, honors ctx, optionally creates the parent directory chain, and
// opens the parent as an *os.Root the caller must close. An OpenRoot failure
// is a PhaseTempCreate WriteError whose cause is reduced: the parent is a
// name this package derived from path. dirSyncFailed reports that a created
// directory could not be fsynced into its parent (see mkdirAllInRoot).
func openParentRoot(ctx context.Context, path string, c *cfg) (root *os.Root, base string, dirSyncFailed bool, err error) {
	cleanPath, err := validateAbsClean(path)
	if err != nil {
		return nil, "", false, err
	}
	if modeErr := c.writeOptionsErr(); modeErr != nil {
		return nil, "", false, modeErr
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, "", false, fmt.Errorf("filesafe: %w", ctxErr)
	}
	dir := filepath.Dir(cleanPath)
	if mode, enforce, create := c.parentDirs(); create {
		made, failed, mkErr := mkdirAllAbs(dir, mode, enforce, c)
		if mkErr != nil {
			return nil, "", false, &NameError{name: new(dir), Detail: "create parent directory", cause: holdCause(mkErr)}
		}
		root, dirSyncFailed = made, failed
	}
	if root == nil {
		if root, err = os.OpenRoot(dirOpenName(dir)); err != nil {
			return nil, "", false, tempErr(PhaseTempCreate, cleanPath, err)
		}
	}
	return root, filepath.Base(cleanPath), dirSyncFailed, nil
}

// mkdirAllAbs creates the directory dir and every missing ancestor at mode
// (proved on each when enforce) below the deepest existing ancestor, opened
// once as a root, so a missing level a racing writer plants as an escaping
// symlink is refused rather than followed, and returns dir opened as a root,
// or nil when dir already existed (mkdirAllInRoot). dirSyncFailed is
// mkdirBelow's durable, inverted. Every level is a name this package derived,
// so every failure's cause is reduced.
func mkdirAllAbs(dir string, mode os.FileMode, enforce bool, c *cfg) (made *os.Root, dirSyncFailed bool, err error) {
	base, rel, err := deepestExistingDir(dir, os.Stat)
	if err != nil {
		return nil, false, ReduceOSError(err)
	}
	if rel == "." {
		return nil, false, nil
	}
	cur, err := os.OpenRoot(dirOpenName(base))
	if err != nil {
		return nil, false, ReduceOSError(err)
	}
	made, durable, err := mkdirBelow(cur, base, rel, mode, enforce, c)
	return made, !durable, err
}

// deepestExistingDir splits the cleaned dir into the deepest ancestor that
// stat finds and the relative remainder still to be created (rel is "." when
// dir exists). A non-directory on the way up is ENOTDIR, as os.MkdirAll
// gives. stat is os.Stat for an absolute dir, the family's one ambient
// resolution, or a root's Stat for a name inside it, which ends at "."; it is
// read-only, and everything after it runs through a root.
func deepestExistingDir(dir string, stat func(string) (fs.FileInfo, error)) (base, rel string, err error) {
	rel = "."
	for cur := dir; ; {
		fi, statErr := stat(cur)
		if statErr == nil {
			if !fi.IsDir() {
				return "", "", syscall.ENOTDIR
			}
			return cur, rel, nil
		}
		if !errors.Is(statErr, fs.ErrNotExist) {
			return "", "", statErr
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", "", statErr
		}
		if rel == "." {
			rel = filepath.Base(cur)
		} else {
			rel = filepath.Join(filepath.Base(cur), rel)
		}
		cur = parent
	}
}

// finalizeTempFile runs the temp-side barrier on a staged temp: check a
// WithMaxBytes cap against the fstat size (so bytes staged outside the
// streaming interfaces cannot publish), set WithMode's or WithDataMode's mode
// (read back as the reach it returns) when given, fsync, then
// closeTempBeforeRename. On an error it closes the file; the caller removes
// the temp. dest is the destination every failure reports (WriteError.Name),
// and every operating-system cause, which names the temp, is reduced.
func finalizeTempFile(ctx context.Context, tmp *os.File, dest string, c *cfg) (*Reach, error) {
	if err := ctx.Err(); err != nil {
		tmp.Close()
		return nil, fmt.Errorf("filesafe: %w", err)
	}
	if c.maxBytes > 0 {
		fi, err := tmp.Stat()
		if err != nil {
			tmp.Close()
			return nil, derivedErr(dest, "stat the staged file for the WithMaxBytes check", err)
		}
		if fi.Size() > c.maxBytes {
			tmp.Close()
			return nil, &FileTooLargeError{Size: fi.Size(), Limit: c.maxBytes}
		}
	}
	reach, modeErr := finalTempMode(tmp, dest, c)
	if modeErr != nil {
		tmp.Close()
		return nil, modeErr
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return nil, tempErr(PhaseTempSync, dest, err)
	}
	if err := ctx.Err(); err != nil {
		tmp.Close()
		return nil, fmt.Errorf("filesafe: %w", err)
	}
	if err := closeTempBeforeRename(tmp, dest); err != nil {
		return nil, err
	}
	return reach, nil
}

// finalTempMode sets a mode option's final mode on the staged temp and reads
// back the reach it leaves; a mode the filesystem did not store is
// ReachUnproven, not an error.
func finalTempMode(tmp *os.File, dest string, c *cfg) (*Reach, error) {
	if !c.modeSet {
		return nil, nil
	}
	stored, err := setDataMode(tmp, c.mode, dest)
	if err != nil {
		return nil, tempErr(PhaseTempChmod, dest, err)
	}
	reach, err := stagedReach(tmp, stored)
	if err != nil {
		return nil, derivedErr(dest, "stat the staged file for its reach", err)
	}
	return reach, nil
}

// warnPrivateFile warns only for WithMode: the other write modes leave their
// reach to the caller.
func (c *cfg) warnPrivateFile(reach *Reach) {
	if c.modeSet && !c.dataMode {
		warnPrivate(c.logger, "file", reach)
	}
}

// writeAtomic adapts an absolute-path write onto the root-confined engine:
// open the parent directory as an *os.Root, then run writeAtomicInRoot on
// the base name.
func writeAtomic(ctx context.Context, path string, c *cfg, writeData func(*os.File) error) (Result, error) {
	root, base, dirSyncFailed, err := openParentRoot(ctx, path, c)
	if err != nil {
		return Result{}, err
	}
	defer root.Close()
	res, err := writeAtomicInRoot(ctx, root, base, c, writeData)
	if err != nil {
		return Result{}, err
	}
	res.Durable = res.Durable && !dirSyncFailed
	return res, nil
}

// WriteFile atomically writes data to path. File mode: see WithMode. A nil
// error means the data is at path; check Result.Durable for crash
// durability.
func WriteFile(ctx context.Context, path string, data []byte, opts ...WriteOption) (Result, error) {
	c := buildWriteCfg(opts)
	if err := checkWriteCap(int64(len(data)), c.maxBytes); err != nil {
		return Result{}, err
	}
	return writeAtomic(ctx, path, c, writeBytes(data))
}

// checkWriteCap enforces WithMaxBytes for the whole-buffer entry points, so
// an over-cap write is rejected before any temp file is created.
func checkWriteCap(size, maxBytes int64) error {
	if maxBytes > 0 && size > maxBytes {
		return &FileTooLargeError{Size: size, Limit: maxBytes}
	}
	return nil
}

func writeBytes(data []byte) func(*os.File) error {
	return func(tmp *os.File) error {
		_, err := stagedWriter{tmp}.Write(data)
		return err
	}
}

// stagedWriter writes to the staged temp, reducing a write's failure, whose
// path error names the temp, where it arises, so the reader a write copies
// from keeps its own error's identity.
type stagedWriter struct{ f *os.File }

func (w stagedWriter) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	return n, ReduceOSError(err)
}

// capWriter enforces a byte cap on writes to w. A write that would cross the
// cap is rejected whole with an error matching ErrFileTooLarge, so a staged
// temp never holds an over-cap prefix.
type capWriter struct {
	w       io.Writer
	limit   int64
	written int64
}

func (cw *capWriter) Write(p []byte) (int, error) {
	if cw.written+int64(len(p)) > cw.limit {
		return 0, &FileTooLargeError{Size: cw.written + int64(len(p)), Limit: cw.limit}
	}
	n, err := cw.w.Write(p)
	cw.written += int64(n)
	return n, err
}

// readerCtx wraps an io.Reader so each Read observes ctx cancellation.
// Sources implementing io.WriterTo bypass Read; WriteReader wraps the
// destination with writerCtx to cover that path.
type readerCtx struct {
	ctx context.Context
	r   io.Reader
}

func (rc readerCtx) Read(p []byte) (int, error) {
	if err := rc.ctx.Err(); err != nil {
		return 0, err
	}
	return rc.r.Read(p)
}

// writerCtx wraps an io.Writer so each Write observes ctx cancellation. A
// single-shot WriterTo source that issues one Write still cannot be
// interrupted mid-write.
type writerCtx struct {
	ctx context.Context
	w   io.Writer
}

func (wc writerCtx) Write(p []byte) (int, error) {
	if err := wc.ctx.Err(); err != nil {
		return 0, err
	}
	return wc.w.Write(p)
}

// WriteReader atomically writes the contents of r to path. File mode: see
// WithMode. An io.WriterTo r is used for efficient copying, so cancellation
// is coarse on that path (per chunk, or after a single-shot copy); ctx is
// still honored at the barrier, so a cancelled write leaves no partial target.
// A nil r returns ErrInvalidArgument.
func WriteReader(ctx context.Context, path string, r io.Reader, opts ...WriteOption) (Result, error) {
	if r == nil {
		return Result{}, fmt.Errorf("%w: nil reader", ErrInvalidArgument)
	}
	c := buildWriteCfg(opts)
	return writeAtomic(ctx, path, c, copyReader(ctx, r, c.maxBytes))
}

// copyReader returns a writeData closure that streams r into the temp file
// with per-chunk ctx observation, capping content at maxBytes when positive:
// a crossing chunk is rejected whole with an error matching ErrFileTooLarge.
func copyReader(ctx context.Context, r io.Reader, maxBytes int64) func(*os.File) error {
	return func(tmp *os.File) error {
		dst := io.Writer(stagedWriter{tmp})
		if maxBytes > 0 {
			dst = &capWriter{w: dst, limit: maxBytes}
		}
		if wt, ok := r.(io.WriterTo); ok {
			_, err := wt.WriteTo(writerCtx{ctx: ctx, w: dst})
			return err
		}
		_, err := io.Copy(dst, readerCtx{ctx: ctx, r: r})
		return err
	}
}

// pendingState tracks a PendingFile's terminal lifecycle. A single bool
// could not distinguish a committed file from a cleaned-up one, letting a
// Commit after Cleanup replay a zero-value Result with a nil error. See
// ErrAborted.
type pendingState uint8

const (
	_                    pendingState = iota // zero value, the open state: must stay first
	pendingCommitted                         // Commit was attempted; result/err are cached
	pendingCleaned                           // Cleanup removed the temp; Commit now fails
	pendingCleanupFailed                     // Cleanup closed the temp but removal failed; Commit still fails and Cleanup retries removal
)

// PendingFile is a temp file open for writing, destined to atomically
// replace a target on Commit. It embeds *os.File; Name reports the temp's
// path, so the staged file can be checked before Commit. Write, WriteString
// and ReadFrom enforce WithMaxBytes and count BytesWritten; other writes
// through the embedded file escape the count but not the cap, which Commit
// re-checks. NewPendingFile owns the root it opens and closes it at Commit or
// a successful Cleanup. Close is Cleanup, so a deferred Close aborts an
// uncommitted write instead of leaking its temp. A PendingFile is not safe for
// concurrent use. Create one with NewPendingFile or NewPendingFileInRoot; the
// zero value is not usable.
type PendingFile struct {
	*os.File
	cfg     *cfg
	root    *os.Root // the final name's parent, which every step goes through
	err     error
	path    string // Result.Path value: the caller's root's Name() joined with the final name
	name    string // final name, relative to the caller's root
	tmpName string // temp name, relative to the caller's root
	staged  *Reach // the staging reach WithMode warned about
	result  Result
	limit   int64 // WithMaxBytes cap; <= 0 means uncapped
	written int64 // bytes staged under the append-stream model; see BytesWritten
	ownRoot bool  // this package opened root and must close it at a terminal state
	// dirSyncFailed records that a directory this write CREATED could not be
	// fsynced into its own parent, so Commit reports Durable=false even when
	// the commit-side directory fsync succeeds. See mkdirAllInRoot.
	dirSyncFailed bool
	state         pendingState
}

// newPendingFromRoot creates the staged temp inside root via the engine
// preamble and assembles the PendingFile, which keeps the preamble's handle
// on the final name's parent. ownRoot records that the caller opened root for
// this PendingFile, which is then root itself (the absolute-path family's
// parent), so the PendingFile closes it when it reaches a terminal state.
func newPendingFromRoot(ctx context.Context, root *os.Root, name string, ownRoot bool, c *cfg) (*PendingFile, error) {
	st, err := openTempForRoot(ctx, root, name, c)
	if err != nil {
		return nil, err
	}
	c.warnPrivateFile(st.staged)
	return &PendingFile{
		File:          st.file,
		cfg:           c,
		root:          st.parent,
		path:          st.dest,
		name:          st.name,
		tmpName:       st.tmpName,
		staged:        st.staged,
		limit:         c.maxBytes,
		ownRoot:       st.ownParent || ownRoot,
		dirSyncFailed: st.dirSyncFailed,
	}, nil
}

// NewPendingFile creates a temp file destined to atomically replace path.
// Write to it, then call Commit to finalize or Cleanup to abort. File mode:
// see WithMode. ctx is checked before the temp is created.
func NewPendingFile(ctx context.Context, path string, opts ...WriteOption) (*PendingFile, error) {
	c := buildWriteCfg(opts)
	root, base, dirSyncFailed, err := openParentRoot(ctx, path, c)
	if err != nil {
		return nil, err
	}
	pf, err := newPendingFromRoot(ctx, root, base, true, c)
	if err != nil {
		root.Close()
		return nil, err
	}
	// The mkdir ran before this PendingFile's own root existed, so its
	// durability verdict is folded in here.
	pf.dirSyncFailed = pf.dirSyncFailed || dirSyncFailed
	return pf, nil
}

// checkCap rejects a write of n more bytes when it would cross the
// WithMaxBytes cap, before any byte lands.
func (p *PendingFile) checkCap(n int) error {
	if p.limit > 0 && p.written+int64(n) > p.limit {
		return &FileTooLargeError{Size: p.written + int64(n), Limit: p.limit}
	}
	return nil
}

// Write stages p, enforcing the WithMaxBytes cap when one is set: a write
// that would cross the cap is rejected whole with an error matching
// ErrFileTooLarge. Accepted bytes advance BytesWritten.
func (p *PendingFile) Write(b []byte) (int, error) {
	if err := p.checkCap(len(b)); err != nil {
		return 0, err
	}
	n, err := p.File.Write(b)
	p.written += int64(n)
	return n, derivedErr(p.path, "write the staged file", err)
}

// WriteString applies the same WithMaxBytes cap and byte accounting as
// Write (the embedded *os.File's own WriteString would bypass both).
func (p *PendingFile) WriteString(s string) (int, error) {
	if err := p.checkCap(len(s)); err != nil {
		return 0, err
	}
	n, err := p.File.WriteString(s)
	p.written += int64(n)
	return n, derivedErr(p.path, "write the staged file", err)
}

// ReadFrom streams r into the staged temp. With a WithMaxBytes cap set it
// routes every chunk through Write. Uncapped, an *os.File or an r with no
// WriteTo goes to the embedded *os.File's ReadFrom, keeping the OS copy fast
// paths, whose failure is one error, reduced when it names the temp; an r
// whose own WriteTo could wrap the temp's failure writes through stagedWriter,
// which reduces it where it arises, so r's error keeps its identity.
func (p *PendingFile) ReadFrom(r io.Reader) (int64, error) {
	if p.limit > 0 {
		// The anonymous struct hides this method from io.Copy, forcing the
		// generic loop through the capped Write.
		n, err := io.Copy(struct{ io.Writer }{p}, r)
		return n, nameOSErr(p.path, "stage the reader's data", err)
	}
	var (
		n   int64
		err error
	)
	_, isFile := r.(*os.File)
	if _, wraps := r.(io.WriterTo); wraps && !isFile {
		n, err = io.Copy(stagedWriter{p.File}, r)
	} else {
		n, err = p.File.ReadFrom(r)
		if pe, isTemp := err.(*fs.PathError); isTemp && pe != nil && pe.Path == p.File.Name() { //nolint:errorlint // the fast path returns its own *fs.PathError unwrapped
			err = ReduceOSError(err)
		}
	}
	p.written += n
	return n, nameOSErr(p.path, "stage the reader's data", err)
}

// Truncate resizes the staged temp and re-syncs the byte accounting to the
// new size. Growing the file beyond a WithMaxBytes cap is rejected with an
// error matching ErrFileTooLarge.
func (p *PendingFile) Truncate(size int64) error {
	if p.limit > 0 && size > p.limit {
		return &FileTooLargeError{Size: size, Limit: p.limit}
	}
	if err := p.File.Truncate(size); err != nil {
		return derivedErr(p.path, "truncate the staged file", err)
	}
	p.written = size
	return nil
}

// BytesWritten reports the staged file's size under the append-stream
// model: bytes accepted through Write, WriteString, and ReadFrom, re-synced
// by Truncate. Operations on the embedded *os.File that step outside the
// stream model are not tracked; a WithMaxBytes cap still catches them at
// Commit, which verifies the staged file's actual size.
func (p *PendingFile) BytesWritten() int64 { return p.written }

// Name reports the temp file's path, cleaned, so a root opened through
// OpenParentInRoot, whose own Name keeps a "/." the open added, does not
// carry it into the temp's path. The path is cleaned lexically
// (filepath.Clean), as Result.Path is joined, so a root opened through a
// symlink followed by ".." is named as written, not as resolved.
func (p *PendingFile) Name() string { return filepath.Clean(p.File.Name()) }

// closeOwnedRoot closes the parent-directory root when this package opened
// it (NewPendingFile, or a nested name's parent). Idempotent. A
// caller-provided root (NewPendingFileInRoot) is never closed.
func (p *PendingFile) closeOwnedRoot() {
	if !p.ownRoot {
		return
	}
	p.ownRoot = false
	p.root.Close()
}

// Commit runs the durability barrier (WithMaxBytes size check, WithMode or
// WithDataMode, fsync) and publishes the temp at the target as WriteFile does.
// It is idempotent; after Cleanup it returns ErrAborted, and after it Cleanup
// is a no-op. A ctx cancelled before the rename aborts and removes the temp;
// on Windows it also ends the retry of a busy target with ErrFileBusy.
func (p *PendingFile) Commit(ctx context.Context) (Result, error) {
	switch p.state {
	case pendingCommitted:
		return p.result, p.err
	case pendingCleaned, pendingCleanupFailed:
		return Result{}, ErrAborted
	}
	p.state = pendingCommitted
	p.result, p.err = p.commit(ctx)
	p.closeOwnedRoot()
	return p.result, p.err
}

func (p *PendingFile) commit(ctx context.Context) (Result, error) {
	committed := false
	defer func() {
		if !committed {
			removeTempInRoot(p.root, p.tmpName, p.cfg.logger)
		}
	}()
	reach, fErr := finalizeTempFile(ctx, p.File, p.path, p.cfg)
	if fErr != nil {
		return Result{}, fErr
	}
	committed = true
	durable, cErr := commitTempInRoot(ctx, p.root, p.File, p.tmpName, p.name, p.path, p.cfg)
	// A PhaseRename error can come after the rename took effect, so a reach
	// other than the staging one is warned either way, as writeAtomicInRoot does.
	if !sameReach(reach, p.staged) {
		p.cfg.warnPrivateFile(reach)
	}
	if cErr != nil {
		return Result{}, cErr
	}
	return Result{Path: p.path, Reach: reach, Durable: durable && !p.dirSyncFailed}, nil
}

// Close aborts the pending write exactly as Cleanup does and returns
// Cleanup's error, so a habitual defer p.Close() never leaks the temp or the
// root NewPendingFile opened; after Commit it does nothing. It replaces the
// embedded file's Close: p.File.Close drops only the descriptor, and a Commit
// after it fails.
func (p *PendingFile) Close() error { return p.Cleanup() }

// cleanupDetail is Cleanup's own word for a removal it could not finish.
const cleanupDetail = "remove the staged file"

// Cleanup closes and removes the temp file, aborting the pending write. It
// is a no-op once Commit has been called. After a successful Cleanup, a
// subsequent Commit returns ErrAborted.
//
// If the temp removal fails for a reason other than the file already being
// gone, Cleanup returns that error WITHOUT marking the write cleaned, so a
// later Cleanup retries the removal. Safe to defer immediately after
// NewPendingFile.
func (p *PendingFile) Cleanup() error {
	switch p.state {
	case pendingCommitted, pendingCleaned:
		return nil
	case pendingCleanupFailed:
		if err := p.root.Remove(filepath.Base(p.tmpName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return derivedErr(p.path, cleanupDetail, err)
		}
		p.state = pendingCleaned
		p.closeOwnedRoot()
		return nil
	}
	if clErr := p.File.Close(); clErr != nil {
		p.cfg.logger.Debug("filesafe: pending file close during cleanup failed",
			"path", p.tmpName, "reason", osreason.Reason(clErr))
	}
	if err := p.root.Remove(filepath.Base(p.tmpName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		p.state = pendingCleanupFailed
		return derivedErr(p.path, cleanupDetail, err)
	}
	p.state = pendingCleaned
	p.closeOwnedRoot()
	return nil
}
