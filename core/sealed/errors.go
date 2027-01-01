package sealed

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/core/slogx"
)

// ErrNoKey is the answer of every otherwise valid Sealer call that needs a
// key from a Sealer holding none, and of RunRotateKey and RetireKey on a
// KeyFile holding none. A KeyFile opened where no file exists holds none
// until Create, and a closed KeyFile's Sealer holds none. It is also
// OpenKeyFileReadOnly's answer where no key file is.
var ErrNoKey = errors.New("sealed: no key")

// ErrInvalid is the answer for a value or MAC tag that does not
// authenticate: malformed, too long, made for another purpose, label or
// kind, under no key the Sealer holds, or changed.
var ErrInvalid = errors.New("sealed: does not authenticate")

// ErrExpired is Open's answer for an authentic value whose expiry has
// passed.
var ErrExpired = errors.New("sealed: value expired")

// ErrTooLarge is the refusal of a payload over MaxPayload by Seal, or
// over MaxAtRestPayload by SealAtRest.
var ErrTooLarge = errors.New("sealed: payload too large")

// ErrShortTTL is Seal's refusal of a ttl under one second.
var ErrShortTTL = errors.New("sealed: ttl under one second")

// ErrLongTTL is the refusal, by the Sealer of a KeyFile that OpenKeyFile
// returned, of a Seal whose ttl is over the bound WithLongestTTL declared,
// and of every Seal where none was declared.
var ErrLongTTL = errors.New("sealed: ttl over the key file's longest ttl")

// ErrKeyExists is Create's answer when the KeyFile holds a key or
// anything is at its path other than a file this KeyFile wrote and did
// not install (see ErrNotDurable). Create then writes nothing. A Create
// retried over another file answers it with ErrKeyFileChanged.
var ErrKeyExists = errors.New("sealed: key file exists")

// ErrKeyFileChanged is the answer when the path no longer leads to the
// files a KeyFile holds: of RunRotateKey's and RetireKey's key changes over
// a missing file, a file they neither installed nor wrote, or another lock
// file; of a Create retry over another file; and of every call while the
// path names no key directory (wrapping the lookup's error) or another
// private one, before or during its write, OpenKeyFile's and
// OpenKeyFileReadOnly's once their first look found the key file. On a full
// disk OpenKeyFile answers it for another file than the one it read. Nothing
// is installed: decide which file is right, then restart or reopen.
var ErrKeyFileChanged = errors.New("sealed: key file changed")

// ErrNotDurable is the answer of a write filesafe could not report durable
// or whose rename failed: of OpenKeyFile, which rewrites the file it found
// before serving a key, or on a full disk has the disk confirm it; and of a
// Create, RunRotateKey or RetireKey, which installs nothing and keeps the
// lease while its file may be at the path. A crash leaves only files holding
// the key the Sealer seals under. Once the
// disk is fixed, open again after OpenKeyFile's, run RunRotateKey again on a
// new OpenKeyFile, or retry a Create or RetireKey on the same KeyFile:
// another call over that file writes nothing and answers ErrNotDurable.
var ErrNotDurable = errors.New("sealed: key file write not durable")

// ErrKeyFileInUse is the answer of OpenKeyFile and Create when another
// KeyFile, in this process or another, holds the key file's lease and
// ctx ended while waiting for it. It wraps filesafe.ErrLeaseHeld and the
// context's error.
var ErrKeyFileInUse = errors.New("sealed: key file in use")

// ErrKeyFileFormat is the refusal of a file that is not a key file this
// release reads: another first line, a newer version, a malformed line, an
// id that does not match its key, or over 512 bytes.
var ErrKeyFileFormat = errors.New("sealed: not a key file this release reads")

// ErrUnsafeKeyFile is the refusal of a key file that is a symlink, not a
// regular file or another user's, at a key directory path that, once found, names a
// symlink, a file or another user's directory, or beside a lock file that
// is a symlink, not a regular file or another user's. Who else can reach a
// key file or directory is never refused: it is logged (WithLogger).
// It wraps filesafe's error where filesafe checked, a refused open or lookup
// it explains, and filesafe.ErrModeUnsupported on Windows, AIX and Solaris.
// At OpenKeyFile's first look, a file on the way matches syscall.ENOTDIR.
var ErrUnsafeKeyFile = errors.New("sealed: key file not private")

// ErrCopyMismatch is the answer when a copy of the key file in the
// rotation directory is missing, differs from the key file, holds other key
// IDs than the step needs, or is not a key file this release reads; a copy
// present is never replaced. RetireRefusalError.Copy names the copy, and
// docs/rotation.md gives each copy's fix.
var ErrCopyMismatch = errors.New("sealed: key file copy does not match")

// ErrMisuse is the answer of RunRotateKey and RetireKey to a wiring fault
// of the program that calls them: a nil KeyFile, no holder or more than
// 4,096, a holder name outside 1 to 257 bytes of a-z, 0-9 and "._/-", a nil
// function, a negative count from a RetireKey PendingCount, or an argument
// to the command. Nothing is written.
var ErrMisuse = errors.New("sealed: misuse")

// ErrUnopenable is RunRotateKey's answer when a holder lists stored values
// that open under no key the key file holds; the command names each by its
// reference and leaves the key file as it was. Clear each named value in
// the running app, then run rotate-key again.
var ErrUnopenable = errors.New("sealed: values open under no key")

// ErrRotationUnknown is RunRotateKey's refusal of a key file and rotation
// record that disagree with no copy to resume from: the key file changed
// outside rotate-key and RetireKey. Nothing is written; docs/rotation.md
// gives the fix.
var ErrRotationUnknown = errors.New("sealed: key file changed outside a rotation")

// ErrRetireUnfinished is RunRotateKey's refusal while a retire landed and
// its post-retire copy is missing. Run the app's retire again, which takes
// the copy.
var ErrRetireUnfinished = errors.New("sealed: retire unfinished")

// ErrResealIncomplete is RunRotateKey's answer when a holder still counts
// values that need the previous key, or values that open under no key,
// after its Reseal. The rotation stands where it stopped, and running
// rotate-key again resumes it.
var ErrResealIncomplete = errors.New("sealed: re-seal incomplete")

// ErrNoRotation is RetireKey's refusal of a key file holding one key:
// there is nothing to retire. Run rotate-key with the app stopped first.
var ErrNoRotation = errors.New("sealed: no rotation to retire")

// ErrRotationIncomplete is RetireKey's refusal of a key file holding two
// keys whose rotation record shows no completed rotation of exactly those
// keys. Run rotate-key with the app stopped: it resumes, or names the
// record or copy to fix.
var ErrRotationIncomplete = errors.New("sealed: rotation incomplete")

// ErrRetireWait is RetireKey's refusal before the larger of the bound the
// rotation recorded and the KeyFile's WithLongestTTL has passed since the
// rotation; RetireRefusalError.NotBefore is when it has.
var ErrRetireWait = errors.New("sealed: longest ttl not passed since the rotation")

// ErrValuesPending is RetireKey's refusal while a holder still counts
// values that need the previous key, or while a holder name is in the
// rotation record's hooks and not the counts, or the other way round;
// RetireRefusalError.Pending names each such holder.
var ErrValuesPending = errors.New("sealed: values still need the previous key")

// The files an Error concerns, its File.
const (
	fileKey      = "key file"
	fileLock     = "lock file"
	fileKeyDir   = "key directory"
	fileRotation = "rotation directory"
)

// Error is a key file operation that failed. Its message holds the class,
// the file it concerns and a reason, never a path or a foreign error's own
// text, so it is safe to log as is; log the setting that named the path
// beside it, and File, which names the file that failed; the lock file and
// the rotation directory sit at fixed paths beside the key file
// (docs/key-file.md).
type Error struct {
	Class  error  // the failure's sentinel, such as ErrUnsafeKeyFile; nil where it has none
	cause  *cause // behind Unwrap, so no rendering of this struct carries it
	File   string // "key file", "lock file", "key directory" or "rotation directory"
	detail string
	owner  bool // the file belongs to another user than the app's
}

func (e *Error) Error() string {
	msg := "sealed"
	if e.Class != nil {
		msg = e.Class.Error()
	}
	// A class's text names the key file already.
	if e.File != "" && (e.Class == nil || e.File != fileKey) {
		msg += ": " + e.File
	}
	if e.detail != "" {
		msg += ": " + e.detail
	}
	if reason := reasonOf(causeOf(e.cause)); reason != "" {
		msg += ": " + reason
	}
	return msg
}

// Unwrap returns the class and the cause, so errors.Is matches the class and
// the cause's sentinels and errno. errors.As reaches the operating system's
// error only where it names the caller's own path, the key file's or its
// directory's: a cause naming a path sealed derived, the lock file, the
// rotation directory and its files, a write's temporary file or the key
// directory's parent, is reduced to its sentinels and errno (reduce).
func (e *Error) Unwrap() []error {
	out := make([]error, 0, 2)
	if e.Class != nil {
		out = append(out, e.Class)
	}
	if err := causeOf(e.cause); err != nil {
		out = append(out, err)
	}
	return out
}

// cause holds a failed operation's cause behind a pointer. fmt renders an
// interface field's contents, so a cause kept in the error struct itself
// reaches %#v on the pointer, %+v on the dereferenced value and a slog
// handler given either; behind this holder each renders an address.
type cause struct{ err error }

func causeOf(c *cause) error {
	if c == nil {
		return nil
	}
	return c.err
}

// place is a file an Error concerns: its kind, its path, inside the
// rotation directory its name there ("record", "copy before-<id>"), which
// opens the detail, and whether a cause there can name a path sealed
// derived rather than the caller's own.
type place struct {
	file    string
	item    string
	path    string
	derived bool
}

func keyFileAt(path string) place  { return place{file: fileKey, path: path} }
func lockFileAt(path string) place { return place{file: fileLock, path: path, derived: true} }
func keyDirAt(path string) place   { return place{file: fileKeyDir, path: path} }

// rotationAt is the rotation directory, or the file in it named item, at
// path: a path sealed derived from the key file's.
func rotationAt(path, item string) place {
	return place{file: fileRotation, item: item, path: path, derived: true}
}

// keyWriteAt is the key file at path as a write reaches it: through a
// temporary file filesafe names beside it and a rename, so its OS errors
// name a derived path.
func keyWriteAt(path string) place { return place{file: fileKey, path: path, derived: true} }

// err is the *Error for a failure at p: class, sealed's own detail, and the
// cause, either of the last two empty. A derived place's cause is reduced.
func (p place) err(class error, detail string, err error) *Error {
	switch {
	case p.item != "" && detail != "":
		detail = p.item + ": " + detail
	case p.item != "":
		detail = p.item
	}
	if p.derived {
		err = reduce(err)
	}
	e := &Error{Class: class, File: p.file, detail: detail}
	if err != nil {
		e.cause = &cause{err: err}
	}
	return e
}

// kept is every sentinel a reduced cause can still match: each of the
// filesafe release go.mod pins (a filesafe bump adds its new ones here), the
// io/fs, io and context ones its operations wrap, and sealed's own causes.
var kept = []error{
	filesafe.ErrEmptyPath, filesafe.ErrUnsafePath,
	filesafe.ErrInvalidArgument, filesafe.ErrFileTooLarge, filesafe.ErrSymlinkTarget,
	filesafe.ErrRaced, filesafe.ErrNotRegular, filesafe.ErrNotDirectory,
	filesafe.ErrNotOwned, filesafe.ErrLeaseHeld,
	filesafe.ErrModeNotStored, filesafe.ErrParentNotSynced, filesafe.ErrAborted,
	filesafe.ErrFileBusy, filesafe.ErrModeUnsupported,
	fs.ErrNotExist, fs.ErrPermission, fs.ErrExist, fs.ErrClosed,
	io.ErrUnexpectedEOF, context.Canceled, context.DeadlineExceeded,
	errClosed, errOtherDir,
}

// reduce cuts err, a cause that can name a path sealed derived, to the
// sentinels of kept it matches and each distinct syscall.Errno in it, in the
// order errors.Is visits them, so errors.Is still matches each while neither
// errors.As nor filesafe.FailedName reaches the path. A nil err, or one
// matching none, is nil.
func reduce(err error) error {
	if err == nil {
		return nil
	}
	var r []error
	for _, s := range kept {
		if errors.Is(err, s) {
			r = append(r, s)
		}
	}
	for _, errno := range errnos(err, nil) {
		r = append(r, errno)
	}
	if len(r) == 0 {
		return nil
	}
	return &reduced{errs: r}
}

// errnos appends to seen each syscall.Errno in err's tree that seen does
// not hold yet, in the order errors.Is visits the tree: a cause that joins
// two failures, such as a directory check's beside a lookup's, keeps both.
func errnos(err error, seen []syscall.Errno) []syscall.Errno {
	if errno, ok := err.(syscall.Errno); ok && !slices.Contains(seen, errno) {
		seen = append(seen, errno)
	}
	for _, c := range children(err) {
		seen = errnos(c, seen)
	}
	return seen
}

// namesOnly reports whether own is the one path a caller can read out of
// err's tree, through an *fs.PathError, an *os.LinkError or
// filesafe.FailedName.
func namesOnly(err error, own string) bool {
	for _, name := range namesIn(err, nil) {
		if name != own {
			return false
		}
	}
	return true
}

// namesIn appends to names every path err's tree hands back, in the order
// errors.As visits it.
func namesIn(err error, names []string) []string {
	if name, ok := filesafe.FailedName(err); ok {
		names = append(names, name)
	}
	switch e := err.(type) {
	case *fs.PathError:
		names = append(names, e.Path)
	case *os.LinkError:
		names = append(names, e.Old, e.New)
	}
	for _, c := range children(err) {
		names = namesIn(c, names)
	}
	return names
}

// children is what err unwraps to.
func children(err error) []error {
	switch u := err.(type) {
	case interface{ Unwrap() []error }:
		return u.Unwrap()
	case interface{ Unwrap() error }:
		if c := u.Unwrap(); c != nil {
			return []error{c}
		}
	}
	return nil
}

// reduced is a cause cut to its sentinels and errnos, each a fixed text. Its
// list is unexported and Unwrap hands back a copy, so no caller can change a
// later match.
type reduced struct{ errs []error }

func (r *reduced) Error() string {
	texts := make([]string, len(r.errs))
	for i, err := range r.errs {
		texts[i] = err.Error()
	}
	return strings.Join(texts, ": ")
}

func (r *reduced) Unwrap() []error { return slices.Clone(r.errs) }

// reasons are fixed phrases for the causes whose class an errno beside them
// would hide: filesafe's verdicts on what a path names come first.
var reasons = []struct {
	err    error
	reason string
}{
	{filesafe.ErrSymlinkTarget, "a symlink"},
	{filesafe.ErrNotRegular, "not a regular file"},
	{filesafe.ErrNotDirectory, "not a directory"},
	{filesafe.ErrNotOwned, "not owned by the effective uid"},
	{filesafe.ErrModeNotStored, "the filesystem did not store the mode"},
	{filesafe.ErrModeUnsupported, "file modes are not supported on this platform"},
	{filesafe.ErrLeaseHeld, "lease held by another holder"},
	{filesafe.ErrParentNotSynced, "parent directory not synced"},
	{filesafe.ErrFileTooLarge, "file too large"},
	{filesafe.ErrRaced, "changed between the check and the open"},
	{filesafe.ErrEmptyPath, "empty path"},
	{filesafe.ErrUnsafePath, "unsafe path"},
	{errOtherDir, "not the key directory this KeyFile opened"},
}

// laterReasons are fixed phrases for the causes an errno names better.
var laterReasons = []struct {
	err    error
	reason string
}{
	{context.Canceled, "canceled"},
	{context.DeadlineExceeded, "context deadline exceeded"},
	{io.ErrUnexpectedEOF, "cut short during the read"},
	{fs.ErrNotExist, "not found"},
	{fs.ErrPermission, "permission denied"},
	{fs.ErrExist, "already exists"},
	{fs.ErrClosed, "file already closed"},
}

// reasonOf is the reason a message renders for err: a fixed phrase where
// reasons has one, else slogx.Reason's, else a phrase from laterReasons, else
// "". A foreign error's text can hold a path, so it never reaches a message.
func reasonOf(err error) string {
	if err == nil {
		return ""
	}
	for _, r := range reasons {
		if errors.Is(err, r.err) {
			return r.reason
		}
	}
	if reason := slogx.Reason(err); reason != "" {
		return reason
	}
	for _, r := range laterReasons {
		if errors.Is(err, r.err) {
			return r.reason
		}
	}
	return ""
}
