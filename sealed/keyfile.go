package sealed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/cplieger/go/filesafe"
)

// maxKeyFileLen bounds a key file read: a two-key file is 227 bytes.
const maxKeyFileLen = 512

// lockSuffix names the lock file beside a key file, whose lease the
// KeyFile holds. The key file itself cannot carry it: each write renames a
// new file into its place, which leaves a lock on the replaced inode.
const lockSuffix = ".lock"

// recordSuffix names the write record beside a key file: the key ids of
// each file a write may have left at the path while no verdict proved it
// durable, so the next holder of the lease publishes that file again before
// it serves its keys.
const recordSuffix = ".pending"

// errClosed is the cause Close gives a waiting Create's lease wait and the
// answer of every write once Close began, so context.Cause tells Close
// apart from the caller's own deadline.
var errClosed = fmt.Errorf("sealed: %w", fs.ErrClosed)

// errNoPath is every write's answer on the zero KeyFile.
var errNoPath = fmt.Errorf("sealed: key file path: %w", filesafe.ErrEmptyPath)

// errOtherDir is why a key path that now names another directory than the
// one its KeyFile opened is ErrKeyFileChanged.
var errOtherDir = errors.New("not the key directory this KeyFile opened")

// The seams over filesafe, so a test reaches answers an unprivileged
// process cannot make: another user's lock file or unreadable key file, a
// mode the filesystem did not store, a removed file or directory between
// two steps, a write not durable or held while Close runs, a failed parent
// sync, lookup or open.
var (
	acquireLease      = filesafe.AcquireLease
	checkPrivateDir   = filesafe.CheckPrivateDir
	ensurePrivateDir  = filesafe.EnsurePrivateDir
	leaseCovers       = (*filesafe.Lease).Covers
	openRegularInRoot = filesafe.OpenRegularInRootNoFollow
	writeFileInRoot   = filesafe.WriteFileInRoot
)

// refusals are filesafe's verdicts that another user could read or replace
// what a path names, which this package answers as ErrUnsafeKeyFile.
var refusals = [...]error{
	filesafe.ErrSymlinkTarget, filesafe.ErrNotRegular, filesafe.ErrNotDirectory,
	filesafe.ErrNotOwned, filesafe.ErrModeTooOpen,
}

// KeyFile is the key file at one path: a current key and, between Rotate
// and Retire, the previous one. Build one with OpenKeyFile and share the
// pointer; go vet reports a copy of the value. While it holds a key, or a
// file it wrote and could not install (ErrNotDurable), it holds the file's
// lease, so its writes run in the process serving the file. Its methods are
// safe for concurrent use. The zero KeyFile has no path: its Sealer holds
// no key, its writes fail with filesafe.ErrEmptyPath, and its Close answers
// nil.
type KeyFile struct {
	_    noCopy
	st   *fileState
	path string
}

// fileState is a KeyFile's state behind one pointer, so a copy of the
// KeyFile still shares one lease, one record and one set of locks.
type fileState struct {
	src *keySource
	// root is the key directory, opened while the lease is held. Every
	// step after the lease reads and writes through it, so a path whose
	// directory changed never reaches another directory's key file.
	root *os.Root
	// closing is closed by the first Close, under closeMu.
	closing chan struct{}
	// stopWait ends the lease wait of a running Create; set under closeMu.
	stopWait context.CancelCauseFunc
	// rec names the files the KeyFile wrote and did not install. It is
	// valid only while the lease that covered those writes is held: no
	// other KeyFile can have sealed under them, so a retry may write over
	// them. dropLease clears it, so a lease taken later starts with none.
	rec pendingWrite
	// mu serializes the writes and Close; it is taken before closeMu.
	mu      sync.Mutex
	closeMu sync.Mutex
}

// noCopy makes go vet's copylocks check report a copied KeyFile, as it
// does for sync.WaitGroup.
type noCopy struct{}

func (*noCopy) Lock()   {}
func (*noCopy) Unlock() {}

// OpenKeyFile reads the key file at path, an absolute path. Where no file
// is, it creates nothing and returns a KeyFile holding no key. Otherwise it
// takes the lease on path+".lock", creating that empty file if needed and
// waiting until ctx ends (ErrKeyFileInUse), refuses a file another user
// could read or replace (ErrUnsafeKeyFile) or this release does not read
// (ErrKeyFileFormat), and writes again a file its write record names
// (ErrNotDurable until that write is durable). On any error a caller that
// keeps running hands its stores a nil *Sealer, which holds no key.
func OpenKeyFile(ctx context.Context, path string) (*KeyFile, error) {
	if err := filesafe.ValidatePath(path); err != nil {
		return nil, fmt.Errorf("sealed: key file path: %w", err)
	}
	path = filepath.Clean(path)
	if platformRefusal != "" {
		return nil, unsupportedErr(path)
	}
	st := &fileState{src: &keySource{}, closing: make(chan struct{})}
	if err := st.open(ctx, path); err != nil {
		return nil, err
	}
	return &KeyFile{path: path, st: st}, nil
}

// open is OpenKeyFile's sequence after the platform check. It leaves st
// keyless, with no lease, where nothing is at path, or nothing is there by
// the step that looks: a keyless KeyFile never holds the lease.
func (st *fileState) open(ctx context.Context, path string) error {
	if _, err := os.Lstat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return lstatErr(path, err)
	}
	dir := filepath.Dir(path)
	if err := checkPrivateDir(dir); err != nil {
		return unlessGone(path, err, pathErr(path, err))
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return unlessGone(path, err, pathErr(dir, err))
	}
	lockPath := path + lockSuffix
	lease, err := acquireLease(ctx, lockPath)
	if err != nil {
		_ = root.Close()
		return unlessGone(path, err, leaseErr(lockPath, err))
	}
	r, err := openRing(ctx, root, path)
	if err != nil || r == nil {
		releaseLease(lease)
		_ = root.Close()
		return err
	}
	st.root, st.src.lease = root, lease
	st.src.ring.Store(r)
	return nil
}

// openRing is open's steps under the lease: the key directory checked
// again, since a lease wait has no bound, then the key file read and its
// write record settled. A nil ring with no error is a key file gone.
func openRing(ctx context.Context, root *os.Root, path string) (*ring, error) {
	dir := filepath.Dir(path)
	if err := checkPrivateDir(dir); err != nil {
		return nil, unlessGone(path, err, pathErr(path, err))
	}
	if err := checkPinned(root, dir); err != nil {
		return nil, unlessGone(path, err, err)
	}
	r, err := readKeyFile(ctx, root, path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if err := recoverWrite(ctx, root, path, r); err != nil {
		return nil, err
	}
	return r, nil
}

// recoverWrite settles the write record beside the key file at path, whose
// ring is r. A record naming r as written means no verdict proved that file
// durable, and no later sync can (fsync(2) reports a writeback error only to
// the descriptors open when it was recorded), so the file is published again
// and served only once filesafe reports that write durable. Any other record
// names a file no longer at the path, and goes with no write.
func recoverWrite(ctx context.Context, root *os.Root, path string, r *ring) error {
	rec, ok, err := readWriteRecord(ctx, root, path)
	if err != nil || !ok {
		return err
	}
	if rec.names(r.ids()) {
		if _, err := publish(ctx, root, path, encodeKeyFile(r)); err != nil {
			return err
		}
	}
	removeRecord(root, path)
	return nil
}

// lstatErr maps the error of the first Lstat of path, which is not
// fs.ErrNotExist. A key directory another user closed hides the key file,
// so the directory's check names that owner (filesafe.ErrNotOwned, wrapping
// the EACCES); nil is a missing key file, as unlessGone answers.
func lstatErr(path string, err error) error {
	if errors.Is(err, fs.ErrPermission) {
		if derr := checkPrivateDir(filepath.Dir(path)); derr != nil {
			return unlessGone(path, derr, pathErr(path, derr))
		}
	}
	return pathErr(path, err)
}

// unlessGone answers nil, a missing key file, when a step's err says a
// name on the way to path is missing and a second Lstat finds nothing at
// path: the key file or its directory went after the first. Otherwise it
// answers mapped, the step's own error.
func unlessGone(path string, err, mapped error) error {
	if errors.Is(err, fs.ErrNotExist) {
		if _, lerr := os.Lstat(path); errors.Is(lerr, fs.ErrNotExist) {
			return nil
		}
	}
	return mapped
}

// checkPinned answers nil when dir, a key directory's path, still names
// root's directory and that directory is private: ErrKeyFileChanged when
// dir names another, an error matching fs.ErrNotExist when it names
// nothing, else ErrUnsafeKeyFile or the failed step's error.
func checkPinned(root *os.Root, dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return pathErr(dir, err)
	}
	pinned, err := root.Stat(".")
	if err != nil {
		return pathErr(dir, err)
	}
	if !os.SameFile(fi, pinned) {
		return fmt.Errorf("%w: %s: %w", ErrKeyFileChanged, dir, errOtherDir)
	}
	if err := filesafe.CheckPrivateDirInRoot(root, "."); err != nil {
		return pathErr(dir, err)
	}
	return nil
}

// keyBytes is what the read sequence found at a key path: its bytes, unless
// err says why the read could not reach them, and refused, the refusal of
// the file's owner or mode by its open descriptor.
type keyBytes struct {
	err     error
	refused error
	path    string
	data    []byte
}

// readKeyBytes is the read sequence of every open and write, for the key
// file at path or its write record, through root, path's directory: the
// file opened without following a final symlink, the open descriptor's
// owner and mode, then at most maxKeyFileLen bytes of that descriptor, as
// many as its fstat reported. A missing file is an error matching
// fs.ErrNotExist.
func readKeyBytes(ctx context.Context, root *os.Root, path string) keyBytes {
	b := keyBytes{path: path}
	name := filepath.Base(path)
	f, fi, err := openRegularInRoot(root, name)
	if errors.Is(err, fs.ErrPermission) {
		fi, _ = root.Lstat(name) // a failed Lstat leaves nil, which shows nothing
		b.err = unreadableErr(path, fi, err)
		return b
	}
	if err != nil {
		b.err = pathErr(path, err)
		return b
	}
	defer func() { _ = f.Close() }() // opened read-only: a failed close loses nothing
	b.refused = ownerModeErr(path, fi)
	data, err := filesafe.ReadBoundedFile(ctx, f, maxKeyFileLen)
	switch {
	case errors.Is(err, filesafe.ErrFileTooLarge):
		b.err = fmt.Errorf("%w: %s: %w", ErrKeyFileFormat, path, err)
	case err != nil:
		b.err = pathErr(path, err)
	case int64(len(data)) < fi.Size():
		// A file cut short after the open: what was read may itself parse,
		// a key file whose previous key is gone.
		b.err = fmt.Errorf("sealed: %s: %w", path, io.ErrUnexpectedEOF)
	case int64(len(data)) > fi.Size():
		b.err = fmt.Errorf("sealed: %s: changed during the read", path)
	default:
		b.data = data
	}
	return b
}

// ring returns the ring b read, or why there is none: the refusal of the
// file's owner or mode, then the read's error, then the parse's.
func (b *keyBytes) ring() (*ring, error) {
	switch {
	case b.refused != nil:
		return nil, b.refused
	case b.err != nil:
		return nil, b.err
	}
	return parseKeyFile(b.path, b.data)
}

// mayBe reports whether what b found can be a ring rec names: bytes the
// read could not reach, or bytes that parse as one.
func (b *keyBytes) mayBe(rec *pendingWrite) bool {
	if b.err != nil {
		return !errors.Is(b.err, ErrKeyFileFormat)
	}
	r, err := parseKeyFile(b.path, b.data)
	return err == nil && rec.names(r.ids())
}

// readKeyFile returns the ring of the key file at path, read through root.
func readKeyFile(ctx context.Context, root *os.Root, path string) (*ring, error) {
	b := readKeyBytes(ctx, root, path)
	return b.ring()
}

// readWriteRecord reads the write record beside the key file at path, by
// the key file's read sequence; ok is false where none is.
func readWriteRecord(ctx context.Context, root *os.Root, path string) (rec pendingWrite, ok bool, err error) {
	b := readKeyBytes(ctx, root, path+recordSuffix)
	switch {
	case errors.Is(b.err, fs.ErrNotExist):
		return pendingWrite{}, false, nil
	case b.refused != nil:
		return pendingWrite{}, false, b.refused
	case b.err != nil:
		return pendingWrite{}, false, b.err
	}
	rec, err = parseWriteRecord(b.path, b.data)
	return rec, err == nil, err
}

// publish writes data, a key file or a write record, at path through root,
// path's directory. It answers nil once filesafe reports the file durable,
// and ErrNotDurable, with written true, when the file may be at the path
// unproven: a write filesafe could not report durable, or a failed rename,
// whose outcome is unknown (POSIX rename(2) leaves the new name unaffected
// on any failure "other than [EIO]", and an NFS server can make a rename and
// lose its reply). Any other error is the write's, the path untouched.
func publish(ctx context.Context, root *os.Root, path string, data []byte) (written bool, err error) {
	res, err := writeFileInRoot(ctx, root, filepath.Base(path), data, filesafe.WithMode(0o600))
	var we *filesafe.WriteError
	switch {
	case errors.As(err, &we) && we.Phase == filesafe.PhaseRename:
		return true, fmt.Errorf("%w: %s: %w", ErrNotDurable, path, err)
	case err != nil:
		return false, fmt.Errorf("sealed: %s: %w", path, err)
	case !res.Durable:
		return true, fmt.Errorf("%w: %s", ErrNotDurable, path)
	}
	return true, nil
}

// removeRecord removes the write record beside the key file at path, whose
// write is durable. A record the removal leaves names that file, which
// costs the next open one write of it, so its error says nothing to act on.
func removeRecord(root *os.Root, path string) {
	_ = filesafe.RemoveFileInRoot(root, filepath.Base(path)+recordSuffix)
}

// leaseErr maps an AcquireLease error for the lock file at lockPath.
func leaseErr(lockPath string, err error) error {
	if errors.Is(err, filesafe.ErrLeaseHeld) {
		return fmt.Errorf("%w: %s: %w", ErrKeyFileInUse, lockPath, err)
	}
	return pathErr(lockPath, err)
}

// pathErr wraps err with name, as ErrUnsafeKeyFile when it is one of
// filesafe's refusals.
func pathErr(name string, err error) error {
	for _, r := range refusals {
		if errors.Is(err, r) {
			return fmt.Errorf("%w: %s: %w", ErrUnsafeKeyFile, name, err)
		}
	}
	return fmt.Errorf("sealed: %s: %w", name, err)
}

// dirErr maps an EnsurePrivateDir error for the key directory dir: a
// failed parent sync leaves the directory's entry where a power loss can
// take it, with any key file in it.
func dirErr(dir string, err error) error {
	if errors.Is(err, filesafe.ErrParentNotSynced) {
		return fmt.Errorf("%w: %s: %w", ErrNotDurable, dir, err)
	}
	return pathErr(dir, err)
}

// releaseLease gives up a lease. Its error says nothing to act on:
// close(2) frees the descriptor even when it reports one, and with it the
// flock.
func releaseLease(l *filesafe.Lease) { _ = l.Close() }

// unsupportedErr refuses a key file on a system without file owners, modes
// or flock(2), where no check can keep another user out.
func unsupportedErr(path string) error {
	return fmt.Errorf("%w: %s: %s: %w", ErrUnsafeKeyFile, path, platformRefusal, filesafe.ErrModeUnsupported)
}

// Sealer returns the Sealer of f's keys. It reads them at each call, so it
// seals under the key Create or Rotate installs from the moment they return,
// and an app keeps the one Sealer for the process's life; it holds no key
// once f is closed. A nil f, what a failed OpenKeyFile returns, gives a
// Sealer that holds no key.
func (f *KeyFile) Sealer() *Sealer {
	switch {
	case f == nil:
		return nil
	case f.st == nil:
		return &Sealer{}
	}
	return &Sealer{src: f.st.src}
}

// Close releases f's lease and its keys: f's Sealer holds no key, and
// f's writes fail with fs.ErrClosed. A Create waiting for another holder's
// lease stops at once. A Create, Rotate or Retire whose filesystem step is
// running (a directory step, the lease check, re-read or write) holds Close
// until filesafe returns, since that call's ctx is checked only between
// filesafe's steps; one that has not begun its write then answers
// fs.ErrClosed, whatever its steps found, and writes nothing. Close it
// last, after the stores that use its Sealer. A second Close answers nil.
func (f *KeyFile) Close() error {
	if f.path == "" {
		return nil
	}
	st := f.st
	st.closeMu.Lock()
	select {
	case <-st.closing:
	default:
		close(st.closing)
		if st.stopWait != nil {
			st.stopWait(errClosed)
		}
	}
	st.closeMu.Unlock()
	st.mu.Lock()
	defer st.mu.Unlock()
	// The ring goes first, so no Sealer seals under a key once the lease,
	// and with it any guard against a later holder's Retire, is gone.
	st.src.ring.Store(nil)
	lease := st.src.lease
	st.dropLease()
	if lease == nil {
		return nil
	}
	if err := lease.Close(); err != nil {
		return fmt.Errorf("sealed: %s: %w", f.lockPath(), err)
	}
	return nil
}

// Create writes a key file holding one new random key where nothing is at
// the path, installed in f once filesafe reports it durable. It makes a
// missing directory (one level, 0700), takes the lease and writes the file
// at 0600. It answers ErrKeyExists, writing nothing, when f holds a key or a
// file is at the path, except one f wrote and did not install: a retry
// writes over it, or answers the error of a read or check that refuses it,
// or, making nothing, ErrKeyFileChanged while the path names no directory or
// another than the one holding it. A new key opens nothing sealed before it.
func (f *KeyFile) Create(ctx context.Context) error {
	if f.path == "" {
		return errNoPath
	}
	st := f.st
	st.mu.Lock()
	defer st.mu.Unlock()
	err := f.create(ctx)
	// A keyless holder would keep every other KeyFile off the path, so the
	// lease stays only beside a key or the record of f's own write.
	if st.src.lease != nil && st.src.load() == nil && !st.rec.set() {
		releaseLease(st.src.lease)
		st.dropLease()
	}
	return err
}

// create is Create under its mutex, before the lease rule.
func (f *KeyFile) create(ctx context.Context) error {
	if f.closingBegun() {
		return f.closedErr()
	}
	if f.st.src.load() != nil {
		return fmt.Errorf("%w: %s", ErrKeyExists, f.path)
	}
	at, err := f.prepareCreate(ctx)
	if err != nil {
		return f.unlessClosing(err)
	}
	rk, err := newRingKey(randomKey())
	if err != nil {
		return fmt.Errorf("sealed: %w", err)
	}
	return f.write(ctx, &ring{keys: [2]ringKey{rk}, n: 1}, at)
}

// prepareCreate is create's steps before its write: the key directory, a
// lease that covers the path, and nothing at the path but f's uninstalled
// write, whose ids it returns. A held lease is checked before the directory
// step, which would make a directory where the path names none.
func (f *KeyFile) prepareCreate(ctx context.Context) (KeyIDs, error) {
	st := f.st
	dir := filepath.Dir(f.path)
	if st.src.lease != nil {
		if err := f.checkHeld(ctx, dir); err != nil {
			return KeyIDs{}, err
		}
	}
	if _, err := ensurePrivateDir(dir); err != nil {
		return KeyIDs{}, dirErr(dir, err)
	}
	if st.src.lease == nil {
		if err := f.takeKeyDir(ctx, dir); err != nil {
			return KeyIDs{}, err
		}
	} else if err := checkPinned(st.root, dir); err != nil {
		// The directory step can race a move: the path must still name
		// the directory holding f's write.
		if merr := f.movedErr(err); merr != nil {
			return KeyIDs{}, merr
		}
		return KeyIDs{}, err
	}
	return f.checkAbsent(ctx)
}

// checkHeld is prepareCreate's check of the lease f holds beside its
// uninstalled write. It keeps the lease and the record, answering why,
// while the path may still lead to that write or a step cannot tell; it
// releases both, answering nil, once the path names f's directory with
// another lock file, or names none or another while f's directory holds
// nothing or another file at f's name.
func (f *KeyFile) checkHeld(ctx context.Context, dir string) error {
	st := f.st
	covered, err := leaseCovers(st.src.lease)
	if err != nil {
		return f.coversErr(dir, err)
	}
	perr := checkPinned(st.root, dir)
	merr := f.movedErr(perr)
	switch {
	case merr != nil:
		// checkAbsent through st.root, the directory f's write went to,
		// clears the record over a file shown to be another one.
		at, err := f.checkAbsent(ctx)
		if st.rec.set() && (err != nil || at != (KeyIDs{})) {
			return merr
		}
	case perr != nil:
		return perr
	case covered:
		return nil
	}
	releaseLease(st.src.lease)
	st.dropLease()
	return nil
}

// takeKeyDir opens the key directory dir as f's root, takes the lease and
// checks the directory again, since a lease wait has no bound.
func (f *KeyFile) takeKeyDir(ctx context.Context, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return pathErr(dir, err)
	}
	lease, err := f.takeLease(ctx)
	if err == nil {
		if err = checkPrivateDir(dir); err != nil {
			err = pathErr(dir, err)
		} else {
			err = checkPinned(root, dir)
		}
		if err != nil {
			releaseLease(lease)
		}
	}
	if err != nil {
		_ = root.Close()
		return err
	}
	f.st.root, f.st.src.lease = root, lease
	return nil
}

// takeLease waits for the lease on f's lock file under a context of its
// own, whose cancel function Close calls, so a shutdown never waits on
// another holder whatever ctx the caller passed.
func (f *KeyFile) takeLease(ctx context.Context) (*filesafe.Lease, error) {
	st := f.st
	leaseCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// The check and the registration are one step: a Close either finds
	// stopWait set or is found here.
	st.closeMu.Lock()
	if f.closingBegun() {
		st.closeMu.Unlock()
		return nil, f.closedErr()
	}
	st.stopWait = cancel
	st.closeMu.Unlock()
	lease, err := acquireLease(leaseCtx, f.lockPath())
	st.closeMu.Lock()
	st.stopWait = nil
	st.closeMu.Unlock()
	if err == nil {
		return lease, nil
	}
	// Whatever AcquireLease answered once Close ended its wait, a bare
	// context error or ErrLeaseHeld included, the answer is Close's.
	if errors.Is(context.Cause(leaseCtx), errClosed) {
		return nil, f.closedErr()
	}
	return nil, leaseErr(f.lockPath(), err)
}

// checkAbsent answers nil when nothing is at f's path, or a file f wrote
// and did not install, whose ids it returns. Anything else at the path is
// ErrKeyExists and drops the record, which no longer names what is there.
// With a record, a read that cannot tell whether the file is f's, or a
// refusal of the owner or mode of f's own file (the inode f's write left,
// holding f's ring or bytes the read could not reach), answers its own
// error and keeps the record.
func (f *KeyFile) checkAbsent(ctx context.Context) (KeyIDs, error) {
	st := f.st
	b := readKeyBytes(ctx, st.root, f.path)
	if errors.Is(b.err, fs.ErrNotExist) {
		return KeyIDs{}, nil
	}
	r, err := b.ring()
	if err == nil {
		if st.rec.names(r.ids()) {
			return r.ids(), nil
		}
		st.rec = pendingWrite{}
		return KeyIDs{}, fmt.Errorf("%w: %s", ErrKeyExists, f.path)
	}
	fi, lerr := st.root.Lstat(filepath.Base(f.path))
	if lerr != nil {
		// Nothing shows a file is there: the read's own error answers.
		return KeyIDs{}, err
	}
	if st.rec.at != nil && os.SameFile(fi, st.rec.at) && b.mayBe(&st.rec) {
		return KeyIDs{}, err
	}
	st.rec = pendingWrite{}
	return KeyIDs{}, fmt.Errorf("%w: %w", ErrKeyExists, err)
}

// Rotate makes a new random key current and keeps the current key as the
// previous one, which opens values with current false: seal each stored
// value again and let each expiring one expire (Sealer.Open), then call
// Retire. The Sealer f handed out seals under the new key once Rotate
// returns; only a Subkey, a copy that keeps the old key, is taken again. It
// answers ErrNoKey when f holds no key, and checks the file and the key
// directory (ErrKeyFileChanged, ErrUnsafeKeyFile) before it answers
// ErrRotationPending while a previous key is held, and ErrNotDurable.
func (f *KeyFile) Rotate(ctx context.Context) error {
	return f.rewrite(ctx, func(r *ring) (*ring, error) {
		if r.n == 2 {
			return nil, ErrRotationPending
		}
		rk, err := newRingKey(randomKey())
		if err != nil {
			return nil, fmt.Errorf("sealed: %w", err)
		}
		return &ring{keys: [2]ringKey{rk, r.keys[0]}, n: 2}, nil
	})
}

// Retire removes the previous key from the file and from f, so f's Sealer no
// longer opens what was sealed under it, though a Subkey taken earlier keeps
// it: rebuild what holds one, or restart. Nothing calls it for you: call it
// once every stored value under that key is sealed again and every expiring
// one has expired. With no previous key it answers nil, unless the file
// changed (ErrKeyFileChanged) or holds a Rotate's write f did not install
// (ErrNotDurable): retry the Rotate. Its errors are Rotate's, less
// ErrRotationPending.
func (f *KeyFile) Retire(ctx context.Context) error {
	return f.rewrite(ctx, func(r *ring) (*ring, error) {
		if r.n == 1 {
			return nil, nil
		}
		return &ring{keys: [2]ringKey{r.keys[0]}, n: 1}, nil
	})
}

// rewrite runs Rotate or Retire: once the path is shown to hold what f
// installed or wrote, it writes next of the installed ring, never of the
// file read, so a retry over f's uninstalled write runs as if the failed
// call had not. A nil ring from next writes nothing.
func (f *KeyFile) rewrite(ctx context.Context, next func(*ring) (*ring, error)) error {
	if f.path == "" {
		return errNoPath
	}
	st := f.st
	st.mu.Lock()
	defer st.mu.Unlock()
	if f.closingBegun() {
		return f.closedErr()
	}
	installed := st.src.load()
	if installed == nil {
		return ErrNoKey
	}
	at, err := f.checkUnchanged(ctx, installed)
	if err != nil {
		return f.unlessClosing(err)
	}
	r, err := next(installed)
	if r == nil {
		if err == nil {
			err = f.uninstalledErr()
		}
		return f.unlessClosing(err)
	}
	return f.write(ctx, r, at)
}

// checkUnchanged answers nil, and the ids at the path, when f's lease still
// covers the path, the key file holds the keys f installed or one of its
// uninstalled writes, and the path names f's private key directory. Over
// the installed keys with a record, it first writes them again: nothing
// proves that file durable. Otherwise it answers ErrKeyFileChanged, keeping
// the record only while f's directory, wherever the path leads, may hold
// the write (see writeGone), or ErrUnsafeKeyFile for the directory, or the
// error of a step that could not tell, keeping it.
func (f *KeyFile) checkUnchanged(ctx context.Context, installed *ring) (KeyIDs, error) {
	st := f.st
	dir := filepath.Dir(f.path)
	covered, err := leaseCovers(st.src.lease)
	if err != nil {
		return KeyIDs{}, f.coversErr(dir, err)
	}
	r, rerr := readKeyFile(ctx, st.root, f.path)
	// The read went through the root, so the path must still name it.
	if derr := checkPrivateDir(dir); derr != nil && !errors.Is(derr, fs.ErrNotExist) {
		return KeyIDs{}, pathErr(dir, derr)
	}
	perr := checkPinned(st.root, dir)
	if merr := f.movedErr(perr); merr != nil {
		if f.writeGone(r, rerr) {
			st.rec = pendingWrite{}
		}
		return KeyIDs{}, merr
	}
	switch {
	case perr != nil:
		return KeyIDs{}, perr
	case !covered:
		st.rec = pendingWrite{}
		return KeyIDs{}, fmt.Errorf("%w: %s: not the lock file this KeyFile locked", ErrKeyFileChanged, f.lockPath())
	case errors.Is(rerr, fs.ErrNotExist):
		st.rec = pendingWrite{}
		return KeyIDs{}, fmt.Errorf("%w: %s: missing", ErrKeyFileChanged, f.path)
	case rerr != nil:
		return KeyIDs{}, rerr
	}
	ids := r.ids()
	switch {
	case ids == installed.ids() && st.rec.set():
		return ids, f.write(ctx, installed, ids)
	case ids == installed.ids(), st.rec.names(ids):
		return ids, nil
	}
	st.rec = pendingWrite{}
	return KeyIDs{}, fmt.Errorf("%w: %s: holds other keys", ErrKeyFileChanged, f.path)
}

// movedErr is ErrKeyFileChanged when err, checkPinned's answer, says f's
// key path names no directory or another one, else nil.
func (f *KeyFile) movedErr(err error) error {
	switch {
	case errors.Is(err, errOtherDir):
		return err
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: %s: missing", ErrKeyFileChanged, f.path)
	}
	return nil
}

// writeGone reports whether r or err, checkUnchanged's read of the key
// file through f's key directory, shows that no write f did not install
// is there: nothing at its name, or keys f neither installed nor wrote, as
// on a path that still names that directory. A read that cannot tell shows
// nothing. A moved directory keeps its entries and the lease's lock
// (rename(2), flock(2)), so a retry once the path names it again writes
// over f's write.
func (f *KeyFile) writeGone(r *ring, err error) bool {
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	ids := r.ids()
	return ids != f.st.src.load().ids() && !f.st.rec.names(ids)
}

// coversErr maps err, a failed lease check: a lookup of the lock file
// refused for permission is the key directory's refusal when it has one,
// since a directory another user took can no longer be searched
// (path_resolution(7): EACCES).
func (f *KeyFile) coversErr(dir string, err error) error {
	if errors.Is(err, fs.ErrPermission) {
		if derr := checkPrivateDir(dir); derr != nil && !errors.Is(derr, fs.ErrNotExist) {
			return pathErr(dir, fmt.Errorf("%w: %w", derr, err))
		}
	}
	return fmt.Errorf("sealed: %s: %w", f.lockPath(), err)
}

// write publishes r at f's path and installs it only once filesafe reports
// the file durable. Before it, a durable write record names the installed
// keys, the ring at the path when it is f's own uninstalled write (at), and
// r, so a crash before the verdict leaves a record the next open acts on.
// A file that may be at the path unproven is kept in f's record, which a
// retry may write over; any other failure leaves f as it was.
func (f *KeyFile) write(ctx context.Context, r *ring, at KeyIDs) error {
	if f.closingBegun() {
		return f.closedErr()
	}
	st := f.st
	rec := st.rec.next(st.src.load().ids(), at, r.ids())
	if _, err := publish(ctx, st.root, f.path+recordSuffix, encodeWriteRecord(&rec)); err != nil {
		return err
	}
	written, err := publish(ctx, st.root, f.path, encodeKeyFile(r))
	switch {
	case err == nil:
		st.rec = pendingWrite{}
		st.src.ring.Store(r)
		removeRecord(st.root, f.path)
	case written:
		rec.at, _ = st.root.Lstat(filepath.Base(f.path)) // nil: nothing there is f's
		st.rec = rec
	}
	return err
}

// dropLease forgets st's lease, its key directory and its record, which
// only that lease kept valid. The caller releases the lease.
func (st *fileState) dropLease() {
	if st.root != nil {
		_ = st.root.Close() // a directory opened read-only: its close loses nothing
	}
	st.root, st.src.lease, st.rec = nil, nil, pendingWrite{}
}

// uninstalledErr is rewrite's answer when next has nothing to write and no
// error: ErrNotDurable while the path holds f's uninstalled write, which
// the next OpenKeyFile would serve, else nil. checkUnchanged has shown the
// path holds that write whenever the record is set.
func (f *KeyFile) uninstalledErr() error {
	if !f.st.rec.set() {
		return nil
	}
	return fmt.Errorf("%w: %s: holds a write this KeyFile did not install", ErrNotDurable, f.path)
}

// unlessClosing is the answer of a write that stopped before its
// WriteFile: fs.ErrClosed once Close has begun, whatever the step found,
// else err.
func (f *KeyFile) unlessClosing(err error) error {
	if f.closingBegun() {
		return f.closedErr()
	}
	return err
}

// closingBegun reports whether Close has begun on f.
func (f *KeyFile) closingBegun() bool {
	select {
	case <-f.st.closing:
		return true
	default:
		return false
	}
}

func (f *KeyFile) closedErr() error { return fmt.Errorf("%w: %s", errClosed, f.path) }

func (f *KeyFile) lockPath() string { return f.path + lockSuffix }
