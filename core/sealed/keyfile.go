package sealed

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

// maxKeyFileLen bounds a key file read: a two-key file is 227 bytes.
const maxKeyFileLen = 512

// lockSuffix names the lock file beside a key file, whose lease the
// KeyFile holds. The key file itself cannot carry it: each write renames a
// new file into its place, which leaves a lock on the replaced inode.
const lockSuffix = ".lock"

// errClosed is the cause Close gives a waiting Create's lease wait and
// every write's answer once Close began, so context.Cause tells
// Close apart from the caller's own deadline.
var errClosed = fmt.Errorf("sealed: %w", fs.ErrClosed)

// errNoPath is every write's answer on the zero KeyFile.
var errNoPath error = keyFileAt("").err(nil, "", filesafe.ErrEmptyPath)

// errRotationPending is rotate's answer while the KeyFile holds a previous
// key.
var errRotationPending = errors.New("sealed: previous key not retired")

// errOtherDir is why a key path that now names another directory than the
// one its KeyFile opened is ErrKeyFileChanged.
var errOtherDir = errors.New("not the key directory this KeyFile opened")

// discardFS quiets a filesafe call whose warning another line covers: the
// open's write of the key file it read, whose read logged that file's
// reach, and the directory sync in that write's place.
var discardFS = filesafe.WithLogger(slog.New(slog.DiscardHandler))

const (
	reachKeyFile        = "key_file"
	reachKeyDir         = "key_dir"
	reachRotationDir    = "rotation_dir"
	reachRotationRecord = "rotation_record"
	reachRotationCopy   = "rotation_copy"
)

// logNoRoom warns of a key file served without the write of this open, which
// err, its cause, says had no room.
func logNoRoom(l *slog.Logger, err error) {
	if l == nil {
		l = slog.Default()
	}
	l.Warn("sealed.file.no_room", "file", reachKeyFile, "error", reasonOf(err),
		"detail", "free space or raise the quota on the key file's disk, no key can be made or changed until then")
}

// logReach warns of a file or directory everybody can reach, or whose reach
// cannot be shown. A user or group the operator admits logs nothing.
func logReach(l *slog.Logger, file string, reach *filesafe.Reach) {
	if reach == nil || (reach.Kind != filesafe.ReachUnproven && reach.Principals&(filesafe.PrincipalEveryone|filesafe.PrincipalOtherBits) == 0) {
		return
	}
	if l == nil {
		l = slog.Default()
	}
	l.Warn("sealed.file.reachable", "file", file, "reach", reach.String(),
		"detail", "run chmod go= on it, or move it to a disk that keeps file modes")
}

func sameReach(a, b *filesafe.Reach) bool { return a == b || a != nil && b != nil && *a == *b }

// The seams over filesafe, so a test reaches answers an unprivileged
// process cannot make: another user's lock file, rotation directory or
// unreadable key file, a mode the filesystem did not store, a removed file
// or directory between two steps, a write not durable or held while Close
// runs, a failed parent sync, lookup, open or Lstat, a disk that takes no
// change or no sync.
var (
	acquireLease         = filesafe.AcquireLease
	checkDataDir         = filesafe.CheckDataDir
	checkDataDirInRoot   = filesafe.CheckDataDirInRoot
	chtimesInRoot        = (*os.Root).Chtimes
	leaseCovers          = (*filesafe.Lease).Covers
	lstatPath            = os.Lstat
	lstatInRoot          = (*os.Root).Lstat
	openPrivateDir       = filesafe.OpenPrivateDir
	openPrivateDirInRoot = filesafe.OpenPrivateDirInRoot
	openRegularInRoot    = filesafe.OpenRegularInRootNoFollow
	syncDirInRoot        = filesafe.SyncDirInRoot
	syncFile             = (*os.File).Sync
	writeFileInRoot      = filesafe.WriteFileInRoot
)

// refusals are filesafe's verdicts that what a path names is a symlink,
// not the kind of object it should be, or another user's, which this
// package answers as ErrUnsafeKeyFile.
var refusals = [...]error{
	filesafe.ErrSymlinkTarget, filesafe.ErrNotRegular, filesafe.ErrNotDirectory,
	filesafe.ErrNotOwned,
}

// KeyFile is the key file at one path: a current key and, between
// RunRotateKey and RetireKey, the previous one. Build one with OpenKeyFile
// and share the pointer; go vet reports a copy of the value. While it holds
// a key, or a file it wrote and could not install (ErrNotDurable), it holds
// the file's lease, so its writes run in the process serving the file. Its
// methods are safe for concurrent use. The zero KeyFile has no path: its
// Sealer holds no key, its writes fail with filesafe.ErrEmptyPath, and its
// Close answers nil.
type KeyFile struct {
	_    noCopy
	st   *fileState
	path string
}

// fileState is a KeyFile's state behind one pointer, so a copy of the
// KeyFile still shares one lease, one pending write and one set of locks.
type fileState struct {
	// installed is the identity Lstat found at the path after the write of
	// the ring f installed, nil where that Lstat failed, or the identity of
	// the file a full disk's open confirmed.
	installed os.FileInfo
	src       *keySource
	// root is the key directory, opened while the lease is held. Every
	// step after the lease reads and writes through it, so a path whose
	// directory changed never reaches another directory's key file.
	root *os.Root
	// log is the logger WithLogger gave, nil for slog.Default() at each
	// line.
	log *slog.Logger
	// closing is closed by the first Close, under closeMu.
	closing chan struct{}
	// stopWait ends the lease wait of a running Create; set under closeMu.
	stopWait context.CancelCauseFunc
	// pending is valid only while the lease that covered its write is
	// held: no other KeyFile can have served that file, so a retry may
	// install it. dropLease clears it, so a lease taken later starts with
	// none.
	pending pendingWrite
	// opMu serializes RunRotateKey and RetireKey, whose steps take mu one
	// at a time; it is taken before mu.
	opMu sync.Mutex
	// mu serializes the writes and Close; it is taken before closeMu.
	mu      sync.Mutex
	closeMu sync.Mutex
}

// pendingWrite is a write a KeyFile made and did not install: the call
// that made it, the ring it wrote, and the identity Lstat found at the path
// after it, nil where that Lstat failed. Only the same call installs it on
// a retry, so a retry never does another call's work.
type pendingWrite struct {
	at   os.FileInfo
	ring *ring
	op   writeOp
}

// writeOp names the call that made a write.
type writeOp uint8

const (
	opCreate writeOp = iota + 1
	opRotate
	opRetire
)

// set reports whether w names a write.
func (w *pendingWrite) set() bool { return w.ring != nil }

// holds reports whether r, read from a file whose identity is fi, is w's
// write: its key ids, on its inode where both identities are known.
func (w *pendingWrite) holds(r *ring, fi os.FileInfo) bool {
	return w.set() && r != nil && r.ids() == w.ring.ids() && sameFile(fi, w.at)
}

// sameFile reports whether a and b, either nil where unknown, may be one
// file: by device and inode (stat(2) st_dev, st_ino) where both are known.
func sameFile(a, b os.FileInfo) bool { return a == nil || b == nil || os.SameFile(a, b) }

// noCopy makes go vet's copylocks check report a copied KeyFile, as it
// does for sync.WaitGroup.
type noCopy struct{}

func (*noCopy) Lock()   {}
func (*noCopy) Unlock() {}

// KeyFileOption configures OpenKeyFile and OpenKeyFileReadOnly.
type KeyFileOption func(*keyFileConfig)

type keyFileConfig struct {
	log        *slog.Logger
	longestTTL time.Duration
}

func keyFileOptions(opts []KeyFileOption) keyFileConfig {
	var cfg keyFileConfig
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	return cfg
}

// WithLogger sets the logger that every line a key file call causes goes
// to: sealed's sealed.file.reachable and sealed.file.no_room warnings and
// the warnings of the filesafe calls sealed makes. A KeyFile keeps it for
// its later calls: Create, RunRotateKey and RetireKey. A nil l, or no
// WithLogger, means slog.Default(), read again for each line. The last
// WithLogger wins.
func WithLogger(l *slog.Logger) KeyFileOption {
	return func(c *keyFileConfig) { c.log = l }
}

// WithLongestTTL declares d as the longest ttl the KeyFile's Sealer takes
// in Seal: a Seal over it answers ErrLongTTL, so the bound covers every
// issuer that holds that Sealer. RunRotateKey records it with the
// rotation, and RetireKey waits for the larger of the recorded and the
// live bound. Without it, or with a d under one second, the Sealer refuses
// every Seal; a negative d counts as zero. SealAtRest takes no bound. The
// last WithLongestTTL wins.
func WithLongestTTL(d time.Duration) KeyFileOption {
	return func(c *keyFileConfig) { c.longestTTL = max(d, 0) }
}

// OpenKeyFile reads the key file at path, an absolute path, skipping a nil
// option. Where no file is, it creates nothing and returns a KeyFile holding
// no key. Otherwise it takes the lease on path+".lock", creating that empty
// file if needed and waiting until ctx ends (ErrKeyFileInUse), refuses what
// ErrUnsafeKeyFile and ErrKeyFileFormat name, logs a reach (WithLogger), and
// writes the file again, serving its keys only once that write is durable
// (ErrNotDurable). Where that write only had no room, it serves the file
// found once the disk has confirmed it, with a warning. On any error a
// caller that keeps running hands its stores a nil *Sealer, holding no key.
func OpenKeyFile(ctx context.Context, path string, opts ...KeyFileOption) (*KeyFile, error) {
	path, err := keyPath(path)
	if err != nil {
		return nil, err
	}
	cfg := keyFileOptions(opts)
	st := &fileState{src: &keySource{bound: cfg.longestTTL, bounded: true}, log: cfg.log, closing: make(chan struct{})}
	if err := st.open(ctx, path); err != nil {
		return nil, err
	}
	return &KeyFile{path: path, st: st}, nil
}

// keyPath returns path cleaned, or the refusal of a path that is not
// absolute, or of a system where no key file is safe.
func keyPath(path string) (string, error) {
	if err := filesafe.ValidatePath(path); err != nil {
		return "", keyFileAt(path).err(nil, pathRefusal(path), err)
	}
	path = filepath.Clean(path)
	if platformRefusal != "" {
		return "", unsupportedErr(path)
	}
	return path, nil
}

// pathRefusal says, in sealed's own words, why filesafe.ValidatePath refused
// path, "" where its reason says it all.
func pathRefusal(path string) string {
	switch {
	case strings.ContainsRune(path, 0):
		return "contains a NUL byte"
	case path != "" && !filepath.IsAbs(path):
		return "not absolute"
	}
	return ""
}

// open is OpenKeyFile's sequence after the platform check. It leaves st
// keyless, with no lease, where nothing is at path, or nothing is there by
// the step that looks: a keyless KeyFile never holds the lease.
func (st *fileState) open(ctx context.Context, path string) error {
	root, err := openKeyDir(path, st.log)
	if err != nil || root == nil {
		return err
	}
	lockPath := path + lockSuffix
	lease, err := acquireLease(ctx, lockPath)
	if err != nil {
		_ = root.Close()
		// err is the lock step's, which can name the lock file, so the
		// directory check gets it reduced.
		return unlessGone(path, reduce(err), leaseErr(lockPath, err))
	}
	r, at, err := openRing(ctx, root, path, st.log)
	if err != nil || r == nil {
		releaseLease(lease)
		_ = root.Close()
		return err
	}
	st.root, st.src.lease, st.installed = root, lease, at
	st.src.ring.Store(r)
	return nil
}

// openKeyDir is the first look of both opens at path: the key file's
// Lstat, then its directory checked, opened and judged on the opened
// handle (checkPinned), whose reach it logs to l, so the line describes
// the directory the open goes on with. A nil root with no error is nothing
// at path.
func openKeyDir(path string, l *slog.Logger) (*os.Root, error) {
	if _, err := lstatPath(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, lstatErr(path, err)
	}
	dir := filepath.Dir(path)
	if _, err := checkDataDir(dir); err != nil {
		return nil, unlessGone(path, err, pathErr(keyDirAt(dir), err))
	}
	root, err := openDirRoot(dir)
	if err != nil {
		if rerr := rootRefusal(dir); rerr != nil {
			return nil, rerr
		}
		return nil, unlessGone(path, err, pathErr(keyDirAt(dir), err))
	}
	reach, err := checkPinned(root, dir)
	if err != nil {
		_ = root.Close() // a directory opened read-only: its close loses nothing
		return nil, unlessGone(path, err, err)
	}
	logReach(l, reachKeyDir, reach)
	return root, nil
}

// openDirRoot opens the directory dir as an os.Root through dir with a
// trailing separator, which the kernel resolves only to a directory: a
// FIFO put at dir after its check answers ENOTDIR at once, where
// os.OpenRoot(dir), which opens with neither O_DIRECTORY nor O_NONBLOCK,
// would wait for a writer. Its error names dir.
func openDirRoot(dir string) (*os.Root, error) {
	name := dir
	if !strings.HasSuffix(name, string(filepath.Separator)) {
		name += string(filepath.Separator)
	}
	root, err := os.OpenRoot(name)
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		pe.Path = dir
	}
	return root, err
}

// openRing is open's steps under the lease: the key file read (readRing),
// then written again, each reach logged to l once. No sync of the file
// found can prove it durable (fsync(2) reports a writeback error only to
// the descriptors open when it was recorded), so a new write's verdict
// does, or confirmFound's where the disk had no room for one. A file that
// somebody puts there meanwhile stays, and is read in its turn. A nil ring with
// no error is a key file gone; at is the identity of the file served.
func openRing(ctx context.Context, root *os.Root, path string, l *slog.Logger) (r *ring, at os.FileInfo, err error) {
	for range readTries {
		r, at, err = openRingOnce(ctx, root, path, l)
		if !errors.Is(err, ErrKeyFileChanged) || !errors.Is(err, filesafe.ErrRaced) {
			break
		}
	}
	return r, at, err
}

func openRingOnce(ctx context.Context, root *os.Root, path string, l *slog.Logger) (r *ring, at os.FileInfo, err error) {
	r, b, err := readRing(ctx, root, path)
	logReach(l, reachKeyFile, b.reach)
	if err != nil || r == nil {
		return nil, nil, err
	}
	written, at, reach, err := publish(ctx, root, path, b.data, b.mode(), &b, true, discardFS)
	if !written && noRoom(err) {
		if cerr := confirmFound(ctx, root, path, &b, err); cerr != nil {
			return nil, nil, cerr
		}
		logNoRoom(l, err)
		return r, b.fi, nil
	}
	if !sameReach(reach, b.reach) { // the new file's own finding, published even when err says not durable
		logReach(l, reachKeyFile, reach)
	}
	if err != nil {
		return nil, nil, err
	}
	return r, at, nil
}

// noRoom reports whether every errno in err is a full disk's or a spent
// quota's.
func noRoom(err error) bool {
	found := errnos(err, nil)
	for _, errno := range found {
		if errno != syscall.ENOSPC && errno != syscall.EDQUOT {
			return false
		}
	}
	return len(found) > 0
}

// confirmFound has the disk confirm the key file b read, for an open whose
// write of it had no room (full, that write's error), then checks that the
// path still holds that file.
func confirmFound(ctx context.Context, root *os.Root, path string, b *keyBytes, full error) error {
	err := syncFound(root, filepath.Base(path))
	var again keyBytes
	if err == nil {
		again = readKeyBytes(ctx, root, keyFileAt(path))
		err = again.err
	}
	switch {
	case err != nil:
		return keyWriteAt(path).err(ErrNotDurable, "no room to write it again", errors.Join(err, full))
	case !os.SameFile(again.fi, b.fi) || !bytes.Equal(again.data, b.data):
		return keyFileAt(path).err(ErrKeyFileChanged, "", nil)
	case again.refused != nil:
		return again.refused
	}
	return checkStillAt(root, path)
}

// syncFound syncs the key file name and its directory root. A sync alone
// proves nothing: after a failed journal commit ext4 answers 0 to it until a
// change has met the failure. So the directory's times are set before the
// syncs, which then fail on a disk that gave up, and once more after them,
// since an NFS client's directory sync asks its server nothing.
func syncFound(root *os.Root, name string) error {
	if err := touchDir(root); err != nil {
		return err
	}
	f, _, err := openRegularInRoot(root, name)
	if err != nil {
		return err
	}
	err = syncFile(f)
	_ = f.Close() // opened read-only: a failed close loses nothing
	if err != nil {
		return err
	}
	res, err := syncDirInRoot(root, ".", discardFS)
	if err != nil {
		return err
	}
	if !res.Durable {
		return filesafe.ErrParentNotSynced
	}
	return touchDir(root)
}

// touchDir sets root's own times, passing over a want of room, which a disk
// that gave up never answers.
func touchDir(root *os.Root) error {
	now := time.Now()
	if err := chtimesInRoot(root, ".", now, now); err != nil && !noRoom(err) {
		return err
	}
	return nil
}

// checkStillAt returns nil where path's directory is still root's,
// ErrKeyFileChanged where it moved, else why it cannot tell.
func checkStillAt(root *os.Root, path string) error {
	_, err := checkPinned(root, filepath.Dir(path))
	if err == nil {
		return nil
	}
	if merr := movedErr(path, err); merr != nil {
		return merr
	}
	return err
}

// readRing checks the key directory again, since it may have changed after
// the caller's first look (OpenKeyFile waits for the lease in between), and
// that root is still the directory it names, then reads the key file
// through root. A nil ring with no error is a key file gone.
func readRing(ctx context.Context, root *os.Root, path string) (*ring, keyBytes, error) {
	dir := filepath.Dir(path)
	if _, err := checkDataDir(dir); err != nil {
		return nil, keyBytes{}, unlessGone(path, err, pathErr(keyDirAt(dir), err))
	}
	if _, err := checkPinned(root, dir); err != nil {
		return nil, keyBytes{}, unlessGone(path, err, err)
	}
	b := readKeyBytes(ctx, root, keyFileAt(path))
	if b.absent() {
		return nil, b, nil
	}
	r, err := b.ring()
	return r, b, err
}

// lstatErr maps the error of the first Lstat of path, which is not
// fs.ErrNotExist: a refusal for permission is the key directory's when it
// has one (dirRefusal).
func lstatErr(path string, err error) error {
	if derr := dirRefusal(filepath.Dir(path), err); derr != nil {
		return derr
	}
	return pathErr(keyFileAt(path), err)
}

// unlessGone answers keyDirGone's verdict, nil for a missing key file, for
// a step whose err says a name on the way to path is missing or not a
// directory (noDir) when a second Lstat finds nothing at path either.
// Otherwise it answers mapped, the step's own error.
func unlessGone(path string, err, mapped error) error {
	if !noDir(err) {
		return mapped
	}
	if _, lerr := os.Lstat(path); !noDir(lerr) { // #nosec G703 -- the caller's own key path, absolute and cleaned (keyPath); a second look, no open
		return mapped
	}
	return keyDirGone(path, err)
}

// keyDirGone checks path's key directory once a step's error err says a
// name on the way to it is missing or not a directory (noDir): nil where it
// is a directory the check accepts, ErrKeyFileChanged wrapping err where
// its path names nothing, else the check's error, so only a verified
// directory shows a key file absent. err is the caller's to reduce: the key
// file's lookups and the directory's open and checks pass it whole, and the
// lease step passes the lock file's reduced.
func keyDirGone(path string, err error) error {
	dir := filepath.Dir(path)
	_, derr := checkDataDir(dir)
	switch {
	case derr == nil:
		return nil
	case noDir(derr):
		return keyDirAt(dir).err(ErrKeyFileChanged, "gone", err)
	}
	return pathErr(keyDirAt(dir), derr)
}

// rootRefusal is, after openDirRoot failed for the key directory dir, the
// refusal of what dir names where the check refuses it, else nil: the open
// answers a bare ENOTDIR for a file or FIFO there, which reads as a missing
// directory (noDir) but is not one.
func rootRefusal(dir string) error {
	if _, derr := checkDataDir(dir); refused(derr) {
		return pathErr(keyDirAt(dir), derr)
	}
	return nil
}

// noDir reports whether err, a lookup's error, says the path names no
// directory: a name on the way is missing or not a directory
// (path_resolution(7): ENOENT, ENOTDIR). filesafe's refusal of what is
// there wraps the errno it classifies, and its ErrRaced also matches
// fs.ErrNotExist though a file was there before and after; neither is.
func noDir(err error) bool {
	if err == nil || refused(err) || errors.Is(err, filesafe.ErrRaced) {
		return false
	}
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// checkPinned answers nil when dir, a key directory's path, still names
// root's directory and that directory passes the check on root's handle,
// whose reach it returns. What dir names is classified before its
// identity: ErrUnsafeKeyFile for a symlink, a file or another user's
// directory, ErrKeyFileChanged for another directory. A lookup that finds
// nothing answers its error (noDir), any other failed step its own.
func checkPinned(root *os.Root, dir string) (*filesafe.Reach, error) {
	at := keyDirAt(dir)
	fi, err := os.Lstat(dir) // #nosec G703 -- the key path's own directory (keyPath); its identity is checked against root below
	if err != nil {
		return nil, pathErr(at, err)
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return nil, pathErr(at, filesafe.ErrSymlinkTarget)
	}
	pinned, err := root.Stat(".")
	if err != nil {
		return nil, pathErr(at, err)
	}
	if !os.SameFile(fi, pinned) {
		if _, derr := checkDataDir(dir); refused(derr) {
			return nil, pathErr(at, derr)
		}
		return nil, at.err(ErrKeyFileChanged, "", errOtherDir)
	}
	reach, err := checkDataDirInRoot(root, ".")
	if err != nil {
		return nil, pathErr(at, err)
	}
	return reach, nil
}

// movedErr maps err, checkPinned's answer for the key directory of path:
// ErrKeyFileChanged when path names another directory of the app's user,
// or none, wrapping the lookup's error (noDir), else nil.
func movedErr(path string, err error) error {
	switch {
	case errors.Is(err, errOtherDir):
		return err
	case noDir(err):
		return keyDirAt(filepath.Dir(path)).err(ErrKeyFileChanged, "missing", err)
	}
	return nil
}

// keyBytes is what the read sequence found at a key path: its bytes, unless
// err says why the read could not reach them, refused, the refusal of the
// file's owner, judged, set once filesafe.ReachOf judged the open
// descriptor, with reach its verdict, and fi, the open descriptor's fstat,
// or the Lstat of a file whose open was refused for permission (nil where
// neither ran or that Lstat failed).
type keyBytes struct {
	err     error
	refused error
	reach   *filesafe.Reach
	fi      os.FileInfo
	at      place
	data    []byte
	judged  bool
}

// readKeyBytes is the read sequence of every open and write, for the key
// file at names, through root, that file's directory: the file opened without
// following a final symlink, the open descriptor's owner and reach, then at
// most maxKeyFileLen bytes of that descriptor, as many as its fstat
// reported. A missing file is an error matching fs.ErrNotExist.
func readKeyBytes(ctx context.Context, root *os.Root, at place) keyBytes {
	return readBytes(ctx, root, at, maxKeyFileLen)
}

// readBytes is readKeyBytes for a file of at most limit bytes.
func readBytes(ctx context.Context, root *os.Root, at place, limit int64) keyBytes {
	b := keyBytes{at: at}
	name := filepath.Base(at.path)
	f, fi, err := openRegularInRoot(root, name)
	if errors.Is(err, fs.ErrPermission) {
		b.fi, _ = root.Lstat(name) // a failed Lstat leaves nil, which shows nothing
		b.err = unreadableErr(at, b.fi, err)
		return b
	}
	if err != nil {
		b.err = pathErr(at, err)
		return b
	}
	defer func() { _ = f.Close() }() // opened read-only: a failed close loses nothing
	b.fi = fi
	if b.refused = ownerErr(at, fi, nil); b.refused == nil {
		if b.reach, err = filesafe.ReachOf(f); err != nil {
			b.err = pathErr(at, err)
			return b
		}
		b.judged = true
	}
	data, err := filesafe.ReadBoundedFile(ctx, f, limit)
	switch {
	case errors.Is(err, filesafe.ErrFileTooLarge):
		b.err = at.err(ErrKeyFileFormat, "", err)
	case err != nil:
		b.err = pathErr(at, err)
	case int64(len(data)) < fi.Size():
		// A file cut short after the open: what was read may itself parse,
		// a key file whose previous key is gone.
		b.err = at.err(nil, "", io.ErrUnexpectedEOF)
	case int64(len(data)) > fi.Size():
		b.err = at.err(nil, "changed during the read", nil)
	default:
		b.data = data
	}
	return b
}

// absent reports whether b shows nothing at its path. filesafe's ErrRaced
// also matches fs.ErrNotExist, though a file was there before and after.
func (b *keyBytes) absent() bool {
	return errors.Is(b.err, fs.ErrNotExist) && !errors.Is(b.err, filesafe.ErrRaced)
}

// ring returns the ring b read, or why there is none: the refusal of the
// file's owner, then the read's error, then the parse's.
func (b *keyBytes) ring() (*ring, error) {
	switch {
	case b.refused != nil:
		return nil, b.refused
	case b.err != nil:
		return nil, b.err
	}
	return parseKeyFile(b.at, b.data)
}

// other reports whether err, why b holds no ring, shows a file other than
// w's write: another inode where both are known, bytes read past an owner
// refusal that are not w's ring, or a refusal no file a KeyFile
// wrote earns (a final symlink, not a regular file, not a key file this
// release reads). Any other refusal or failed read cannot tell.
func (b *keyBytes) other(err error, w *pendingWrite) bool {
	switch {
	case !sameFile(b.fi, w.at):
		return true
	case b.refused != nil && b.err == nil:
		r, perr := parseKeyFile(b.at, b.data)
		return perr != nil || r.ids() != w.ring.ids()
	}
	return errors.Is(err, ErrKeyFileFormat) || errors.Is(err, filesafe.ErrSymlinkTarget) || errors.Is(err, filesafe.ErrNotRegular)
}

// mode is the permission bits b's descriptor reported, which a write of
// b's bytes again keeps. filesafe writes no mode 0 (WithMode), so a 0000
// file, which only a privileged process reads, is written at 0400.
func (b *keyBytes) mode() os.FileMode {
	if m := b.fi.Mode().Perm(); m != 0 {
		return m
	}
	return 0o400
}

// publish writes data at path through root at mode, logging through fsLog,
// and answers nil once filesafe reports it durable and path's directory
// still names root. It replaces over alone, or nothing where over is nil, and
// answers ErrKeyFileChanged where another file lies there by then, since that
// can be the only copy of a key. written says the file may be at the path (a failed
// rename(2) can have taken effect), with at the Lstat found there and reach
// filesafe's verdict on the published file. A failure before the rename is
// the write's own error, or ErrNotDurable when again says data is what the
// path already holds.
func publish(ctx context.Context, root *os.Root, path string, data []byte, mode os.FileMode, over *keyBytes, again bool, fsLog filesafe.Option) (written bool, at os.FileInfo, reach *filesafe.Reach, err error) {
	name := filepath.Base(path)
	var seen os.FileInfo
	if over != nil {
		seen = over.fi
	}
	res, err := writeFileInRoot(ctx, root, name, data, filesafe.WithMode(mode), filesafe.WithExpected(seen), fsLog)
	// A *WriteError is the staging's or the rename's, whose causes name the
	// temporary file; a check of the key file before them names only it.
	w := keyFileAt(path)
	var we *filesafe.WriteError
	if errors.As(err, &we) {
		w = keyWriteAt(path)
	}
	switch {
	case we == nil && errors.Is(err, filesafe.ErrRaced):
		return false, nil, nil, w.err(ErrKeyFileChanged, "replaced before the write", err)
	case we != nil && we.Phase == filesafe.PhaseRename:
		err = w.err(ErrNotDurable, "", err)
	case err != nil && again:
		return false, nil, nil, w.err(ErrNotDurable, "", err)
	case err != nil:
		return false, nil, nil, w.err(nil, "", err)
	case !res.Durable:
		err = w.err(ErrNotDurable, "", nil)
	}
	at, _ = lstatInRoot(root, name) // a failed Lstat leaves nil: unknown
	if err == nil {
		err = checkStillAt(root, path)
	}
	return true, at, res.Reach, err
}

// leaseErr maps an AcquireLease error for the lock file at lockPath: a
// refusal for permission is the key directory's when it has one
// (dirRefusal). A lock file of another account that is held as well stays the refusal
// it is, since no wait repairs its owner.
func leaseErr(lockPath string, err error) error {
	if errors.Is(err, filesafe.ErrLeaseHeld) && !errors.Is(err, filesafe.ErrNotOwned) {
		return lockFileAt(lockPath).err(ErrKeyFileInUse, "", err)
	}
	if derr := dirRefusal(filepath.Dir(lockPath), reduce(err)); derr != nil {
		return derr // the key directory's, so err, the lock file's, is reduced first
	}
	return pathErr(lockFileAt(lockPath), err)
}

// dirRefusal is the key directory dir's refusal, wrapping err, when err
// refuses a step there for permission, since a directory another user took
// can no longer be searched (path_resolution(7): EACCES). It is nil where
// err is another error or the directory's check passes or finds nothing.
func dirRefusal(dir string, err error) error {
	if !errors.Is(err, fs.ErrPermission) {
		return nil
	}
	_, derr := checkDataDir(dir)
	if derr == nil || errors.Is(derr, fs.ErrNotExist) {
		return nil
	}
	return pathErr(keyDirAt(dir), fmt.Errorf("%w: %w", derr, err))
}

// pathErr is the *Error for err at p, ErrUnsafeKeyFile when err is one of
// filesafe's refusals.
func pathErr(p place, err error) error {
	if refused(err) {
		return p.err(ErrUnsafeKeyFile, "", err)
	}
	return p.err(nil, "", err)
}

// refused reports whether err is one of filesafe's refusals.
func refused(err error) bool {
	for _, r := range refusals {
		if errors.Is(err, r) {
			return true
		}
	}
	return false
}

// dirErr maps an OpenPrivateDir or OpenPrivateDirInRoot error for dir,
// a key or rotation directory: a failed parent sync leaves the directory's
// entry where a power loss can take it, with every file in it. A cause that
// names another path, dir's parent, names one the caller never passed, so
// it is reduced.
func dirErr(dir place, err error) error {
	if !namesOnly(err, dir.path) {
		err = reduce(err)
	}
	if errors.Is(err, filesafe.ErrParentNotSynced) {
		return dir.err(ErrNotDurable, "", err)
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
	return keyFileAt(path).err(ErrUnsafeKeyFile, platformRefusal, filesafe.ErrModeUnsupported)
}

// Sealer returns the Sealer of f's keys. It reads them at each call, so it
// seals under the key Create or RunRotateKey installs from the moment it
// returns, and an app keeps the one Sealer for the process's life; it holds
// no key once f is closed. A nil f, what a failed OpenKeyFile returns,
// gives a Sealer that holds no key.
func (f *KeyFile) Sealer() *Sealer {
	switch {
	case f == nil:
		return nil
	case f.st == nil:
		return &Sealer{}
	}
	return &Sealer{src: f.st.src}
}

// LongestTTL returns the bound WithLongestTTL declared when f was opened,
// zero where none was. A nil or zero f answers zero.
func (f *KeyFile) LongestTTL() time.Duration {
	if f == nil || f.st == nil {
		return 0
	}
	return f.st.src.bound
}

// Close releases f's lease and its keys: f's Sealer holds no key, and f's
// writes fail with fs.ErrClosed. A Create waiting for another holder's
// lease stops at once. A key file write whose filesystem step is running (a
// directory step, the lease check, read or write) holds Close until
// filesafe returns, since that call's ctx is checked only between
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
	// and with it any guard against a later holder's retire, is gone.
	st.src.ring.Store(nil)
	lease := st.src.lease
	st.dropLease()
	if lease == nil {
		return nil
	}
	if err := lease.Close(); err != nil {
		return lockFileAt(f.lockPath()).err(nil, "", err)
	}
	return nil
}

// Create writes a key file holding one new random key where nothing is at the
// path, installed in f once filesafe reports it durable. It makes a missing
// directory (one level, asking for 0700), takes the lease and writes the file
// asking for 0600. It answers ErrKeyExists, writing nothing, when f holds a
// key or a file is at the path. Retried after ErrNotDurable, it installs the
// file it wrote, writes afresh where none is, and answers ErrKeyFileChanged
// while the path names none or another directory of the app's user, or, with
// ErrKeyExists, another file. A new key opens nothing sealed before it.
func (f *KeyFile) Create(ctx context.Context) error {
	if f.path == "" {
		return errNoPath
	}
	st := f.st
	st.mu.Lock()
	defer st.mu.Unlock()
	err := f.create(ctx)
	if errors.Is(err, ErrKeyFileChanged) && errors.Is(err, filesafe.ErrRaced) { // a file came before the write
		err = fmt.Errorf("%w: %w", ErrKeyExists, err)
		st.pending = pendingWrite{} // f's own file is not there any more, so the lease goes too
	}
	// A keyless holder would keep every other KeyFile off the path, so the
	// lease stays only beside a key or f's own pending write.
	if st.src.lease != nil && st.src.load() == nil && !st.pending.set() {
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
	st := f.st
	if st.src.load() != nil {
		return keyFileAt(f.path).err(ErrKeyExists, "", nil)
	}
	if st.src.lease != nil {
		if done, err := f.createAgain(ctx); done {
			return err
		}
	}
	dir := filepath.Dir(f.path)
	root, _, err := openPrivateDir(dir) // takeKeyDir tells the reach once it has the lease
	if err != nil {
		return f.unlessClosing(dirErr(keyDirAt(dir), err))
	}
	if err := f.takeKeyDir(ctx, dir, root); err != nil {
		_ = root.Close()
		return f.unlessClosing(err)
	}
	b := readKeyBytes(ctx, st.root, keyFileAt(f.path))
	if !b.absent() {
		if _, err := b.ring(); err != nil {
			return f.unlessClosing(fmt.Errorf("%w: %w", ErrKeyExists, err))
		}
		return f.unlessClosing(keyFileAt(f.path).err(ErrKeyExists, "", nil))
	}
	return f.writeNew(ctx)
}

// createAgain is a Create under the lease beside f's pending write, in the
// directory that write went to, so it runs no directory step. It answers
// done false, having released the lease, only when f's directory no longer
// holds the lock file f locked: Create then runs as from no lease.
func (f *KeyFile) createAgain(ctx context.Context) (done bool, err error) {
	st := f.st
	b, lost, err := f.look(ctx)
	if err != nil {
		return true, f.unlessClosing(err)
	}
	if lost {
		releaseLease(st.src.lease)
		st.dropLease()
		return false, nil
	}
	r, rerr := b.ring()
	switch {
	case b.absent():
		// The write did not land, so Create runs as if it had not been
		// made.
		st.pending = pendingWrite{}
		return true, f.writeNew(ctx)
	case st.pending.holds(r, b.fi):
		return true, f.write(ctx, opCreate, r, &b, true)
	case rerr == nil:
		st.pending = pendingWrite{}
		return true, f.unlessClosing(fmt.Errorf("%w: %w", ErrKeyFileChanged, keyFileAt(f.path).err(ErrKeyExists, "", nil)))
	case b.other(rerr, &st.pending):
		st.pending = pendingWrite{}
		return true, f.unlessClosing(fmt.Errorf("%w: %w: %w", ErrKeyFileChanged, ErrKeyExists, rerr))
	}
	return true, f.unlessClosing(rerr)
}

// writeNew is Create's write of a ring holding one new random key.
func (f *KeyFile) writeNew(ctx context.Context) error {
	rk, err := newRingKey(randomKey())
	if err != nil {
		return fmt.Errorf("sealed: %w", err)
	}
	return f.write(ctx, opCreate, &ring{keys: [2]ringKey{rk}, n: 1}, nil, false)
}

// takeKeyDir takes the lease in the key directory dir, open as root, and makes
// both f's. The directory is checked again after the lease, since a lease wait
// has no bound.
func (f *KeyFile) takeKeyDir(ctx context.Context, dir string, root *os.Root) error {
	lease, err := f.takeLease(ctx)
	if err != nil {
		return f.unlessDirGone(err, err)
	}
	var reach *filesafe.Reach
	if _, err = checkDataDir(dir); err != nil {
		err = pathErr(keyDirAt(dir), err)
	} else {
		reach, err = checkPinned(root, dir)
	}
	if err != nil {
		releaseLease(lease)
		return f.unlessDirGone(err, err)
	}
	logReach(f.st.log, reachKeyDir, reach)
	f.st.root, f.st.src.lease = root, lease
	return nil
}

// unlessDirGone is keyDirGone's answer for f's key directory when err, a
// step's error there, says the path names no directory (noDir) and that
// answer is not nil, else mapped, the step's own error.
func (f *KeyFile) unlessDirGone(err, mapped error) error {
	if !noDir(err) {
		return mapped
	}
	if derr := keyDirGone(f.path, err); derr != nil {
		return derr
	}
	return mapped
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

// look reads f's path through f's key directory, under f's lease, and
// checks the steps around the read: the lease, then what the directory's
// path names, since the read went through it. A directory refused, moved
// or unchecked answers its error before a failed lease check, which a
// file on the way to the lock file also fails, keeping f's pending write.
// lost reports that f's directory no longer holds the lock file f locked,
// so another KeyFile may hold a lease there (flock(2) locks an open file).
func (f *KeyFile) look(ctx context.Context) (b keyBytes, lost bool, err error) {
	st := f.st
	dir := filepath.Dir(f.path)
	covered, cerr := leaseCovers(st.src.lease)
	b = readKeyBytes(ctx, st.root, keyFileAt(f.path))
	if _, derr := checkDataDir(dir); derr != nil && !noDir(derr) {
		return keyBytes{}, false, pathErr(keyDirAt(dir), derr)
	}
	_, perr := checkPinned(st.root, dir)
	merr := movedErr(f.path, perr)
	switch {
	case merr != nil:
		// A moved directory keeps its entries and f's lock (rename(2)), so
		// a lock file at the path guards another directory, and a retry
		// once the path names f's again finds f's write.
		return keyBytes{}, false, merr
	case perr != nil:
		return keyBytes{}, false, perr
	case cerr != nil:
		return keyBytes{}, false, lockFileAt(f.lockPath()).err(nil, "", cerr)
	}
	return b, !covered, nil
}

// rotate makes a new random key current and keeps the current key as the
// previous one, which opens values with current false. The Sealer f handed
// out seals under the new key once rotate returns. It answers ErrNoKey when
// f holds no key, and checks the file and the key directory
// (ErrKeyFileChanged, ErrUnsafeKeyFile) before it answers
// errRotationPending while a previous key is held, which keeps one key
// change at a time whoever calls it, and ErrNotDurable.
func (f *KeyFile) rotate(ctx context.Context) error {
	return f.rewrite(ctx, opRotate, func(r *ring) (*ring, error) {
		if r.n == 2 {
			return nil, errRotationPending
		}
		rk, err := newRingKey(randomKey())
		if err != nil {
			return nil, fmt.Errorf("sealed: %w", err)
		}
		return &ring{keys: [2]ringKey{rk, r.keys[0]}, n: 2}, nil
	})
}

// retire removes the previous key from the file and from f, so f's Sealer
// no longer opens what was sealed under it. Its caller has seen f hold a
// previous key. Its errors are rotate's, less errRotationPending.
func (f *KeyFile) retire(ctx context.Context) error {
	return f.rewrite(ctx, opRetire, func(r *ring) (*ring, error) {
		return &ring{keys: [2]ringKey{r.keys[0]}, n: 1}, nil
	})
}

// retiring reports whether f holds a retire's write it could not install
// (ErrNotDurable), which only retire again finishes.
func (f *KeyFile) retiring() bool {
	f.st.mu.Lock()
	defer f.st.mu.Unlock()
	return f.st.pending.set() && f.st.pending.op == opRetire
}

// rewrite runs rotate or retire, op. Over the file f installed it writes
// next of the installed ring; a nil ring from next writes nothing. Over
// op's own pending write it writes that file again and installs it, so a
// retry finishes the failed call; over another call's it writes nothing.
func (f *KeyFile) rewrite(ctx context.Context, op writeOp, next func(*ring) (*ring, error)) error {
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
	b, lost, err := f.look(ctx)
	if err != nil {
		return f.unlessClosing(err)
	}
	if err = f.checkInstalled(&b, lost, installed); err != nil {
		return f.unlessClosing(err)
	}
	if st.pending.set() {
		if st.pending.op != op {
			return f.unlessClosing(keyFileAt(f.path).err(ErrNotDurable, "holds a write of another call this KeyFile did not install", nil))
		}
		r, _ := b.ring() // checkInstalled has shown b holds the pending ring
		return f.write(ctx, op, r, &b, true)
	}
	r, err := next(installed)
	if r == nil {
		return f.unlessClosing(err)
	}
	return f.write(ctx, op, r, &b, false)
}

// checkInstalled answers nil when b, what look found, is the file f
// installed, or f's pending write, which it keeps. The installed file
// means a pending write did not land, which then goes. Anything else
// answers ErrKeyFileChanged, or the read's refusal, dropping the pending
// write only where the evidence shows another file (keyBytes.other).
func (f *KeyFile) checkInstalled(b *keyBytes, lost bool, installed *ring) error {
	st := f.st
	if lost {
		st.pending = pendingWrite{}
		return lockFileAt(f.lockPath()).err(ErrKeyFileChanged, "not the lock file this KeyFile locked", nil)
	}
	r, err := b.ring()
	switch {
	case b.absent():
		st.pending = pendingWrite{}
		return keyFileAt(f.path).err(ErrKeyFileChanged, "missing", nil)
	case st.pending.holds(r, b.fi):
		return nil
	case err == nil && r.ids() == installed.ids() && sameFile(b.fi, st.installed):
		st.pending = pendingWrite{}
		return nil
	case err == nil:
		st.pending = pendingWrite{}
		return keyFileAt(f.path).err(ErrKeyFileChanged, "not a file this KeyFile installed or wrote", nil)
	case b.other(err, &st.pending):
		st.pending = pendingWrite{}
	}
	return err
}

// write publishes r at f's path and installs it once filesafe reports the
// file durable and the path still names f's key directory. found is what the
// path holds, nil for nothing, and the only file that is replaced. With again it
// is r's file, written once more at its mode. A
// file that may be at the path unproven is kept as op's pending write, with
// the lease; any other failure leaves f as it was.
func (f *KeyFile) write(ctx context.Context, op writeOp, r *ring, found *keyBytes, again bool) error {
	if f.closingBegun() {
		return f.closedErr()
	}
	st := f.st
	data, mode := encodeKeyFile(r), os.FileMode(0o600)
	if again {
		data, mode = found.data, found.mode()
	}
	written, at, _, err := publish(ctx, st.root, f.path, data, mode, found, again, filesafe.WithLogger(st.log))
	switch {
	case err == nil:
		st.pending, st.installed = pendingWrite{}, at
		st.src.ring.Store(r)
	case written:
		st.pending = pendingWrite{at: at, ring: r, op: op}
	}
	return err
}

// dropLease forgets st's lease, its key directory and what that lease kept
// valid: the pending write and the installed file's identity. The caller
// releases the lease.
func (st *fileState) dropLease() {
	if st.root != nil {
		_ = st.root.Close() // a directory opened read-only: its close loses nothing
	}
	st.root, st.src.lease, st.pending, st.installed = nil, nil, pendingWrite{}, nil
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

func (f *KeyFile) closedErr() error { return keyFileAt(f.path).err(nil, "", errClosed) }

func (f *KeyFile) lockPath() string { return f.path + lockSuffix }

// platformRefusal is empty: these systems have file owners, modes and the
// flock(2) filesafe's lease takes.
const platformRefusal = ""

// geteuid is a seam: an unprivileged test cannot make another user's file.
var geteuid = os.Geteuid

// ownerErr refuses a key file at p whose fstat, fi, shows another owner
// than the effective uid, wrapping cause, where not nil. Its mode is never
// refused: readBytes reports who else can reach it.
func ownerErr(p place, fi fs.FileInfo, cause error) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return p.err(ErrUnsafeKeyFile, "its owner could not be read", cause)
	}
	if detail := ownerDetail(st.Uid); detail != "" {
		e := p.err(ErrUnsafeKeyFile, detail, cause)
		e.owner = true
		return e
	}
	return nil
}

// ownerDetail says why a key file owned by uid is refused, "" when uid is
// the effective uid.
func ownerDetail(uid uint32) string {
	// uid_t is unsigned 32 bits (stat(2)), Stat_t.Uid's type on every system
	// here; os.Geteuid's int holds a uid of 2^31 or more negative on a
	// 32-bit build, which the conversion undoes.
	if euid := uint32(geteuid()); uid != euid { //nolint:gosec // G115: the wrap is the point, as above
		return fmt.Sprintf("owned by uid %d, not the effective uid %d", uid, euid)
	}
	return ""
}

// unreadableErr maps err, a refused open of the key file at p matching
// fs.ErrPermission (open(2): EACCES), with fi its Lstat, or nil. A regular
// file another user owns is refused as a readable one is, wrapping err too;
// the open's error of any other is mapped as any other.
func unreadableErr(p place, fi fs.FileInfo, err error) error {
	if fi != nil && fi.Mode().IsRegular() {
		if oerr := ownerErr(p, fi, err); oerr != nil {
			return oerr
		}
	}
	return pathErr(p, err)
}

// lockFileRefusal is filesafe's refusal of the lock file whose Lstat is fi,
// as AcquireLease gives it, nil where it gives none: a symlink, not a
// regular file, or another owner than the effective uid. Like the lease, it
// never judges the mode.
func lockFileRefusal(fi fs.FileInfo) error {
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		return filesafe.ErrSymlinkTarget
	case !fi.Mode().IsRegular():
		return filesafe.ErrNotRegular
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || ownerDetail(st.Uid) != "" {
		return filesafe.ErrNotOwned
	}
	return nil
}
