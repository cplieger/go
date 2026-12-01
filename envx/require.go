package envx

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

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
	// ErrSecretFileUnreadable means the open, stat or read failed, or the path
	// named a FIFO, a directory or a device. The operating system's reason
	// stays reachable with errors.Is, such as fs.ErrNotExist or
	// fs.ErrPermission; the *fs.PathError that carried it does not.
	ErrSecretFileUnreadable = errors.New("envx: secret file could not be read")
)

// errNoReason stands in for the nil Err of a *fs.PathError an injected opener
// returned, so the message never renders a nil error.
var errNoReason = errors.New("no reason given")

// classifiedError is a KEY_FILE failure: its message, its class and, for an
// OS refusal, the bare reason. Unwrap answers the class and the reason, so
// errors.Is finds both.
type classifiedError struct {
	class error
	cause error // nil when envx's own check failed
	msg   string
}

// Error implements the error interface, returning the message unchanged.
func (e *classifiedError) Error() string { return e.msg }

// Unwrap reports the failure class and, when there is one, the bare reason.
func (e *classifiedError) Unwrap() []error {
	if e.cause == nil {
		return []error{e.class}
	}
	return []error{e.class, e.cause}
}

// secretFileError reports key's KEY_FILE failure. The message names key and
// KEY_FILE but never the path, which is the secret itself when an operator
// sets KEY_FILE to the value by mistake (CWE-209).
func secretFileError(key Key, class, cause error, detail string) error {
	return &classifiedError{
		class: class,
		cause: cause,
		msg:   "secret " + string(key) + " from " + string(secretFileKey(key)) + ": " + detail,
	}
}

// unreadableSecretFile reports a failed open, stat or read as the step envx
// ran and the bare reason, as "open: permission denied".
func unreadableSecretFile(key Key, step string, err error) error {
	reason := bareReason(err)
	return secretFileError(key, ErrSecretFileUnreadable, reason, "secret file could not be read: "+step+": "+reason.Error())
}

// bareReason returns err without the path a *fs.PathError adds: the innermost
// PathError's Err wherever it sits in the chain, or err itself when none does.
// An error built around the PathError is dropped, since it can name the path.
func bareReason(err error) error {
	for {
		pe, ok := errors.AsType[*fs.PathError](err)
		if !ok {
			return err
		}
		if pe.Err == nil {
			return errNoReason
		}
		err = pe.Err
	}
}

// Secret returns a required secret as a [masked.Secret], which no printer
// shows; call Reveal where the value is sent. When KEY_FILE is present, the
// secret is the content of the file it names with at most one trailing line
// ending removed, read through one handle and capped at 1 MiB, and KEY is
// ignored; a blank KEY_FILE is ErrBlankSecretFilePath and a blank file
// ErrBlankSecretFile. Otherwise it is KEY as set, and an unset or empty KEY is
// a *MissingError. Errors name the key and KEY_FILE, never the path or the
// content. Secret is SecretWithSource without the channel.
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
// check and the read.
func (s Source) readSecretFile(key Key, path string) ([]byte, error) {
	f, err := s.openSecretFile(path)
	if err != nil {
		return nil, unreadableSecretFile(key, "open", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, unreadableSecretFile(key, "stat", err)
	}
	if secretStatHook != nil {
		secretStatHook()
	}
	if !info.Mode().IsRegular() {
		return nil, secretFileError(key, ErrSecretFileUnreadable, nil,
			fmt.Sprintf("secret file could not be read: not a regular file (mode %s)", info.Mode()))
	}
	if info.Size() > maxSecretFileSize {
		return nil, secretFileError(key, ErrSecretFileTooLarge, nil,
			fmt.Sprintf("secret file is %d bytes, exceeds %d byte limit", info.Size(), maxSecretFileSize))
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSecretFileSize+1))
	if err != nil {
		return nil, unreadableSecretFile(key, "read", err)
	}
	// Re-check after reading: a file that grows between Stat and read would
	// otherwise pass the size gate and return silently truncated content.
	if len(data) > maxSecretFileSize {
		return nil, secretFileError(key, ErrSecretFileGrew, nil,
			fmt.Sprintf("secret file grew past the %d byte limit during read", maxSecretFileSize))
	}
	return data, nil
}
