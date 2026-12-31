package envx

import (
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/core/masked"
)

// MissingError reports a required environment variable that is unset or
// empty; from a secret call, both KEY and KEY_FILE unset, since a set but
// empty secret variable is an error of its own. It carries the key so a
// caller can aggregate several missing variables into one startup failure.
type MissingError struct {
	// Key is the environment variable name that was required.
	Key Key
	fix missingFix
}

// missingFix is which variables a MissingError tells the operator to set.
type missingFix int

// The zero missingFix is Require's, or that of a MissingError an app built:
// no fix beyond the name.
const (
	fixEither missingFix = iota + 1 // a secret call: KEY or KEY_FILE
	fixKey                          // a file-only secret call, whose Key is KEY_FILE
)

// Error implements the error interface. From a secret call it ends with the
// variables the call reads, as "; set API_KEY or API_KEY_FILE". A zero Key
// panics, as in every getter.
func (e *MissingError) Error() string {
	e.Key.validate()
	msg := "required environment variable is missing: " + e.Key.name
	switch e.fix {
	case fixEither:
		msg += "; set " + e.Key.name + " or " + e.Key.file().name
	case fixKey:
		msg += "; set " + e.Key.name
	}
	return msg
}

// Require returns the value of the environment variable key, or a
// *MissingError when it is unset or empty. It returns an error rather than
// exiting so the caller controls startup failure (collect every missing key,
// log through the configured handler, then exit once).
func Require(key Key) (string, error) {
	return Source{}.Require(key)
}

// MaxSecretFileBytes is the largest secret file the secret calls accept, 1 MiB;
// the read takes one byte more to see an overrun, and a larger file is
// ErrSecretFileTooLarge or ErrSecretFileGrew. The cap guards against a
// variable pointing at a runaway log.
const MaxSecretFileBytes = 1 << 20

// The failure classes of a present KEY_FILE, matched with errors.Is. Every
// error the secret calls return for one wraps exactly one of them or
// ErrBlankSecret, so a caller can say why the file failed without matching
// error text.
var (
	// ErrBlankSecretFilePath means KEY_FILE was present but empty or
	// whitespace only, whatever KEY holds, except that a FileOnly read refuses
	// a non-empty KEY first.
	ErrBlankSecretFilePath = errors.New("envx: secret file path is blank")
	// ErrSecretFilePathRejected means KEY_FILE was not clean or had a ".."
	// component.
	ErrSecretFilePathRejected = errors.New("envx: secret file path rejected")
	// ErrSecretFileTooLarge means the file was over MaxSecretFileBytes when
	// opened.
	ErrSecretFileTooLarge = errors.New("envx: secret file exceeds the size limit")
	// ErrSecretFileGrew means the file grew past MaxSecretFileBytes during the
	// read, which would otherwise have returned it cut short.
	ErrSecretFileGrew = errors.New("envx: secret file grew past the size limit during read")
	// ErrSecretFileUnreadable means the open, stat, read or close failed, or
	// the path led nowhere, or to a FIFO, a directory or a device. Of the
	// failed call's error, envx keeps only the first syscall.Errno in it,
	// whose value errors.As and the message show, and each of fs.ErrNotExist,
	// fs.ErrPermission, fs.ErrExist, fs.ErrInvalid, fs.ErrClosed and
	// os.ErrDeadlineExceeded it matches, for errors.Is, dropping its text,
	// fields and other types.
	ErrSecretFileUnreadable = errors.New("envx: secret file could not be read")
	// ErrSecretFileNotPrivate means an OwnerOnlyFile read found the file
	// reachable by a user other than the app's, owned by another user, or
	// of a reach it could not prove.
	ErrSecretFileNotPrivate = errors.New("envx: secret file is not private")
)

// osReasons are the standard reasons a failed file call can hold that carry
// no path and no file byte, the ones a secret file error keeps.
var osReasons = [...]error{fs.ErrNotExist, fs.ErrPermission, fs.ErrExist, fs.ErrInvalid, fs.ErrClosed, os.ErrDeadlineExceeded}

// classifiedError is a KEY_FILE failure: its message, its class and, for an
// OS refusal, the reasons kept. Unwrap answers the class and the reasons, so
// errors.Is finds each.
type classifiedError struct {
	class   error
	msg     string
	reasons []error
}

// Error implements the error interface, returning the message unchanged.
func (e *classifiedError) Error() string { return e.msg }

// Unwrap reports the failure class and the reasons kept.
func (e *classifiedError) Unwrap() []error {
	return append([]error{e.class}, e.reasons...)
}

// secretRead is one secret call's key, whether it reads KEY_FILE alone, which
// decides the variables its errors may name, and whether it refuses a file
// that is not private.
type secretRead struct {
	key       Key
	fileOnly  bool
	ownerOnly bool
}

// fileKey is r's KEY_FILE.
func (r secretRead) fileKey() Key { return r.key.file() }

// fail reports r's KEY_FILE failure as the detail, then the fix the operator
// makes. The message names variables, a fileOnly read's KEY_FILE alone, and
// never the path, which is the secret itself when an operator sets KEY_FILE to
// the value by mistake (CWE-209).
func (r secretRead) fail(class error, detail, fix string, reasons ...error) error {
	subject := "secret " + r.key.name + " from "
	if r.fileOnly {
		subject = "secret from "
	}
	return &classifiedError{
		class:   class,
		reasons: reasons,
		msg:     subject + r.fileKey().name + ": " + detail + "; " + fix,
	}
}

// failKey reports r's KEY holding a value envx refuses, as fail does for
// KEY_FILE, never with the value.
func (r secretRead) failKey(class error, detail, fix string) error {
	return &classifiedError{class: class, msg: "secret " + r.key.name + ": " + detail + "; " + fix}
}

// pointFile is the fix for a KEY_FILE naming a file envx cannot use.
func (r secretRead) pointFile(file string) string {
	return "point " + r.fileKey().name + " at " + file
}

// unreadable reports a failed open, stat, read or close as the step envx ran
// and the reasons err holds, as "open: permission denied".
func (r secretRead) unreadable(step string, err error) error {
	var reasons []error
	guard("an error's Is, As or Unwrap", func() { reasons = reasonsIn(err) })
	text := "unrecognized reason"
	if len(reasons) > 0 {
		texts := make([]string, len(reasons))
		for i, reason := range reasons {
			texts[i] = reason.Error()
		}
		text = strings.Join(texts, ", ")
	}
	return r.fail(ErrSecretFileUnreadable, "secret file could not be read: "+step+": "+text,
		r.pointFile("a readable regular file"), reasons...)
}

// reasonsIn returns the reasons of err a secret file error keeps: the first
// syscall.Errno in its tree, then each osReasons entry it matches that the
// Errno does not, as ENOENT matches fs.ErrNotExist. Nothing else of err
// survives: another error's text, fields or type can hold the path or the
// bytes read (Plan 9's syscall.ErrorString can name the file), and an
// adapter's own error, such as a *MissingError, would mislead errors.As.
func reasonsIn(err error) []error {
	var reasons []error
	errno, hasErrno := errors.AsType[syscall.Errno](err)
	if hasErrno {
		reasons = append(reasons, errno)
	}
	for _, r := range osReasons {
		if errors.Is(err, r) && (!hasErrno || !errors.Is(errno, r)) {
			reasons = append(reasons, r)
		}
	}
	return reasons
}

// Secret returns a required secret as a [masked.Secret]. Without [FileOnly], a
// present KEY_FILE selects the file channel: the secret is that file, capped at
// MaxSecretFileBytes, minus one trailing line ending, and a KEY beside it is
// ignored with a warning. A link is followed, and a file
// everybody can reach logs a warning ([OwnerOnlyFile] refuses it). With
// KEY_FILE unset it is KEY as set; an unset KEY is a *MissingError, the only
// absence. A blank KEY_FILE is ErrBlankSecretFilePath, a blank value
// ErrBlankSecret. Errors return the zero Secret, end with their fix and name
// no path or content, but for the place where a broken link ends.
func Secret(key Key, opts ...SecretOption) (masked.Secret, error) {
	return Source{}.Secret(key, opts...)
}

// secretStatHook, when set by a test, runs after the Stat and before the size
// gate and the read: the window in which a writer can grow the file.
var secretStatHook func()

// openSecretFile opens r's secret file at path through s.Open, or by default
// with filesafe.OpenRegular, which follows a link and opens without blocking on a
// FIFO.
func (s Source) openSecretFile(r secretRead, path string) (f fs.File, err error) {
	if s.Open != nil {
		guard("Source.Open", func() { f, err = s.Open(path) })
		if err != nil {
			return nil, r.unreadable("open", err)
		}
		return f, nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, r.unreadable("open", err)
	}
	file, _, err := filesafe.OpenRegular(abs)
	link, broken := errors.AsType[*filesafe.BrokenLinkError](err)
	switch {
	case broken:
		// The setting named a link that exists, so it holds a path and no secret.
		return nil, r.fail(ErrSecretFileUnreadable,
			"secret file could not be read: it is a link, and "+strconv.Quote(link.Target())+" on its way is not there",
			"mount or restore it", reasonsIn(err)...)
	case errors.Is(err, filesafe.ErrNotRegular):
		return nil, r.notRegular()
	case err != nil:
		return nil, r.unreadable("open", err)
	}
	return file, nil
}

// notRegular reports a KEY_FILE naming a FIFO, a directory or a device.
func (r secretRead) notRegular() error {
	return r.fail(ErrSecretFileUnreadable, "secret file could not be read: not a regular file",
		r.pointFile("a readable regular file"))
}

// checkPrivate judges, before any byte is read, who can reach the file f is
// open on: a file only its owner, or users and groups its mode or list
// admits, can reach passes, since the operator chose them. One everybody can
// reach, or whose reach cannot be shown, as for a file that is not an
// *os.File, logs one warning with filesafe's reach in words and the fix.
// ownerOnly refuses that file, one a group or a named user can reach, and one
// another user owns. A failed stat is an unreadable file.
func (r secretRead) checkPrivate(f fs.File) error {
	reason := "reach unproven"
	if file, ok := f.(*os.File); ok {
		judge := filesafe.ReachOf
		if r.ownerOnly {
			judge = filesafe.CheckDataFile
		}
		reach, err := judge(file)
		switch {
		case errors.Is(err, filesafe.ErrNotOwned):
			reason = "owned by another user"
		case err != nil:
			return r.unreadable("stat", err)
		case reach == nil:
			return nil
		case !r.ownerOnly && reach.Kind != filesafe.ReachUnproven && reach.Principals&(filesafe.PrincipalEveryone|filesafe.PrincipalOtherBits) == 0:
			return nil
		default:
			reason = reach.String()
		}
	}
	if r.ownerOnly {
		return r.fail(ErrSecretFileNotPrivate, "secret file is not private ("+reason+")",
			"make the file owned by the app's user and reachable by no one else")
	}
	slog.Warn("envx.secret.file_reachable", "key", r.key.name, "file_key", r.fileKey().name, "reason", reason,
		"detail", "run chown "+strconv.Itoa(os.Geteuid())+" and chmod 600 on the file, or move it to a disk that keeps file modes")
	return nil
}

// readSecretFile reads r's secret file at path, which checkPath has passed,
// through one handle, so the file whose type, size and privacy are checked is
// the one read. The content is returned only once the file has closed
// cleanly, since an opener may report a failed read only when it closes.
// Every call into the fs.File runs under guard, since an opener's file is the
// app's code; the *os.File checks call none of it.
func (s Source) readSecretFile(r secretRead, path string) (data []byte, err error) {
	f, err := s.openSecretFile(r, path)
	if err != nil {
		return nil, err
	}
	defer func() {
		var closeErr error
		guard("the secret file's Close", func() { closeErr = f.Close() })
		if closeErr != nil && err == nil {
			data, err = nil, r.unreadable("close", closeErr)
		}
	}()
	var info fs.FileInfo
	guard("the secret file's Stat", func() { info, err = f.Stat() })
	if err != nil {
		return nil, r.unreadable("stat", err)
	}
	var regular bool
	guard("the secret file's Mode", func() { regular = info.Mode().IsRegular() })
	if secretStatHook != nil {
		secretStatHook()
	}
	if !regular {
		return nil, r.notRegular()
	}
	var size int64
	guard("the secret file's Size", func() { size = info.Size() })
	if size > MaxSecretFileBytes {
		return nil, r.fail(ErrSecretFileTooLarge,
			"secret file exceeds the "+strconv.Itoa(MaxSecretFileBytes)+" byte limit",
			r.pointFile("the secret's own file"))
	}
	if refusal := r.checkPrivate(f); refusal != nil {
		return nil, refusal
	}
	guard("the secret file's Read", func() { data, err = io.ReadAll(io.LimitReader(f, MaxSecretFileBytes+1)) })
	if err != nil {
		return nil, r.unreadable("read", err)
	}
	// Re-check after reading: a file that grows between Stat and read would
	// otherwise pass the size gate and return silently truncated content.
	if len(data) > MaxSecretFileBytes {
		return nil, r.fail(ErrSecretFileGrew,
			"secret file grew past the "+strconv.Itoa(MaxSecretFileBytes)+" byte limit during read",
			r.pointFile("a file nothing is writing to"))
	}
	return data, nil
}
