package filesafe

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"reflect"
	"syscall"

	"github.com/cplieger/go/filesafe/internal/osreason"
)

var (
	// ErrEmptyPath is returned when a path argument is empty.
	ErrEmptyPath = errors.New("filesafe: empty path")
	// ErrUnsafePath is returned when a path fails the local safety check, and
	// when a function is given a nil *os.Root or *os.File: every function
	// taking one refuses nil with an error matching it.
	ErrUnsafePath = errors.New("filesafe: unsafe path")
	// ErrInvalidArgument is returned for an argument no call could mean: a
	// non-positive sweep maxAge, a negative read maxBytes, WithMode(0),
	// WithDataMode(0) or WithMkdirMode(0), WithOwner where it cannot apply,
	// and a nil reader or walk function. Nothing is created or removed first.
	// Match with errors.Is.
	ErrInvalidArgument = errors.New("filesafe: invalid argument")
	// ErrFileTooLarge is returned when a file exceeds the ReadBounded /
	// ReadBoundedFile size limit, or content exceeds a WithMaxBytes write cap
	// (there it may arrive wrapped, sometimes inside a *WriteError; match with
	// errors.Is). For the sizes, errors.As a *FileTooLargeError.
	ErrFileTooLarge = errors.New("filesafe: file too large")
	// ErrSymlinkTarget is returned when the target path is a symlink, which
	// every write entry point, OpenRegularNoFollow, OpenRegularInRootNoFollow,
	// the private and data directory forms and the lease functions refuse, and
	// by OpenParentInRoot (so RemoveFileInRoot) for a symlinked ancestor.
	ErrSymlinkTarget = errors.New("filesafe: target is a symlink")
	// ErrRaced is returned when a name changed between a check and the act
	// after it: by OpenRegularInRootNoFollow, the directory ensures and rooted
	// checks, SyncDirInRoot, the lease functions (also for a lock file no
	// longer at the name, instead of ErrLeaseHeld for one), OpenParentInRoot
	// (so RemoveFileInRoot), and a write or probe whose mkdir-made level was
	// then gone, not a directory, another one or, under WithMkdirMode, not
	// empty. A retry is the sane response, unlike ErrSymlinkTarget, a permanent
	// verdict about what is at the name. Match with errors.Is.
	ErrRaced = errors.New("filesafe: path changed between the check and the open")
	// ErrNotRegular is returned when a name resolves to something other than a
	// regular file, which ReadBounded, ReadBoundedInRoot, the OpenRegular
	// functions, RemoveFileInRoot, every write entry point, CheckDataFile and
	// the lease functions refuse. Match with errors.Is; for the mode,
	// errors.As a *NotRegularError.
	ErrNotRegular = errors.New("filesafe: not a regular file")
	// ErrNotDirectory is returned by the private and data directory forms when
	// the name is occupied by something other than a directory, and by
	// OpenParentInRoot for an ancestor of the name that is neither a directory
	// nor a symlink. Match with errors.Is; for the mode, errors.As a
	// *NotDirectoryError.
	ErrNotDirectory = errors.New("filesafe: not a directory")
	// ErrNotOwned is returned by the private and data directory forms,
	// CheckDataFile and the lease functions when the object's owner is not the
	// expected one (the effective uid, or WithOwner's uid) or could not be
	// determined, wrapping the permission error when that owner's mode refused
	// the lookup or open. Match with errors.Is; for the uids, errors.As a
	// *NotOwnedError.
	ErrNotOwned = errors.New("filesafe: not owned by the expected uid")
	// ErrModeTooOpen was the refusal of a private directory or key file whose
	// mode or access-control list granted wider access than its owner's.
	//
	// Deprecated: no function returns it; reach is reported as a *Reach. The
	// declaration stays for code that still names it and goes at the next
	// major version.
	ErrModeTooOpen = errors.New("filesafe: wider access than a private file or directory allows")
	// ErrLeaseHeld is returned by TryLease and TrySharedLease while another
	// holder has the lease, and by AcquireLease and AcquireSharedLease when ctx
	// ended while it did, wrapping the context's error. Match with errors.Is.
	ErrLeaseHeld = errors.New("filesafe: lease held by another holder")
	// ErrModeNotStored is returned when the mode read back after a chmod does
	// not match what was requested, a mount property rather than a permission
	// error: by EnforceMode and by a write or probe under WithMkdirMode. Match
	// with errors.Is; for both modes, errors.As a *ModeNotStoredError.
	ErrModeNotStored = errors.New("filesafe: filesystem did not store the requested mode")
	// ErrParentNotSynced is returned by EnsurePrivateDir and EnsureDataDir
	// when dir's parent could not be opened for its sync, an unreadable
	// parent aside, or fsynced, and by EnsurePrivateDirInRoot and
	// EnsureDataDirInRoot when the parent they hold could not be fsynced;
	// unlike their other errors, a retry is safe (PrivateDirResult). Match
	// with errors.Is.
	ErrParentNotSynced = errors.New("filesafe: parent directory not synced")
	// ErrAborted is returned by PendingFile.Commit when the pending file was
	// already aborted by a prior Cleanup or Close.
	ErrAborted = errors.New("filesafe: pending file aborted")
	// ErrFileBusy is returned on Windows when the replace was refused through
	// every retry, or the context ended while waiting to retry. It arrives
	// inside a *WriteError with PhaseRename, wrapping the last refusal's
	// syscall.Errno (and the context error, if any): ERROR_SHARING_VIOLATION
	// or ERROR_LOCK_VIOLATION means another handle held the file, while
	// ERROR_ACCESS_DENIED is either such a handle or an ACL refusal, which
	// Windows reports the same way. Match with errors.Is.
	ErrFileBusy = errors.New("filesafe: target in use or access denied")
	// ErrModeUnsupported is returned on Windows, where Go's chmod only sets the
	// read-only attribute, by EnforceMode, the private and data forms, the
	// lease functions and any write or probe given a nonzero WithMode,
	// WithDataMode or WithMkdirMode, before anything is created. The *InRoot lease forms return it on macOS and the
	// BSDs too, where package syscall has no openat(2); it wraps
	// errors.ErrUnsupported in both cases. Match with errors.Is.
	ErrModeUnsupported = errors.New("filesafe: file modes are not supported on this platform")
)

// pathBearing reports whether err's chain holds one of the standard
// library's three path-rendering shapes, whose own text names the file the
// call was about.
func pathBearing(err error) bool {
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		return true
	}
	if _, ok := errors.AsType[*os.LinkError](err); ok {
		return true
	}
	_, ok := errors.AsType[*os.SyscallError](err)
	return ok
}

// osFailure reports whether err is an operating-system failure a refusal
// names: one of pathBearing's shapes, or a cause already reduced from one at
// its source (a syscall.Errno, or the fixed text of a reducedError).
func osFailure(err error) bool {
	if pathBearing(err) {
		return true
	}
	if _, ok := errors.AsType[syscall.Errno](err); ok {
		return true
	}
	_, ok := errors.AsType[*reducedError](err)
	return ok
}

// nameOSErr gives an operating-system failure this package hands back the
// redacting wrapper, so no public refusal renders the path while errors.Is,
// errors.As and FailedName still reach the cause. It is for a cause whose path
// errors name only the caller's own name, as passed and cleaned; a cause
// naming anything this package derived goes through derivedErr. Only this
// package's own named error passes through as the outermost value: a join or
// %w wrapper around one can render a path on another branch, so it is wrapped
// whole.
func nameOSErr(name, detail string, err error) error {
	if _, named := err.(namedError); named || !osFailure(err) {
		return err
	}
	return &NameError{name: new(name), Detail: detail, cause: holdCause(err)}
}

// derivedErr is nameOSErr for a failure on a name this package derived: a
// temp or probe file, a lock file's staging name, a computed parent, ancestor
// or path component, a directory entry a walk found, or a descriptor this
// package opened, whose name joins root.Name() or adds ".". The cause is
// reduced (ReduceOSError), so errors.As reaches no path while errors.Is still
// matches it, fs.ErrClosed included (security.md: a derived path is reduced
// before it is wrapped).
func derivedErr(name, detail string, err error) error {
	if _, named := err.(namedError); named || !osFailure(err) {
		return err
	}
	return &NameError{name: new(name), Detail: detail, cause: holdCause(ReduceOSError(err))}
}

// leafPathErr renames a leaf operation's *fs.PathError from the base the pin
// saw to the whole name the caller gave.
func leafPathErr(err error, clean string) error {
	if pErr, ok := errors.AsType[*fs.PathError](err); ok {
		return &fs.PathError{Op: pErr.Op, Path: clean, Err: pErr.Err}
	}
	return err
}

// callerPath replaces err, whose first path error names a spelling of the
// caller's name this package made (dirOpenName's appended separator), by a
// copy of that error carrying the name as the caller gave it, its cause
// reduced, so errors.As reaches no other spelling. An err with no path error
// comes back as it is.
func callerPath(name string, err error) error {
	pe, ok := errors.AsType[*fs.PathError](err)
	if !ok {
		return err
	}
	return &fs.PathError{Op: pe.Op, Path: name, Err: ReduceOSError(pe.Err)}
}

// ReduceOSError returns the syscall.Errno held by the first *fs.PathError,
// *os.LinkError or *os.SyscallError that errors.As would find in err's tree.
// When that type's cause holds no errno, it returns an error with fixed text
// that errors.Is matches as the cause does, and through which neither
// errors.As nor Unwrap reaches the cause. A nil one of those types, or one
// with no cause, gives "filesafe: operating-system error" and matches no
// error. err comes back unchanged when its tree holds none of these types,
// and nil stays nil. It is for a path the caller derived, such as a lock file.
func ReduceOSError(err error) error {
	node := firstPathType(err)
	if node == nil {
		return err
	}
	cause := causeOf(node)
	if errno, ok := errors.AsType[syscall.Errno](cause); ok {
		return errno
	}
	return &reducedError{text: reducedText(cause), match: func(target error) bool { return errors.Is(cause, target) }}
}

// reducedError is a cause that holds no errno, reduced to fixed text. Only
// its matcher holds the cause, so fmt, encoding and errors.As cannot reach it.
type reducedError struct {
	match func(error) bool
	text  string
}

func (e *reducedError) Error() string { return e.text }

func (e *reducedError) Is(target error) bool { return e.match(target) }

// reducedTexts holds the texts a reduced cause renders: the first sentinel it
// matches decides, and each text is that sentinel's own.
var reducedTexts = []struct {
	err  error
	text string
}{
	{fs.ErrInvalid, "invalid argument"},
	{fs.ErrPermission, "permission denied"},
	{fs.ErrExist, "file already exists"},
	{fs.ErrNotExist, "file does not exist"},
	{fs.ErrClosed, "file already closed"},
	{errors.ErrUnsupported, "unsupported operation"},
	{os.ErrDeadlineExceeded, "i/o timeout"},
}

// rootEscape is the text of os.Root's refusal of a name that leads out of it
// (os/file.go, errPathEscapes), a value the standard library does not export.
const rootEscape = "path escapes from parent"

// plainError is the type errors.New makes. A cause of another type is never asked
// for its text, since that method may crash, such as on a nil pointer.
var plainError = reflect.TypeOf(errors.New(""))

func reducedText(cause error) string {
	if reflect.TypeOf(cause) == plainError && cause.Error() == rootEscape {
		return rootEscape
	}
	for _, r := range reducedTexts {
		if errors.Is(cause, r.err) {
			return r.text
		}
	}
	return "filesafe: operating-system error"
}

// firstPathType returns the first *fs.PathError, *os.LinkError or
// *os.SyscallError in err's tree, in errors.As's order, As methods included,
// and nil for none. A nil pointer of those types counts as found.
func firstPathType(err error) error {
	for err != nil {
		switch err.(type) {
		case *fs.PathError, *os.LinkError, *os.SyscallError:
			return err
		}
		if node := asPathType(err); node != nil {
			return node
		}
		switch u := err.(type) {
		case interface{ Unwrap() error }:
			err = u.Unwrap()
		case interface{ Unwrap() []error }:
			for _, e := range u.Unwrap() {
				if node := firstPathType(e); node != nil {
					return node
				}
			}
			return nil
		default:
			return nil
		}
	}
	return nil
}

func asPathType(err error) error {
	as, ok := err.(interface{ As(any) bool })
	if !ok {
		return nil
	}
	if pe := new(*fs.PathError); as.As(pe) {
		return *pe
	}
	if le := new(*os.LinkError); as.As(le) {
		return *le
	}
	if se := new(*os.SyscallError); as.As(se) {
		return *se
	}
	return nil
}

func causeOf(node error) error {
	switch e := node.(type) {
	case *fs.PathError:
		if e != nil {
			return e.Err
		}
	case *os.LinkError:
		if e != nil {
			return e.Err
		}
	case *os.SyscallError:
		if e != nil {
			return e.Err
		}
	}
	return nil
}

// namedError is implemented by every error type here that refused a name.
// FailedName reads it through any wrapping.
type namedError interface{ failedName() string }

// unboxName reads a refused name, "" for none. Each type holds it behind a
// pointer because %#v prints an unexported string field's value, but only
// the address of a pointer.
func unboxName(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// FailedName returns the path, root-relative name or path component the
// refusal in err was about, and whether err holds one: it reaches
// *NameError, *WriteError, *NotRegularError, *NotDirectoryError,
// *NotOwnedError and *ModeNotStoredError through
// errors.As, so one call covers every refusal this package reports about a
// name. No rendering of the error holds the name (see NameError), so this and
// each type's Name method are the way to it. *FileTooLargeError is about two
// byte counts and holds none.
func FailedName(err error) (string, bool) {
	var named namedError
	if errors.As(err, &named) {
		return named.failedName(), true
	}
	return "", false
}

// NameError reports a refusal about one name: a path, a root-relative name
// or a single path component, with the class that refused it and the cause
// underneath.
//
// Error(), json.Marshal and every fmt verb of it or a copy NEVER render the
// name or the cause, whose path error names the path: a configured path can
// carry a secret (/run/secrets/<token>/x.json). Name and FailedName read the
// name back, and errors.Is and errors.As reach the cause.
type NameError struct {
	// Class is the sentinel this refusal matches, or another typed error of
	// this package carrying the verdict's diagnostic. Its text opens the
	// message, and a nil Class renders "filesafe" in its place.
	Class error
	cause *causeHolder
	name  *string
	// Detail is this package's own fixed reason, never a value it read.
	Detail string
}

// Error renders Class's text, Detail and the operating system's reason,
// skipping the empty ones. It renders neither the name nor the cause's own
// text.
func (e *NameError) Error() string {
	msg := "filesafe"
	if e.Class != nil {
		msg = e.Class.Error()
	}
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	if reason := osreason.Reason(e.cause.unwrap()); reason != "" {
		msg += ": " + reason
	}
	return msg
}

// Format writes Error at every verb. Its value receiver makes fmt call it
// for a copy too, which would otherwise print the struct's fields.
func (e NameError) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, e.Error()) }

// Unwrap returns the non-nil of Class and the cause, so errors.Is matches
// the class and the cause's sentinels alike, and errors.As reaches the
// cause.
func (e *NameError) Unwrap() []error {
	errs := make([]error, 0, 2)
	if e.Class != nil {
		errs = append(errs, e.Class)
	}
	if cause := e.cause.unwrap(); cause != nil {
		errs = append(errs, cause)
	}
	return errs
}

// Name returns the path, root-relative name or component refused, cleaned.
func (e *NameError) Name() string { return unboxName(e.name) }

func (e *NameError) failedName() string { return e.Name() }

// WritePhase identifies which step of an atomic write failed. Each value
// appears only on a WriteError. A parent-directory fsync failure is not in
// this enum; it is surfaced via Result.Durable instead.
type WritePhase int

const (
	// PhaseTempCreate indicates failure opening the destination for writing:
	// opening the target's parent directory (the absolute-path entry points
	// open it as an *os.Root), creating the temp file inside it, or, under a
	// mode option, setting the new temp's mode before any data is written.
	PhaseTempCreate WritePhase = iota + 1
	// PhaseTempWrite indicates failure writing to the temp file.
	PhaseTempWrite
	// PhaseTempChmod indicates failure setting WithMode's or WithDataMode's
	// final mode on the written temp file; it occurs only under those options.
	PhaseTempChmod
	// PhaseTempSync indicates failure syncing the temp file.
	PhaseTempSync
	// PhaseTempClose indicates failure closing the temp file.
	PhaseTempClose
	// PhaseRename indicates failure renaming temp to the final path. Unlike
	// every earlier phase it leaves publication unknown: the rename can fail
	// after it took effect, so the destination may hold the new file, the old
	// one, nothing, or a version another writer published before a read. A
	// caller whose next step depends on the contents reads the destination
	// back under its own concurrency protocol; seeing the intended bytes
	// establishes the current contents only.
	PhaseRename
)

// String names the phase in the words a WriteError's message uses.
func (p WritePhase) String() string {
	switch p {
	case PhaseTempCreate:
		return "create temp file"
	case PhaseTempWrite:
		return "write temp file"
	case PhaseTempChmod:
		return "chmod temp file"
	case PhaseTempSync:
		return "sync temp file"
	case PhaseTempClose:
		return "close temp file"
	case PhaseRename:
		return "rename to final path"
	default:
		return "unknown phase"
	}
}

// WriteError wraps a failure inside an atomic write, once its temp file is
// being created, with the phase that failed. Every phase before PhaseRename
// left the final path untouched; PhaseRename's doc owns what it leaves
// unknown. A refusal before the temp file, and the two barrier failures after
// staging (a done context, a WithMaxBytes cap the staged size exceeds), are a
// *NameError or a plain error matching its sentinel. No rendering of it holds
// the name or the cause; errors.As reaches the cause.
type WriteError struct {
	cause *causeHolder
	name  *string
	// Phase is the step of the write that failed.
	Phase WritePhase
}

// Error renders "filesafe: <phase>: <reason>", where reason is the text of the
// first syscall.Errno in the cause's tree. It renders neither the name nor the
// cause's own text. A cause with no errno that is a *NotOwnedError,
// *NotRegularError, *NotDirectoryError, *ModeNotStoredError or
// *ModeTooOpenError renders that refusal's fixed reason, such as "not owned
// by the expected uid" for a staging temp another uid owns. A zero
// WriteError renders "no cause", and any other cause with no errno "no
// operating system reason".
func (e *WriteError) Error() string {
	msg := "filesafe: " + e.Phase.String()
	cause := e.cause.unwrap()
	if reason := osreason.Reason(cause); reason != "" {
		return msg + ": " + reason
	}
	if reason := ownReason(cause); reason != "" {
		return msg + ": " + reason
	}
	if cause == nil {
		return msg + ": no cause"
	}
	return msg + ": no operating system reason"
}

// ownReason is the fixed reason of a refusal type Error names, and "" for any
// other error.
func ownReason(err error) string {
	switch err.(type) { //nolint:errorlint // the cause itself, never one it wraps, decides the rendered text
	case *NotOwnedError:
		return "not owned by the expected uid"
	case *NotRegularError:
		return "not a regular file"
	case *NotDirectoryError:
		return "not a directory"
	case *ModeNotStoredError:
		return "filesystem did not store the requested mode"
	case *ModeTooOpenError:
		return "wider access than a private file or directory allows"
	}
	return ""
}

// Format writes Error at every verb, for a copy too, as NameError's does.
func (e WriteError) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, e.Error()) }

// Unwrap returns the failure, for errors.Is and errors.As.
func (e *WriteError) Unwrap() error { return e.cause.unwrap() }

// Name returns the destination this write targeted, the value Result.Path
// would have carried: the cleaned path, or root.Name() joined with the
// cleaned relative name for an *InRoot form. It is never rendered.
func (e *WriteError) Name() string { return unboxName(e.name) }

func (e *WriteError) failedName() string { return e.Name() }

// causeHolder keeps the cause of a NameError or WriteError out of fmt's walk
// of a value it cannot call Format on, such as a copy in a caller's
// unexported field: a pointer to it prints as an address, where the cause's
// own *fs.PathError would print its path. fmt follows one pointer for a verb it
// does not know, such as %s, so the cause stands behind two.
type causeHolder struct{ err *error }

// holdCause boxes err, and returns nil for a nil error so Unwrap keeps
// answering nil.
func holdCause(err error) *causeHolder {
	if err == nil {
		return nil
	}
	return &causeHolder{err: new(err)}
}

// unwrap returns the held error, and nil for no holder.
func (h *causeHolder) unwrap() error {
	if h == nil {
		return nil
	}
	return *h.err
}

// NotRegularError reports that a name resolved to something other than a
// regular file, and carries the mode that decided it.
//
// The mode is a DIAGNOSTIC a caller reports, and reading it out of a message
// string is not something a caller should have to do. Every producer here
// returns one, so a caller resolving a name once never has to stat the path a
// second time just to describe a refusal. It unwraps to ErrNotRegular, so
// errors.Is keeps matching for callers that only need the verdict.
type NotRegularError struct {
	name *string
	// Mode is the full FileMode of what was actually there. Type() names the
	// kind; the permission bits are kept because a caller reporting an
	// unexpected object usually wants both.
	Mode os.FileMode
}

// Error renders the verdict and the kind of file found; the name is read
// from Name or FailedName (see NameError).
func (e *NotRegularError) Error() string {
	return fmt.Sprintf("%s (type %s)", ErrNotRegular.Error(), e.Mode.Type())
}

// Unwrap returns ErrNotRegular, so errors.Is matches the verdict.
func (*NotRegularError) Unwrap() error { return ErrNotRegular }

// Name returns the path or root-relative name as the caller supplied it,
// cleaned.
func (e *NotRegularError) Name() string { return unboxName(e.name) }

func (e *NotRegularError) failedName() string { return e.Name() }

// notRegular is the one producer, so the refusal sites cannot drift in
// what they report.
func notRegular(name string, mode os.FileMode) error {
	return &NotRegularError{name: new(name), Mode: mode}
}

// ModeTooOpenError was the refusal of a private directory or key file whose
// mode or access-control list granted wider access than its owner's. It
// unwraps to ErrModeTooOpen.
//
// Deprecated: no function returns it; reach is reported as a *Reach. The
// declaration stays for code that still names it and goes at the next major
// version.
type ModeTooOpenError struct {
	name *string
	// Mode is what the check read from the open handle: the permission bits
	// plus setuid, setgid and sticky.
	Mode os.FileMode
	// Principals is the classes of principal besides the effective uid that the
	// object's access-control list grants access to, and zero when the mode
	// decided.
	Principals PrincipalClass
}

// Error renders the verdict and the mode found, in chmod(1) octal, and for a
// list grant the classes it names and the fix.
func (e *ModeTooOpenError) Error() string {
	if e.Principals != 0 {
		return fmt.Sprintf("%s (mode %s; access-control list grants %s; remove the grant)",
			ErrModeTooOpen.Error(), octalMode(e.Mode), e.Principals)
	}
	return fmt.Sprintf("%s (mode %s)", ErrModeTooOpen.Error(), octalMode(e.Mode))
}

// Unwrap returns ErrModeTooOpen, so errors.Is matches the verdict.
func (*ModeTooOpenError) Unwrap() error { return ErrModeTooOpen }

// Name returns the path or root-relative name as the caller supplied it,
// cleaned.
func (e *ModeTooOpenError) Name() string { return unboxName(e.name) }

// NotDirectoryError reports that a name resolved to something other than a
// directory, and carries the mode that decided it. It unwraps to
// ErrNotDirectory.
type NotDirectoryError struct {
	name *string
	// Mode is the full FileMode of what was there. Type() names a special
	// file's kind and is 0 for a regular file, which has no type bits.
	Mode os.FileMode
}

// Error renders the verdict and the kind of file found.
func (e *NotDirectoryError) Error() string {
	kind := e.Mode.Type().String()
	if e.Mode.IsRegular() {
		kind = "regular file"
	}
	return fmt.Sprintf("%s (type %s)", ErrNotDirectory.Error(), kind)
}

// Unwrap returns ErrNotDirectory, so errors.Is matches the verdict.
func (*NotDirectoryError) Unwrap() error { return ErrNotDirectory }

// Name returns the path, root-relative name or path component checked,
// cleaned.
func (e *NotDirectoryError) Name() string { return unboxName(e.name) }

func (e *NotDirectoryError) failedName() string { return e.Name() }

// notDirectory is the one producer, so the refusal sites cannot drift in
// what they report.
func notDirectory(name string, mode os.FileMode) error {
	return &NotDirectoryError{name: new(name), Mode: mode}
}

// NotOwnedError reports that a directory, a key or data file, or a lock file
// is not owned by the uid the check expected, and carries the uids involved.
// It unwraps to ErrNotOwned.
type NotOwnedError struct {
	name *string
	// Owner is the uid that owns Name, or -1 when it could not be determined.
	// A uid is never negative, on 32-bit platforms too.
	Owner int64
	// EUID is the effective uid of the calling process.
	EUID int64
	// ExpectedUID is the uid Owner was compared with: EUID, or WithOwner's
	// uid.
	ExpectedUID int64
}

// Error renders the verdict, the owner and the expected uid, named the
// effective uid when it is one.
func (e *NotOwnedError) Error() string {
	if e.Owner < 0 {
		return ErrNotOwned.Error() + ": ownership could not be determined"
	}
	want := "uid"
	if e.ExpectedUID == e.EUID {
		want = "the effective uid"
	}
	return fmt.Sprintf("%s: owned by uid %d, want %s %d; its owner could replace the checked path",
		ErrNotOwned.Error(), e.Owner, want, e.ExpectedUID)
}

// Unwrap returns ErrNotOwned, so errors.Is matches the verdict.
func (*NotOwnedError) Unwrap() error { return ErrNotOwned }

// Name returns the path or root-relative name checked, cleaned, as the caller
// supplied it.
func (e *NotOwnedError) Name() string { return unboxName(e.name) }

func (e *NotOwnedError) failedName() string { return e.Name() }

// ModeNotStoredError reports that the mode read back after a chmod is not
// the one requested, and carries both. It unwraps to ErrModeNotStored.
type ModeNotStoredError struct {
	name *string
	// Requested and Stored hold the permission bits plus setuid, setgid and
	// sticky: what was asked for, and what the filesystem kept.
	Requested, Stored os.FileMode
}

// Error renders the verdict and both modes in chmod(1) octal.
func (e *ModeNotStoredError) Error() string {
	return fmt.Sprintf("%s: asked for %s, filesystem stored %s",
		ErrModeNotStored.Error(), octalMode(e.Requested), octalMode(e.Stored))
}

// Unwrap returns ErrModeNotStored, so errors.Is matches the verdict.
func (*ModeNotStoredError) Unwrap() error { return ErrModeNotStored }

// Name returns the file or directory as it was opened, cleaned.
func (e *ModeNotStoredError) Name() string { return unboxName(e.name) }

func (e *ModeNotStoredError) failedName() string { return e.Name() }

// FileTooLargeError reports content over a size cap, and carries the cap and
// the size that crossed it. It unwraps to ErrFileTooLarge.
type FileTooLargeError struct {
	// Size is how large the content was found or would have grown: the
	// stat size of a file read or committed, the size a rejected write or
	// truncate would have reached, or Limit+1 for a file that grew past
	// Limit during a read. A file read or committed holds at least Size
	// bytes; nothing holds the size a rejected write or truncate asked for.
	Size int64
	// Limit is the cap: ReadBounded's maxBytes or WithMaxBytes.
	Limit int64
}

// Error renders the verdict and both sizes.
func (e *FileTooLargeError) Error() string {
	return fmt.Sprintf("%s: %d bytes (max %d)", ErrFileTooLarge.Error(), e.Size, e.Limit)
}

// Unwrap returns ErrFileTooLarge, so errors.Is matches the verdict.
func (*FileTooLargeError) Unwrap() error { return ErrFileTooLarge }
