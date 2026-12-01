package envx

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/cplieger/go/masked"
)

// MissingError reports a required environment variable that is unset or
// empty. It carries the key so a caller can aggregate several missing
// variables into one startup failure.
type MissingError struct {
	// Key is the environment variable name that was required.
	Key Key
}

// Error implements the error interface.
func (e *MissingError) Error() string {
	return "required environment variable is missing: " + string(e.Key)
}

// Require returns the value of the environment variable key, or a
// *MissingError when it is unset or empty. It returns an error rather than
// exiting so the caller controls startup failure (collect every missing key,
// log through the configured handler, then exit once).
func Require(key Key) (string, error) {
	return Source{}.Require(key)
}

// maxSecretFileSize caps a KEY_FILE read. Real secrets are tens of bytes; the
// cap guards against a variable pointing at a runaway log.
const maxSecretFileSize = 1 << 20

// The failure classes of a present KEY_FILE, matched with errors.Is. Every
// error the secret calls return for one wraps exactly one of them or
// ErrBlankSecretFile, so a caller can say why the file failed without matching
// error text.
var (
	// ErrBlankSecretFilePath means KEY_FILE was present but empty or
	// whitespace only, whatever KEY holds.
	ErrBlankSecretFilePath = errors.New("envx: secret file path is blank")
	// ErrSecretFilePathRejected means KEY_FILE was not clean or had a ".."
	// component.
	ErrSecretFilePathRejected = errors.New("envx: secret file path rejected")
	// ErrSecretFileTooLarge means the file was over 1 MiB when opened.
	ErrSecretFileTooLarge = errors.New("envx: secret file exceeds the size limit")
	// ErrSecretFileGrew means the file grew past 1 MiB during the read, which
	// would otherwise have returned it cut short.
	ErrSecretFileGrew = errors.New("envx: secret file grew past the size limit during read")
	// ErrSecretFileUnreadable means the open, stat, read or close failed, or
	// the path named a FIFO, a directory or a device. Of the failed call's
	// own error, envx keeps only each syscall.Errno in it and each of
	// fs.ErrNotExist, fs.ErrPermission, fs.ErrExist, fs.ErrInvalid,
	// fs.ErrClosed and os.ErrDeadlineExceeded it matches, for errors.Is; its
	// text, fields and type are dropped.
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

// secretFileError reports key's KEY_FILE failure. The message names key and
// KEY_FILE but never the path, which is the secret itself when an operator
// sets KEY_FILE to the value by mistake (CWE-209).
func secretFileError(key Key, class error, detail string, reasons ...error) error {
	return &classifiedError{
		class:   class,
		reasons: reasons,
		msg:     "secret " + string(key) + " from " + string(secretFileKey(key)) + ": " + detail,
	}
}

// unreadableSecretFile reports a failed open, stat, read or close as the step
// envx ran and the reasons err holds, as "open: permission denied".
func unreadableSecretFile(key Key, step string, err error) error {
	reasons := reasonsIn(err)
	text := "unrecognized reason"
	if len(reasons) > 0 {
		texts := make([]string, len(reasons))
		for i, r := range reasons {
			texts[i] = r.Error()
		}
		text = strings.Join(texts, ", ")
	}
	return secretFileError(key, ErrSecretFileUnreadable, "secret file could not be read: "+step+": "+text, reasons...)
}

// reasonsIn returns the reasons of err a secret file error keeps: each
// syscall.Errno in its tree, then each osReasons entry err matches with
// errors.Is that no kept Errno matches already, as ENOENT does fs.ErrNotExist.
// Nothing else of err survives: another error's text, fields or type can hold
// the path or the bytes read (Plan 9's syscall.ErrorString can name the file),
// and an adapter's own error, such as a *MissingError, would mislead errors.As.
func reasonsIn(err error) []error {
	reasons := appendErrnos(nil, err)
	for _, r := range osReasons {
		keptAlready := func(kept error) bool { return errors.Is(kept, r) }
		if errors.Is(err, r) && !slices.ContainsFunc(reasons, keptAlready) {
			reasons = append(reasons, r)
		}
	}
	return reasons
}

// appendErrnos appends each syscall.Errno in e's tree not in errnos yet. It
// unwraps as errors.Is does, down a chain and into each joined branch, so a
// tree errors.Is panics or loops on does the same here.
func appendErrnos(errnos []error, e error) []error {
	for e != nil {
		switch u := e.(type) {
		case syscall.Errno:
			if !slices.Contains(errnos, error(u)) {
				errnos = append(errnos, u)
			}
			return errnos
		case interface{ Unwrap() error }:
			e = u.Unwrap()
		case interface{ Unwrap() []error }:
			for _, next := range u.Unwrap() {
				errnos = appendErrnos(errnos, next)
			}
			return errnos
		default:
			return errnos
		}
	}
	return errnos
}

// Secret returns a required secret as a [masked.Secret], which no printer
// shows; call Reveal where it is sent. A present KEY_FILE wins: the secret is
// the file it names, read through one handle, capped at 1 MiB, minus one
// trailing line ending; a blank KEY_FILE is ErrBlankSecretFilePath, a blank
// file ErrBlankSecretFile. Otherwise it is KEY as set, and an unset or empty
// KEY is a *MissingError, the only absence; every error returns the zero
// Secret, so check the error first. Errors never name the path or the content.
// KEY and KEY_FILE are read once each, before any open ([Source.Lookup]).
func Secret(key Key) (masked.Secret, error) {
	return Source{}.Secret(key)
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

// readSecretFile reads key's secret file at path, which SecretFilePath has
// checked, through one handle, so the path cannot be swapped between the
// check and the read. The content is returned only once the file has closed
// cleanly, since an opener may report a failed read only when it closes.
func (s Source) readSecretFile(key Key, path string) (data []byte, err error) {
	f, err := s.openSecretFile(path)
	if err != nil {
		return nil, unreadableSecretFile(key, "open", err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			data, err = nil, unreadableSecretFile(key, "close", closeErr)
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return nil, unreadableSecretFile(key, "stat", err)
	}
	if secretStatHook != nil {
		secretStatHook()
	}
	if !info.Mode().IsRegular() {
		return nil, secretFileError(key, ErrSecretFileUnreadable,
			fmt.Sprintf("secret file could not be read: not a regular file (mode %s)", info.Mode()))
	}
	if info.Size() > maxSecretFileSize {
		return nil, secretFileError(key, ErrSecretFileTooLarge,
			fmt.Sprintf("secret file is %d bytes, exceeds %d byte limit", info.Size(), maxSecretFileSize))
	}
	data, err = io.ReadAll(io.LimitReader(f, maxSecretFileSize+1))
	if err != nil {
		return nil, unreadableSecretFile(key, "read", err)
	}
	// Re-check after reading: a file that grows between Stat and read would
	// otherwise pass the size gate and return silently truncated content.
	if len(data) > maxSecretFileSize {
		return nil, secretFileError(key, ErrSecretFileGrew,
			fmt.Sprintf("secret file grew past the %d byte limit during read", maxSecretFileSize))
	}
	return data, nil
}
