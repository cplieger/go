package sealed

import "errors"

// ErrNoKey is the answer of every otherwise valid Sealer call that needs a
// key from a Sealer holding none, and of RunRotateKey and RetireKey on a
// KeyFile holding none. A KeyFile opened where no file exists holds none
// until Create, and a closed KeyFile's Sealer holds none.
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
// private one, before or during its write, OpenKeyFile's once its first
// look found the key file. Nothing is installed: decide which file is
// right, then restart or reopen.
var ErrKeyFileChanged = errors.New("sealed: key file changed")

// ErrNotDurable is the answer of a write filesafe could not report durable
// or whose rename failed: of OpenKeyFile, which rewrites the file it found
// before serving a key; and of a Create, RunRotateKey or RetireKey, which
// installs nothing and keeps the lease while its file may be at the path. A
// crash leaves only files holding the key the Sealer seals under. Once the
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

// ErrUnsafeKeyFile is the refusal of a key file another user could read or
// replace: a symlink, not a regular file, another user's, a mode with a bit
// outside 0600, at a key directory path that, once found, names a symlink,
// a file or a directory that is not private, or beside a lock file that is
// a symlink, not a regular file, another user's or open to group or other.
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
