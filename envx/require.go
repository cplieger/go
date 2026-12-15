package envx

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/cplieger/go/masked"
)

// MissingError reports a required environment variable that is unset or
// empty. It carries the key so a caller can aggregate several missing
// variables into one startup failure.
type MissingError struct {
	fix string // the variables to set, from a secret call; empty from Require
	// Key is the environment variable name that was required.
	Key Key
}

// Error implements the error interface. From a secret call it ends with the
// variables the call reads, as "; set API_KEY or API_KEY_FILE".
func (e *MissingError) Error() string {
	msg := "required environment variable is missing: " + string(e.Key)
	if e.fix != "" {
		msg += "; " + e.fix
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

// MaxSecretFileBytes is the largest secret file the secret calls read, 1 MiB;
// a larger one is ErrSecretFileTooLarge or ErrSecretFileGrew. Real secrets are
// tens of bytes; the cap guards against a variable pointing at a runaway log.
const MaxSecretFileBytes = 1 << 20

// The failure classes of a present KEY_FILE, matched with errors.Is. Every
// error the secret calls return for one wraps exactly one of them or
// ErrBlankSecret, so a caller can say why the file failed without matching
// error text.
var (
	// ErrBlankSecretFilePath means KEY_FILE was present but empty or
	// whitespace only, whatever KEY holds.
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
	// the path named a FIFO, a directory or a device. Of the failed call's
	// error, envx keeps only the first syscall.Errno in it, whose value
	// errors.As and the message show, and each of fs.ErrNotExist,
	// fs.ErrPermission, fs.ErrExist, fs.ErrInvalid, fs.ErrClosed and
	// os.ErrDeadlineExceeded it matches, for errors.Is, dropping its text,
	// fields and other types.
	ErrSecretFileUnreadable = errors.New("envx: secret file could not be read")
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

// secretRead is one secret call's key and whether it reads KEY_FILE alone,
// which decides the variables its errors may name.
type secretRead struct {
	key      Key
	fileOnly bool
}

// fileKey is r's KEY_FILE.
func (r secretRead) fileKey() Key { return secretFileKey(r.key) }

// fail reports r's KEY_FILE failure as the detail, then the fix the operator
// makes. The message names variables, a fileOnly read's KEY_FILE alone, and
// never the path, which is the secret itself when an operator sets KEY_FILE to
// the value by mistake (CWE-209).
func (r secretRead) fail(class error, detail, fix string, reasons ...error) error {
	subject := "secret " + string(r.key) + " from "
	if r.fileOnly {
		subject = "secret from "
	}
	return &classifiedError{
		class:   class,
		reasons: reasons,
		msg:     subject + string(r.fileKey()) + ": " + detail + "; " + fix,
	}
}

// failKey reports r's KEY holding a value envx refuses, as fail does for
// KEY_FILE, never with the value.
func (r secretRead) failKey(class error, detail, fix string) error {
	return &classifiedError{class: class, msg: "secret " + string(r.key) + ": " + detail + "; " + fix}
}

// pointFile is the fix for a KEY_FILE naming a file envx cannot use.
func (r secretRead) pointFile(file string) string {
	return "point " + string(r.fileKey()) + " at " + file
}

// unreadable reports a failed open, stat, read or close as the step envx ran
// and the reasons err holds, as "open: permission denied".
func (r secretRead) unreadable(step string, err error) error {
	reasons := reasonsIn(err)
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

// Secret returns a required secret as a [masked.Secret], which no printer
// shows; call Reveal where it is sent. A present KEY_FILE wins, and a set KEY
// beside a set KEY_FILE logs envx.secret.key_ignored once at WARN through
// slog's default logger, naming both variables. The secret is the file it
// names, read through one handle, capped at MaxSecretFileBytes, minus one
// trailing line ending; a blank KEY_FILE is ErrBlankSecretFilePath. Otherwise
// it is KEY as set, and an unset or empty KEY is a *MissingError, the only
// absence. A value with no visible character, from either channel, is
// ErrBlankSecret; visible content comes back verbatim, padding included. Every
// error returns the zero Secret and ends with its fix, naming variables, never
// the path or the content. KEY and KEY_FILE are read once each, before any
// open ([Source.Lookup]). [FileOnly] reads KEY_FILE alone.
func Secret(key Key, opts ...SecretOption) (masked.Secret, error) {
	return Source{}.Secret(key, opts...)
}

// secretStatHook, when set by a test, runs after the Stat and before the size
// gate and the read: the window in which a writer can grow the file.
var secretStatHook func()

// openSecretFile opens a secret file through s.Open, or read-only by default.
func (s Source) openSecretFile(path string) (fs.File, error) {
	if s.Open != nil {
		return s.Open(path)
	}
	// Non-blocking, so a FIFO with no writer cannot hang the open; symlinks are
	// followed, so a Kubernetes secret's ..data link still reaches its file.
	// SecretFilePath refused any path Clean would rewrite, so Clean is a no-op
	// backstop that gosec does not count as a G703 sanitizer, hence the nosec.
	f, err := os.OpenFile(filepath.Clean(path), os.O_RDONLY|openFlagNonblock, 0) // #nosec G703 -- SecretFilePath refuses a non-canonical path or a ".." component, so no traversal is reachable
	if err != nil {
		return nil, err
	}
	return f, nil
}

// readSecretFile reads r's secret file at path, which SecretFilePath has
// checked, through one handle, so the path cannot be swapped between the
// check and the read. The content is returned only once the file has closed
// cleanly, since an opener may report a failed read only when it closes.
func (s Source) readSecretFile(r secretRead, path string) (data []byte, err error) {
	f, err := s.openSecretFile(path)
	if err != nil {
		return nil, r.unreadable("open", err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			data, err = nil, r.unreadable("close", closeErr)
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return nil, r.unreadable("stat", err)
	}
	if secretStatHook != nil {
		secretStatHook()
	}
	if !info.Mode().IsRegular() {
		return nil, r.fail(ErrSecretFileUnreadable,
			fmt.Sprintf("secret file could not be read: not a regular file (mode %s)", info.Mode()),
			r.pointFile("a readable regular file"))
	}
	if info.Size() > MaxSecretFileBytes {
		return nil, r.fail(ErrSecretFileTooLarge,
			fmt.Sprintf("secret file is %d bytes, exceeds %d byte limit", info.Size(), MaxSecretFileBytes),
			r.pointFile("the secret's own file"))
	}
	data, err = io.ReadAll(io.LimitReader(f, MaxSecretFileBytes+1))
	if err != nil {
		return nil, r.unreadable("read", err)
	}
	// Re-check after reading: a file that grows between Stat and read would
	// otherwise pass the size gate and return silently truncated content.
	if len(data) > MaxSecretFileBytes {
		return nil, r.fail(ErrSecretFileGrew,
			fmt.Sprintf("secret file grew past the %d byte limit during read", MaxSecretFileBytes),
			r.pointFile("a file nothing is writing to"))
	}
	return data, nil
}
