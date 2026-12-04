package sealed

import "errors"

// ErrNoKey is the answer of every otherwise valid Sealer call that needs a
// key from a Sealer holding none, and of Rotate and Retire on a KeyFile
// holding none. A KeyFile opened where no file exists holds none until Create,
// and a closed KeyFile's Sealer holds none.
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

// ErrKeyExists is Create's answer when the KeyFile holds a key or
// anything is at its path other than a file this KeyFile wrote and did
// not install (see ErrNotDurable). Create then writes nothing. A Create
// retried over another file answers it with ErrKeyFileChanged.
var ErrKeyExists = errors.New("sealed: key file exists")

// ErrRotationPending is Rotate's answer while the KeyFile holds a previous
// key: Retire it once every stored value under it is sealed again and
// every expiring one has expired.
var ErrRotationPending = errors.New("sealed: previous key not retired")

// ErrKeyFileChanged is the answer when the path no longer leads to the
// files a KeyFile holds: of Rotate and Retire over a missing file, a file
// it neither installed nor wrote, or another lock file; of a Create retry
// over another file; and of every call while the path names no key
// directory (wrapping the lookup's error) or another private one, before or
// during its write, OpenKeyFile's once its first look found the key file,
// before which a missing directory gives a KeyFile holding no key. Nothing
// is installed: decide which file is right, then restart or reopen.
var ErrKeyFileChanged = errors.New("sealed: key file changed")

// ErrNotDurable is the answer of a write filesafe could not report durable
// or whose rename failed: of OpenKeyFile, which writes the key file it
// found again before serving it, with no key; and of a Create, Rotate or
// Retire, which installs nothing and keeps the lease while its file may be
// at the path. Every file a crash can leave holds the key the Sealer seals
// under. Once the disk is fixed, open again after OpenKeyFile's, else retry
// the call that wrote on the same KeyFile: another call over that file
// answers ErrNotDurable at every try and writes nothing.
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
